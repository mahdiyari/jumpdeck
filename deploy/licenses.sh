#!/bin/sh
# Prints the licenses of what a release contains besides the npm packages, which Vite lists itself.
# Runs in the Go build stage of deploy/Dockerfile, from the repository root.
set -eu
title() { printf '\n\n## %s\n\n' "$1"; }

title "Jumpdeck (Apache-2.0)"
cat LICENSE

title "Go (BSD-3-Clause)"
cat "$(go env GOROOT)/LICENSE"

go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/jumpdeck | sort -u |
	while read -r path version dir; do
		title "$path $version"
		cat "$dir"/LICENSE*
	done

for f in web/public/fonts/LICENSE-* web/src/fonts/LICENSE-*; do
	title "Font: ${f##*/LICENSE-}"
	cat "$f"
done

title "jumpdeck-agent: Rust standard library, libc crate, musl (MIT)"
cat <<'EOF'
Copyright (c) The Rust Project Contributors
Copyright (c) The Rust Project Developers (libc crate)
Copyright (c) 2005-2020 Rich Felker, et al. (musl)

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
EOF
