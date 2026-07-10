#!/usr/bin/env bash
# Validate every generated RSS feed, then report one heartbeat to healthchecks.io.
set -u

base_url="${RSS_FEED_URL:-http://127.0.0.1:8000}"
ping_url="${HEALTHCHECKS_PING_URL:-}"
feeds=(motherduck sprites archil)
errors=()
summary=()

for feed in "${feeds[@]}"; do
  tmp=$(mktemp)
  code=$(curl -sS --max-time 45 -o "$tmp" -w '%{http_code}' "$base_url/feed/$feed" 2>/dev/null || printf '000')
  if [ "$code" != "200" ]; then
    errors+=("$feed: HTTP $code")
    rm -f "$tmp"
    continue
  fi

  result=$(python3 - "$tmp" <<'PY'
import sys
import xml.etree.ElementTree as ET
try:
    root = ET.parse(sys.argv[1]).getroot()
    if root.tag == "rss":
        channel = root.find("channel")
        items = [] if channel is None else channel.findall("item")
    elif root.tag == "{http://www.w3.org/2005/Atom}feed":
        items = root.findall("{http://www.w3.org/2005/Atom}entry")
    else:
        raise ValueError("not an RSS or Atom document")
    if not items:
        raise ValueError("feed contains zero items")
    print(len(items))
except Exception as exc:
    print(f"ERROR: {exc}")
    raise SystemExit(1)
PY
  )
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
