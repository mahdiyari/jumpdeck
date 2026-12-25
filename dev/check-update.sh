#!/usr/bin/env bash
# Run before every release: updates the last published release to this working tree, goes back each way, and checks the
# data. Uses its own signing key and containers.
#   dev/check-update.sh [v0.1.1]    the release to start from; default: the newest tag
set -euo pipefail
cd "$(dirname "$0")/.."
tag=${1:-$(git tag -l 'v*' --sort=-v:refname | head -1)}
new=99.0.0 # newer than any release
port=18093
url=http://127.0.0.1:$port
pass=check-password-123
tmp=$(mktemp -d)
cleanup() {
  docker rm -fv jd-check jd-check-releases >/dev/null 2>&1 || true
  docker network rm jd-check >/dev/null 2>&1 || true
  docker volume rm jd-check >/dev/null 2>&1 || true
  rm -rf "$tmp"
}
trap cleanup EXIT
die() { echo "FAILED: $*" >&2; docker logs --tail 20 jd-check >&2 || true; exit 1; }

openssl genpkey -algorithm ed25519 -out "$tmp/key.pem"
pub=$(openssl pkey -in "$tmp/key.pem" -pubout -outform DER | tail -c 32 | base64)
pkg=github.com/mahdiyari/jumpdeck/internal/update
flags="-X $pkg.publicKey=$pub -X $pkg.source=http://jd-check-releases/"
echo "Building $tag and this working tree…"
git archive "$tag" | docker build -q -f deploy/Dockerfile --build-arg "VERSION=${tag#v} $flags" -t jumpdeck:check - >/dev/null
mkdir "$tmp/www"
docker build -q -f deploy/Dockerfile --build-arg "VERSION=$new $flags" --target binary -o "$tmp/www" . >/dev/null
(
  cd "$tmp/www"
  arch=$(docker version -f '{{.Server.Arch}}')
  mv jumpdeck "jumpdeck-linux-$arch"
  sha256sum jumpdeck-linux-* | jq -Rn --arg version $new '{$version, notes: "check", files: [inputs | split("  ") | {(.[1]): .[0]}] | add}' >release.json
  openssl pkeyutl -sign -rawin -inkey ../key.pem -in release.json -out release.json.sig
  chmod -R a+rX "$tmp"
)

docker network create jd-check >/dev/null
docker run -d --name jd-check-releases --network jd-check -v "$tmp/www:/www:ro,z" busybox httpd -f -p 80 -h /www >/dev/null
docker run -d --name jd-check --network jd-check -p "127.0.0.1:$port:8080" -v jd-check:/data jumpdeck:check >/dev/null

api() { # method path [body]
  curl -sS --fail-with-body -b "$tmp/jar" -c "$tmp/jar" -X "$1" -H 'Content-Type: application/json' ${3:+-d "$3"} "$url$2" || die "$1 $2"
}
# Logins don't survive a restart, so "not logged in" means the new process answers.
login() {
  for _ in $(seq 60); do
    sleep 0.5
    if [ "$(curl -s -b "$tmp/jar" "$url/api/auth/state" | jq .authed)" = false ]; then
      api POST /api/auth/login "{\"password\":\"$pass\"}"
      return
    fi
  done
  die "Jumpdeck did not come back"
}
expect() { # version hosts
  local version hosts
  version=$(api GET /api/update | jq -r .version)
  hosts=$(api GET /api/hosts | jq -r '[.[] | "\(.name):\(.credentialId)"] | sort | join(" ")')
  [ "$version" = "$1" ] || die "runs $version instead of $1"
  [ "$hosts" = "$2" ] || die "has hosts '$hosts' instead of '$2'"
  [ "$(api GET /api/credentials | jq length)" = 1 ] || die "the credential is gone"
  echo "  ok: $1 with $2"
}
host() { api POST /api/hosts "{\"name\":\"$1\",\"hostname\":\"$1.invalid\",\"port\":22,\"username\":\"u\",\"auth\":\"credential\",\"credentialId\":1,\"metricsEnabled\":false}" >/dev/null; }
update() { [ -z "$(api POST /api/update | jq -r '.body.error // .error // empty')" ] || die "the update failed"; login; }
back() { api POST /api/update/back "{\"password\":\"$pass\",\"keepData\":$1}"; login; }

for _ in $(seq 30); do code=$(docker logs jd-check 2>&1 | sed -n 's/.*code=\([A-Za-z0-9]*\).*/\1/p' | tail -1); [ -z "$code" ] || break; sleep 0.5; done
api POST /api/auth/setup "{\"password\":\"$pass\",\"code\":\"$code\"}"
api POST /api/credentials '{"name":"c","kind":"password","secret":"s"}' >/dev/null
host before
old=${tag#v}
expect "$old" "before:1"

echo "Update, then go back with the current data"
update; expect $new "before:1"; host one
back true; expect "$old" "before:1 one:1"

echo "Update again, then go back with the data from before the update"
update; host two; expect $new "before:1 one:1 two:1"
back false; expect "$old" "before:1 one:1"

echo "Update again, then go back with the command"
update; host three
docker exec jd-check /jumpdeck rollback
docker restart -t 10 jd-check >/dev/null
login; expect "$old" "before:1 one:1 three:1"

echo "The same with the old data"
update; host four
docker exec jd-check /jumpdeck rollback old-data
docker restart -t 10 jd-check >/dev/null
login; expect "$old" "before:1 one:1 three:1"
echo "All good."
