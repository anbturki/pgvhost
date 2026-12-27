# pgvhost

One address in front of many Postgres databases. `shop.db.example.com` and `blog.db.example.com` can share one IP and port, and each reaches its own server.

- **Routes by host name**: reads the TLS server name, from a normal Postgres connection or a direct TLS one (`sslnegotiation=direct`, Postgres 17 and later)
- **Cancel works**: Ctrl+C in `psql` stops the right query on the right server
- **No passwords in it**: users sign in to their database, through the router
- **Clear refusals**: a client reads a Postgres error that says what is wrong, not a dropped connection
- **Changes without a restart**: routes and certificates reload, and live sessions stay open

One Go binary and one YAML file. It is not a pooler: each client gets its own connection.

**Status: alpha.** Anything may change between versions.

This project is provided as is. There is no promised support, response time or roadmap.

## Quickstart

You need Git, and Docker with Compose. This starts two Postgres servers and the published image, `ghcr.io/anbturki/pgvhost:next`, in front of them.

```bash
git clone https://github.com/anbturki/pgvhost.git
cd pgvhost
docker compose up -d --wait router
```

Connect to one name, then to the other.

```bash
docker compose run --rm psql "host=shop.db.test dbname=shop" -c "select current_database()"
```

```bash
docker compose run --rm psql "host=blog.db.test dbname=blog" -c "select current_database()"
```

Start a query that takes a minute and press Ctrl+C. It stops at once.

```bash
docker compose run --rm psql "host=blog.db.test dbname=blog" -c "select pg_sleep(60)"
```

A name the router does not know is refused with `No database answers to this name`.

```bash
docker compose run --rm psql "host=other.db.test dbname=shop" -c "select 1"
```

The router listens on `127.0.0.1:3820`, its metrics on `127.0.0.1:3821`. Edit `examples/config/config.yaml` and the change is served within two seconds. This removes everything, the databases too:

```bash
docker compose --profile client down -v
```

To run it on an image you built, `docker build -t pgvhost:local .` and set `PGVHOST_IMAGE=pgvhost:local`.

## Your own databases

1. Point the names at the router in DNS. One wildcard record, `*.db.example.com`, covers them all.
2. Get a certificate for those names, such as a wildcard one.
3. In a new folder that holds the certificate, let `pgvhost setup` ask for the domain, the databases, the certificate and the port. It checks that each database answers and that the certificate fits the names, then writes `config.yaml` and prints the command that starts the router:

```bash
docker run --rm -it --pull always --user "$(id -u):$(id -g)" -v "$PWD:/etc/pgvhost" ghcr.io/anbturki/pgvhost:next setup
```

Inside a container `localhost` is the container. For a database on this machine give `host.docker.internal` as its host (on Linux add `--add-host host.docker.internal:host-gateway` to both commands), and for one in another container add the `--network` it is in. With the binary in place of Docker, name the file in `PGVHOST_CONFIG` and run `pgvhost setup`.

[Every question has a flag](docs/settings.md#setup), so a script can do the same. What it writes looks like this, and you can edit it or write it yourself; `pgvhost check` tests a file:

```yaml
certificates:
  - cert_file: /etc/pgvhost/fullchain.pem
    key_file: /etc/pgvhost/privkey.pem

routes:
  - name: shop
    hostnames: [shop.db.example.com]
    upstream:
      host: 10.0.0.11
      tls: disable # a private network
  - name: blog
    hostnames: [blog.db.example.com]
    upstream:
      host: blog.internal.example.com # TLS, and its certificate is verified
```

Then connect as to any Postgres server:

```bash
psql "postgres://ana@shop.db.example.com/shop?sslmode=verify-full&sslrootcert=system"
```

A client that sends no server name says the route's name instead: `options=route=shop`. See [how routing works](docs/routing.md).

## Read before you use it

- **The router ends TLS.** It sees the traffic, as any TLS proxy does. It then connects to the database in the clear (`tls: disable`) or over a new, verified TLS connection.
- **Channel binding.** With `tls: disable` toward the database, SCRAM passwords work with no change. Toward a database with TLS, `psql` and other libpq clients need `channel_binding=disable`, unless the database uses the same certificate as the router. [Why, and what was tested](docs/routing.md#authentication).
- **The database sees the router's address**, not the client's, in `pg_hba.conf`, logs and `pg_stat_activity`. The router's log leads from one to the other.
- **Client certificates do not reach the database**, so `cert` authentication cannot be used through it.
- **Set limits before you face the internet.** The router takes 1000 sessions at once, and a route has no limit of its own until you set `max_sessions`. See [Security](SECURITY.md).
- **One router per address.** A cancel must reach the router that holds the session. Behind a load balancer with several routers, some cancels are lost.

## Is it the right tool?

| You want | Use |
|---|---|
| Many databases on one address by host name, with cancels that work | pgvhost |
| TLS that ends at the database itself, or client certificates | [Traefik](https://doc.traefik.io/traefik/reference/routing-configuration/tcp/tls/) with TLS passthrough. Cancels sent in the clear, as `psql` does, are not routed |
| Fewer connections to the database, or routing by database name | [PgBouncer](https://www.pgbouncer.org/) |
| Many tenants with pooling, and a database to manage them | [Supavisor](https://github.com/supabase/supavisor) |

A pooler and pgvhost fit together: point a route at PgBouncer.

## More

- [Settings](docs/settings.md)
- [How routing works](docs/routing.md)
- [Performance](docs/performance.md)
- [Security](SECURITY.md) and [contributing](CONTRIBUTING.md)

## Licence

[Apache-2.0](LICENSE). See [NOTICE](NOTICE).
