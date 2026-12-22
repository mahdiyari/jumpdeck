#!/usr/bin/env bash
# Starts the demo (compose.yaml), waits for the VMs and adds them to its Jumpdeck. Safe to re-run; also unlocks the
# vault after a restart.
set -euo pipefail
cd "$(dirname "$0")"
URL=http://127.0.0.1:18081
PASS=dev-password-123
# No --build: a rebuilt image replaces the VMs, and their new SSH keys no longer match the ones Jumpdeck trusts.
docker compose up -d --wait

jar=$(mktemp)
trap 'rm -f "$jar"' EXIT
api() { curl -sS -b "$jar" -c "$jar" -H 'Content-Type: application/json' -X "$1" "$URL$2" ${3:+-d "$3"}; }
code=$(docker compose logs jumpdeck | sed -n 's/.*setup code code=//p' | tail -1)
api POST /api/auth/setup "{\"password\":\"$PASS\",\"code\":\"$code\"}" >/dev/null
api POST /api/auth/login "{\"password\":\"$PASS\"}" >/dev/null
cred=$(api GET /api/credentials | jq -r 'map(select(.name == "dev"))[0].id // empty')
[ -n "$cred" ] || cred=$(api POST /api/credentials '{"name":"dev","kind":"password","secret":"dev"}' | jq -r .id)

host_id() { api GET /api/hosts | jq -r --arg n "$1" 'map(select(.name == $n))[0].id // empty'; }

# add NAME GROUP TAG [JUMP HOST]
add() {
  [ -z "$(host_id "$1")" ] || return 0
  local id hk
  id=$(api POST /api/hosts "$(jq -nc --arg n "$1" --arg g "$2" --arg t "$3" --arg j "${4:+$(host_id "$4")}" --argjson c "$cred" \
    '{name: $n, hostname: ($n + ".lan"), username: "dev", auth: "credential", credentialId: $c, group: $g, tags: [$t],
      metricsEnabled: true, jumpHostId: (if $j == "" then null else ($j | tonumber) end)}')" | jq -r .id)
  hk=$(api POST "/api/hosts/$id/connect")
  if [ "$(jq -r .error <<<"$hk")" = hostkey ]; then
    api POST /api/known_hosts "$(jq -c '{host,port,keyType,key}' <<<"$hk")" >/dev/null
    hk=$(api POST "/api/hosts/$id/connect")
  fi
  hk=$(jq -r '.error // empty' <<<"$hk") # no body when connected
  echo "$1: ${hk:-connected}"
}
add zeus Production app
add hermes Production web
add poseidon Production database
add olympus Infrastructure jump
add athena Infrastructure ci
add hades Infrastructure backup olympus
echo "http://demo.localhost:18081 (password: $PASS)"
