# How routing works

## From a connection to a database

1. A client connects. It either asks for TLS with Postgres' `SSLRequest`, which the router accepts, or begins TLS at once (`sslnegotiation=direct`).
2. In the TLS handshake the client names the host it wants. The router shows a certificate for it.
3. The client sends its startup message: user, database and options. The router finds the route, connects to its database and passes the message on.
4. From then on bytes are copied both ways. The router changes two things only: the cancel key, and the list of sign-in methods, both described below.

`GSSENCRequest` is declined, so a client goes on to TLS. A client that does not encrypt is refused.

## The name

| The client sends | Route |
|---|---|
| A server name | The route with that hostname |
| No server name, and `options=route=shop` | The route named `shop` |
| Both | They must be the same route |
| Neither | Refused |

libpq sends a server name since Postgres 14, unless the host is an IP address or `sslsni=0`. Some drivers need the TLS option set by hand. In a connection URL the option is `?options=route%3Dshop`. The router removes it before the database sees it; other options stay.

Every route can be reached by its name this way. A route is an address, not a permission: the database decides who may sign in.

## Refusals

| SQLSTATE | When |
|---|---|
| `3D000` | No route has this name |
| `57P03` | The database did not accept a connection within the handshake timeout, or the router is stopping. Safe to try again |
| `53300` | The route, or the whole router, has `max_sessions` open. Safe to try again |
| `08004` | No name was sent, two names disagree, or the route option was given twice |
| `28000` | The client did not encrypt |
| `08P01` | The client broke the protocol |

## Cancel

To cancel a query a client opens a second connection and sends a key it was given at sign-in. Many clients, `psql` included, send it with no TLS and no server name, so the key is all there is to go by.

The router therefore gives each session a random key of its own and remembers which database it stands for. A cancel goes only to that database, with that database's own key, and a key the router did not issue goes nowhere.

- The process id a client shows, such as `%p` in the `psql` prompt, is the router's. `select pg_backend_pid()` is the database's.
- Keys live in the router's memory, so a cancel must reach the router that holds the session.
- A cancel sent in the clear shows its key to the network, as with Postgres itself. The worst use of it is to cancel that session's queries.

## Authentication

The database signs users in, and the router passes the exchange through. It never stores a password. `scram-sha-256` is recommended. `cert` cannot work, as the client's certificate stops at the router. GSSAPI and SSPI are not tested.

### Channel binding

SCRAM can tie a sign-in to the server's certificate (`SCRAM-SHA-256-PLUS`), so that nothing sits between client and database. A router that ends TLS does sit between them. What happens, tested with `psql` 18 and node-postgres 8.23 on Postgres 18:

| Router to database | `psql`, default | `psql`, `channel_binding=require` | node-postgres, default |
|---|---|---|---|
| `tls: disable` | works | refused by `psql` | works |
| TLS, the database has its own certificate | **refused by the database** | refused by `psql` | works |
| TLS, the same certificate as the router | works, with channel binding | works | works |

- The refusal reads `SCRAM channel binding negotiation error`. The database offers channel binding, the router has to take it off the list, and libpq reports that it could have used it, which the database treats as an attack. Set `channel_binding=disable` in the client.
- Or give the databases the router's certificate, for example one wildcard certificate for both. The binding is a hash of the certificate, so it then holds end to end.

## Stopping

On `SIGTERM` or `SIGINT` the router:

1. answers 503 on `/readyz` and refuses new sessions with `57P03`
2. waits up to `drain_timeout` for open sessions to end, and still delivers cancels
3. closes the sessions left and exits

A second signal is ignored. An application pool keeps its connections open while idle, so expect the full timeout. Give the container more time than that: Docker allows 10 seconds unless `stop_grace_period` says otherwise.
