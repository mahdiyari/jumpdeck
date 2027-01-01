#!/usr/bin/env bash
# Makes a release on this machine, from the last commit:
#   dev/release.sh key      once: creates the signing key and puts its public half in the source
#   dev/release.sh 1.2.3    builds and signs into dist/; publishing it on GitHub creates the tag
# Every installed Jumpdeck accepts only updates signed with this key. Losing it means nobody can update with a click
# again; leaking it lets others replace Jumpdeck on every server. Keep a copy somewhere safe, never in the repository.
set -euo pipefail
cd "$(dirname "$0")/.."
key=${JUMPDECK_RELEASE_KEY:-$HOME/.config/jumpdeck/release.pem}
src=internal/update/update.go
die() { echo "$*" >&2; exit 1; }

if [ "${1:-}" = key ]; then
  [ ! -e "$key" ] || die "$key already exists"
  mkdir -p "$(dirname "$key")"
  (umask 077 && openssl genpkey -algorithm ed25519 -aes256 -out "$key.new") # asks for a passphrase
  pub=$(openssl pkey -in "$key.new" -pubout -outform DER | tail -c 32 | base64)
  mv "$key.new" "$key"
  sed -i "s|^\(\tpublicKey = \)\"[^\"]*\"|\1\"$pub\"|" "$src"
  grep -qF "\"$pub\"" "$src" || die "could not write the public key $pub to $src"
  echo "Key: $key. Copy it and its passphrase somewhere safe, then commit $src."
  exit
fi

version=${1:-}
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "usage: dev/release.sh key | 1.2.3"
tag=v$version
[ -e "$key" ] || die "no signing key at $key; run: dev/release.sh key"
! git rev-parse -q --verify "refs/tags/$tag" >/dev/null || die "$tag already exists"
committed=$(git show "HEAD:$src" | sed -n 's/^\tpublicKey = "\([^"]*\)".*/\1/p')
[ -n "$committed" ] || die "the last commit has no public key; commit $src"
# This version and all before it: people skip versions. Status in update.go cuts at the installed one's heading.
notes=$(git show HEAD:CHANGELOG.md | awk -v v="## $version" '$0 == v {on = 1} on {sub(/^## /, ""); print}')
[ -n "$notes" ] || die "CHANGELOG.md has no \"## $version\" in the last commit"

rm -rf dist && mkdir dist
for arch in amd64 arm64; do
  git archive HEAD | docker build --pull -f deploy/Dockerfile --platform "linux/$arch" --build-arg "VERSION=$version" --target binary -o "dist/$arch" -
  mv "dist/$arch/jumpdeck" "dist/jumpdeck-linux-$arch"
  rmdir "dist/$arch"
done
cd dist
sha256sum jumpdeck-linux-* | jq -Rn --arg version "$version" --arg notes "$notes" \
  '{$version, $notes, files: [inputs | split("  ") | {(.[1]): .[0]}] | add}' >release.json
openssl pkeyutl -sign -rawin -inkey "$key" -in release.json -out release.json.sig # asks for the passphrase
# Check against the key that is in the build, not the one just used.
{ printf '\x30\x2a\x30\x05\x06\x03\x2b\x65\x70\x03\x21\x00'; base64 -d <<<"$committed"; } |
  openssl pkeyutl -verify -rawin -pubin -keyform DER -inkey /dev/stdin -in release.json -sigfile release.json.sig ||
  die "the signing key is not the one in $src"

cat <<EOF

Built and signed Jumpdeck $version in dist/. To publish:
  1. Push the last commit, and nothing newer until step 2 is done: GitHub tags the newest commit it has.
  2. Open https://github.com/mahdiyari/jumpdeck/releases/new?tag=$tag, attach all four files in dist/ and publish.
GitHub then builds the Docker image. Installed copies see the update within a day.
EOF
