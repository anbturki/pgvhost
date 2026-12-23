# Performance

Measured on one busy laptop. Read the numbers as a rough size, not a limit, and measure on your own machines.

| Path | One `select 1`, ms | New sessions per second |
|---|---|---|
| Direct, no TLS | 0.087 (0.063 to 0.124) | 66 (34 to 117) |
| Direct, TLS | 0.113 (0.071 to 0.242) | 75 (26 to 96) |
| Router, TLS to it only | 0.425 (0.131 to 0.570) | 52 (8 to 68) |
| Router, TLS on both sides | 0.312 (0.207 to 0.366) | 48 (21 to 81) |

Each cell is the median of eight rounds, with the lowest and highest round.

- **Per query** the router added a fraction of a millisecond, on a network with almost no delay of its own. It is one more hop, so add the real network time to it.
- **New sessions** were slower through the router, which opens a second connection for each one. The direct rates are low too: signing in to Postgres was the larger cost here. Keep sessions open with a pool.
- **The rounds differ too much to rank the paths that are close**, such as the two router rows.

## Method

```bash
scripts/bench.sh 8 3
```

- `pgbench` 18 with `select 1`, 3 seconds for each path in each round. The paths take turns, so a busy moment does not hit one path only.
- Latency: one client on one open session. New sessions: four clients that connect, sign in with SCRAM, run one query and leave (`-C`).
- Postgres 18, the router and `pgbench` were containers on the same machine: an Apple M3 Max, Docker with 8 processors and 16 GB. Other work was running, with a load average of about 50 to 65 on 14 cores.

Not measured: throughput of large results, many idle sessions, memory, or a real network.
