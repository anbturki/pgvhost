#!/bin/sh
# Runs each fuzz test for the time given, 20 seconds without one.
set -eu
cd "$(dirname "$0")/.."
for name in FuzzParseStartupMessage FuzzReadInitialPacket FuzzServeConnInTheClear; do
	go test ./internal/router -run '^$' -fuzz "^$name\$" -fuzztime "${1:-20s}" -parallel 4
done
