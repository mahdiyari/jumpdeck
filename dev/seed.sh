#!/usr/bin/env bash
# Sets the password and adds hosts "box" (tmux) and "plain" (no tmux) to the dev Jumpdeck. Safe to re-run (also unlocks the vault after a restart).
set -euo pipefail
URL=${JD_URL:-http://127.0.0.1:18080}
PASS=${JD_PASSWORD:-dev-password-123}
jar=$(mktemp)
trap 'rm -f "$jar"' EXIT
api() { curl -sS -b "$jar" -c "$jar" -H 'Content-Type: application/json' -X "$1" "$URL$2" ${3:+-d "$3"}; }

for _ in $(seq 50); do curl -fs "$URL/api/auth/state" >/dev/null && break; sleep 0.2; done
code=$(docker compose -f "$(dirname "$0")/compose.yaml" logs jumpdeck | sed -n 's/.*setup code code=//p' | tail -1)
api POST /api/auth/setup "{\"password\":\"$PASS\",\"code\":\"$code\"}" >/dev/null || true
api POST /api/auth/login "{\"password\":\"$PASS\"}" >/dev/null
cred=$(api GET /api/credentials | jq -r 'map(select(.name == "dev"))[0].id // empty')
[ -n "$cred" ] || cred=$(api POST /api/credentials '{"name":"dev","kind":"password","secret":"dev"}' | jq -r .id)
hosts=$(api GET /api/hosts)
for h in box:sshd plain:sshd-notmux; do
  jq -e --arg n "${h%%:*}" 'any(.name == $n)' <<<"$hosts" >/dev/null && continue
  id=$(api POST /api/hosts "{\"name\":\"${h%%:*}\",\"hostname\":\"${h#*:}\",\"username\":\"dev\",\"auth\":\"credential\",\"credentialId\":$cred,\"metricsEnabled\":true}" | jq -r .id)
  hk=$(api POST "/api/hosts/$id/connect")
  if [ "$(jq -r .error <<<"$hk")" = hostkey ]; then
    api POST /api/known_hosts "$(jq -c '{host,port,keyType,key}' <<<"$hk")" >/dev/null
    api POST "/api/hosts/$id/connect" >/dev/null
  fi
done
echo "seeded $URL (password: $PASS)"
