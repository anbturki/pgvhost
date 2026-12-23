#!/bin/sh
# Runs every test: the fuzz tests' saved inputs, then the end-to-end tests on the image.
# Needs Docker, Go and Node.js.
set -eu
cd "$(dirname "$0")/.."

go test -count=1 -race ./...
docker build -t "${PGVHOST_IMAGE:-pgvhost:local}" .

cd e2e
npm ci
npm run typecheck
npm test
