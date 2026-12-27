# Settings

## The configuration file

`/etc/pgvhost/config.yaml`, or the file `PGVHOST_CONFIG` names. A key the router does not know, or a value it cannot take, is an error that names every problem.

| Key | Default | What it is |
|---|---|---|
| `certificates` | required | Certificates shown to clients. The first one that fits the name a client asks for is used |
| `certificates[].cert_file`, `key_file` | required | PEM files. The certificate file holds the chain, the server's own first |
| `handshake_timeout` | `10s` | From a client's first byte until its database has its startup message. 1 second to 5 minutes. From there the database's own `authentication_timeout` applies, so a client of a database that has frozen waits until it gives up |
| `drain_timeout` | `30s` | How long a stopping router waits for its sessions to end. 1 second to 24 hours |
| `max_sessions` | `1000` | Sessions open at once, over all routes. Any more are refused with `53300`. Another 100 connections may be open for cancels and for clients still connecting; beyond those the router closes new ones at once. Allow the process twice as many open files, and 300 to spare |
| `routes` | none | The databases |
| `routes[].name` | required | Lower-case letters, digits, `-` and `_`. What a client without a server name puts in `options=route=<name>`, and the label in metrics |
| `routes[].hostnames` | none | Full host names in lower case. No wildcards |
| `routes[].max_sessions` | no limit | Sessions open to this database at once. Any more are refused with `53300`. Routes to one database server must add up to less than its `max_connections` |
| `routes[].upstream.host` | required | The database's host or address |
| `routes[].upstream.port` | `5432` | Its port |
| `routes[].upstream.database` | the client's | Always connect to this database, whatever name the client asks for. It is not a permission: a user with `REPLICATION` can still copy the whole server where `pg_hba.conf` allows it |
| `routes[].upstream.tls` | `verify-full` | `verify-full` encrypts and checks the certificate; `disable` is for a private network only |
| `routes[].upstream.ca_file` | the system's | PEM file of the authorities that may sign the database's certificate |
| `routes[].upstream.server_name` | `host` | The name the database's certificate must be for |

## Reload

The router reads the file, and every certificate it names, every two seconds and on `SIGHUP`. When something changed:

- it is checked as a whole and replaces everything at once
- new connections use it, and open sessions stay where they are, even when their route is gone
- a file with a mistake is refused and logged, and the one before it still serves

With Docker, mount the folder and not the file: many editors replace a file, and a mount of the file keeps showing the old one.

## Environment

These need a restart.

| Variable | Default | What it is |
|---|---|---|
| `PGVHOST_CONFIG` | `/etc/pgvhost/config.yaml` | The configuration file |
| `PGVHOST_LISTEN` | `:5432` | Address and port for Postgres clients |
| `PGVHOST_METRICS_LISTEN` | `:9090` | Address and port for health and metrics. Keep it private |
| `PGVHOST_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |

## Commands

| Command | What it does |
|---|---|
| `pgvhost setup` | Asks for a configuration, or takes it from flags, checks it and writes it. See [Setup](#setup) |
| `pgvhost serve` | Runs the router |
| `pgvhost check` | Checks the configuration, and warns of a host name no certificate covers |
| `pgvhost healthcheck` | Exits 0 while the router beside it answers |
| `pgvhost dev-cert <dir> <name>...` | Writes `cert.pem`, `key.pem` and the `ca.pem` that signed it, valid for a year, for local use. Never writes over a file |

## Setup

`pgvhost setup` writes the file `PGVHOST_CONFIG` names. It never writes over a file. Without flags it asks; with flags it asks nothing, and stops with an error when something is wrong:

```bash
pgvhost setup -domain db.example.com \
  -database 'shop=postgres://10.0.0.11:5432/shop?sslmode=disable' \
  -database 'blog=postgres://blog.internal.example.com' \
  -cert fullchain.pem -key privkey.pem -port 5432
```

| Flag | Default | What it is |
|---|---|---|
| `-domain` | required | Each database is reached as `<name>.<domain>` |
| `-database <name>=<url>` | required | A database, without a user or password. Can be given more than once. A database name in the URL sets `upstream.database`. `sslmode` is `verify-full` (the default) or `disable`, and `sslrootcert` sets `ca_file` |
| `-cert`, `-key` | required | The certificate for those names, and its key. Files are looked up from the folder of the configuration |
| `-dev-cert` | | In place of `-cert` and `-key`: makes a certificate for local use, in the folder `certs` |
| `-port` | `5432` | The port for clients. It is not part of the file, so it is in the command that setup prints |
| `-skip-database-check` | | Writes the file although a database does not answer |

It asks each server whether it speaks Postgres, and with `verify-full` checks its certificate. It does not sign in, so it cannot tell whether a database of that name is there.

## Health and metrics

| Path | What it answers |
|---|---|
| `/healthz` | 200 while the router runs |
| `/readyz` | 200, then 503 once it is stopping |
| `/metrics` | Prometheus text |

| Metric | Labels |
|---|---|
| `pgvhost_connections_total`, `pgvhost_connections_turned_away_total` | |
| `pgvhost_sessions`, `pgvhost_sessions_total` | `route` |
| `pgvhost_refusals_total` | `sqlstate` |
| `pgvhost_cancels_total` | `result`: `forwarded`, `unknown`, `failed` |
| `pgvhost_upstream_connect_seconds` | `route` |
| `pgvhost_config_reloads_total` | `result`: `loaded`, `refused` |

Logs are JSON lines on standard output. They hold the server name and address of a refused client. For each session they hold the client's address, the route, how long it was open, and the address the router used toward the database (`router`). `%r` in the database's `log_line_prefix` prints the same address, as `10.0.0.2(51234)` where the router writes `10.0.0.2:51234`, so a failed sign-in there leads to the client here. They never hold a user name, a password or a query.
