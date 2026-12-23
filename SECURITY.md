# Security

Report a vulnerability privately, through this repository's **Security** tab, **Report a vulnerability**. Please do not open a public issue for it.

The project is provided as is: there is no promised response time.

Before you put the router on the internet:

- use `sslmode=verify-full` in every client: it is what proves the client reached your router
- use `tls: disable` for a route only when the network between the router and that database is private
- let the databases accept connections from the router only, and require `scram-sha-256` there
- remember that a rule in `pg_hba.conf` for the router's address applies to every client: never `trust` it
- set `max_sessions` on each route, so that the routes to one database server add up to less than its `max_connections`: a client holds a Postgres connection from before it signs in, so without the limit strangers can fill the database
- limit connections per address in front of the router: its own limits count all clients together, so one address can use them up, and enough silent connections, `max_sessions` and 100 more, keep others out until the handshake timeout, cancels too
- to find who tried a password, join the router's log to the database's: see [Health and metrics](docs/settings.md#health-and-metrics)
- keep the metrics port private: it names your routes
- protect the certificate's key and the router's host: whoever holds them can read the traffic
