#!/usr/bin/env bash
# Validate every generated RSS feed, then report one heartbeat to healthchecks.io.
#
# Deliberately dependency-free beyond curl. This runs on a minimal deployment
# image (exeslim) which ships no Python, so feed validation is pure shell:
#
#   * well-formedness  — xmllint, when it is installed. Optional by design;
#                        absence downgrades the check rather than failing it.
#   * shape + content  — an RSS <channel> or Atom <feed> root, and at least one
#                        <item>/<entry>. This is the assertion that actually
#                        catches a broken scrape, and it needs no XML parser.
#
# Previously this used a python3 heredoc with ElementTree. Same two assertions,
# minus strict well-formedness wherever xmllint is not installed.
set -u

base_url="${RSS_FEED_URL:-http://127.0.0.1:8000}"
ping_url="${HEALTHCHECKS_PING_URL:-}"
feeds=(motherduck archil)
errors=()
summary=()

# validate_feed <file> -> prints item count, or "ERROR: ..." and returns 1
validate_feed() {
  local file="$1"

  if command -v xmllint >/dev/null 2>&1; then
    if ! xmllint --noout "$file" 2>/dev/null; then
      echo "ERROR: document is not well-formed XML"
      return 1
    fi
  fi

  if ! grep -qE '<rss[ >]|<channel>|<feed[ >]' "$file"; then
    echo "ERROR: not an RSS or Atom document"
    return 1
  fi

  # -o + wc -l counts occurrences, not matching lines: several <item> tags on
  # one line is valid XML and must not collapse to a count of 1. wc always
  # exits 0, so a no-match grep yields a clean "0" rather than a fallback that
  # can fire alongside grep's own output.
  local count
  count=$(grep -oE '<item[ >]|<entry[ >]' "$file" 2>/dev/null | wc -l | tr -d '[:space:]')
  [ -n "$count" ] || count=0
  if [ "$count" -eq 0 ]; then
    echo "ERROR: feed contains zero items"
    return 1
  fi

  echo "$count"
}

for feed in "${feeds[@]}"; do
  tmp=$(mktemp)
  code=$(curl -sS --max-time 45 -o "$tmp" -w '%{http_code}' "$base_url/feed/$feed" 2>/dev/null || printf '000')
  if [ "$code" != "200" ]; then
    errors+=("$feed: HTTP $code")
    rm -f "$tmp"
    continue
  fi

  result=$(validate_feed "$tmp")
  status=$?
  rm -f "$tmp"
  if [ $status -ne 0 ]; then
    errors+=("$feed: $result")
  else
    summary+=("$feed=$result")
  fi
done

body="rss-feed healthcheck on $(hostname): ${summary[*]}"
if [ ${#errors[@]} -gt 0 ]; then
  body="$body; failures: ${errors[*]}"
  echo "$body" >&2
  if [ -n "$ping_url" ]; then
    curl -fsS --max-time 15 --retry 3 -X POST --data-raw "$body" "${ping_url%/}/fail" >/dev/null || true
  fi
  exit 1
fi

echo "$body"
if [ -n "$ping_url" ]; then
  curl -fsS --max-time 15 --retry 3 -X POST --data-raw "$body" "$ping_url" >/dev/null
else
  echo "HEALTHCHECKS_PING_URL is not configured; external heartbeat was skipped" >&2
fi
