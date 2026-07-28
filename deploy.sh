#!/usr/bin/env bash
# Deploy rss-feed to an exeslim VM.
#
# The deployment lane is destroy-and-recreate: the base image is fixed at VM
# create, so there is no in-place upgrade. That only works if the whole service
# is reproducible from this repo, which is what this script is for.
#
# The target image has no Go toolchain, no git and no Python by design, so the
# binary is cross-compiled here and shipped as an artifact.
#
#   ./deploy.sh <vm>            # e.g. ./deploy.sh rss-feed.exe.xyz
#
# Requires ~/.config/rss-feed/healthchecks.env locally (or on the target
# already); it holds HEALTHCHECKS_PING_URL and is never committed.
set -euo pipefail

TARGET="${1:?usage: deploy.sh <ssh-target>}"
ENV_FILE="${RSS_FEED_ENV_FILE:-$HOME/.config/rss-feed/healthchecks.env}"
REPO="$(cd "$(dirname "$0")" && pwd)"
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

echo "==> cross-compiling linux/amd64"
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 \
    go build -trimpath -ldflags="-s -w" -o "$STAGE/rss-feed" ./cmd/srv

install -m 755 "$REPO/healthcheck.sh" "$STAGE/healthcheck.sh"
install -m 644 "$REPO/srv.service" "$REPO/rss-feed-healthcheck.service" \
               "$REPO/rss-feed-healthcheck.timer" "$STAGE/"

if [[ -f "$ENV_FILE" ]]; then
    install -m 600 "$ENV_FILE" "$STAGE/healthchecks.env"
else
    echo "    note: $ENV_FILE absent — leaving any existing env file on the target"
fi

cat > "$STAGE/provision.sh" <<'PROV'
#!/usr/bin/env bash
set -euo pipefail
P="$(cd "$(dirname "$0")" && pwd)"

install -d -m 755 "$HOME/rss-feed"
install -m 755 "$P/rss-feed"       "$HOME/rss-feed/rss-feed"
install -m 755 "$P/healthcheck.sh" "$HOME/rss-feed/healthcheck.sh"

if [[ -f "$P/healthchecks.env" ]]; then
    install -d -m 700 "$HOME/.config/rss-feed"
    install -m 600 "$P/healthchecks.env" "$HOME/.config/rss-feed/healthchecks.env"
fi

sudo install -m 644 "$P/srv.service"                  /etc/systemd/system/srv.service
sudo install -m 644 "$P/rss-feed-healthcheck.service" /etc/systemd/system/rss-feed-healthcheck.service
sudo install -m 644 "$P/rss-feed-healthcheck.timer"   /etc/systemd/system/rss-feed-healthcheck.timer

# Optional: real XML well-formedness for the healthcheck. Kept optional so a
# failed apt never blocks a deploy — healthcheck.sh degrades gracefully.
if ! command -v xmllint >/dev/null 2>&1; then
    sudo apt-get update -qq >/dev/null 2>&1 || true
    sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq \
        --no-install-recommends libxml2-utils >/dev/null 2>&1 || true
fi

sudo systemctl daemon-reload
sudo systemctl enable --now srv.service
sudo systemctl enable --now rss-feed-healthcheck.timer
sudo systemctl restart srv.service
PROV
chmod +x "$STAGE/provision.sh"

echo "==> shipping to $TARGET"
# One SSH connection: exe.dev silently drops SYNs past an undocumented
# per-source-IP rate, so avoid a scp-then-ssh pair.
tar czf - -C "$STAGE" . | ssh -o ConnectTimeout=45 -o StrictHostKeyChecking=accept-new "$TARGET" \
    'rm -rf /tmp/rss-deploy && mkdir -p /tmp/rss-deploy && tar xzf - -C /tmp/rss-deploy \
     && bash /tmp/rss-deploy/provision.sh && rm -rf /tmp/rss-deploy && echo "  provisioned"'

echo "==> verifying"
ssh -o ConnectTimeout=45 "$TARGET" '
    systemctl is-active --quiet srv.service || { echo "srv.service not active"; exit 1; }
    systemctl is-active --quiet rss-feed-healthcheck.timer || { echo "timer not active"; exit 1; }
    for f in motherduck archil; do
        code=$(curl -sS --max-time 45 -o /tmp/f.xml -w "%{http_code}" "http://127.0.0.1:8000/feed/$f")
        n=$(grep -oE "<item[ >]|<entry[ >]" /tmp/f.xml | wc -l | tr -d " ")
        [ "$code" = "200" ] && [ "$n" -gt 0 ] || { echo "  $f: HTTP $code, $n items"; exit 1; }
        echo "  $f: HTTP $code, $n items"
    done
    rm -f /tmp/f.xml'

echo "==> done"
