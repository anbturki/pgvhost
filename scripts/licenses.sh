#!/bin/sh
# Writes THIRD_PARTY_LICENSES: the licence files of Go and of every module in the Linux router, which the image holds.
set -eu
cd "$(dirname "$0")/.."
out=THIRD_PARTY_LICENSES
: >"$out"

add() {
	printf '================ %s\n\n' "$1" >>"$out"
	cat "$2" >>"$out"
	printf '\n' >>"$out"
}

root="$(go env GOROOT)"
for file in "$root/LICENSE" "$root/../LICENSE"; do
	if [ -f "$file" ]; then
		add "Go standard library" "$file"
		break
	fi
done
GOOS=linux CGO_ENABLED=0 go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/... | sort -u |
	while read -r path version dir; do
		for file in "$dir"/LICENSE* "$dir"/NOTICE*; do
			[ -f "$file" ] && add "$path $version ($(basename "$file"))" "$file"
		done
	done
