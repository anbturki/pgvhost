# Contributing

Issues and pull requests are welcome. There is no promise that one is answered or merged.

You need Go, Docker and Node.js 24 or later. This runs every test, on throwaway containers:

```bash
scripts/test.sh
```

- Tests go through the public surface: the real image, real Postgres servers, `psql` and node-postgres. There are no unit tests, only fuzz tests of the bytes a stranger can send.
- `scripts/fuzz.sh` runs each fuzz test for 20 seconds, or for as long as you say: `scripts/fuzz.sh 5m`.
- `scripts/bench.sh` prints the numbers in `docs/performance.md`.
- After a change to the Go modules run `scripts/licenses.sh`.

## Releases

Maintainers release from a clean `main`. The tag is the version of the image:

```sh
git tag v0.1.0-alpha.1
git push origin main v0.1.0-alpha.1
```

A pre-release is published under the `next` tag.

Contributions are taken under the Apache License 2.0.
