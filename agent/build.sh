#!/bin/sh
# Builds jumpdeck-agent for the hosts Jumpdeck supports into $1 (default: the Go embed directory).
# Needs the targets: rustup target add x86_64-unknown-linux-musl aarch64-unknown-linux-musl arm-unknown-linux-musleabihf
set -eu
dir=$(dirname "$0")
out=$(cd "${1:-$dir/../internal/term/agents}" && pwd)
cd "$dir"
# arm: ARMv6 hard-float, so it runs on every 32-bit Raspberry Pi as well as ARMv7.
for t in x86_64-unknown-linux-musl:amd64 aarch64-unknown-linux-musl:arm64 arm-unknown-linux-musleabihf:arm; do
	cargo build --release --locked --target "${t%%:*}"
	cp "${CARGO_TARGET_DIR:-target}/${t%%:*}/release/jumpdeck-agent" "$out/jumpdeck-agent-${t#*:}"
done
