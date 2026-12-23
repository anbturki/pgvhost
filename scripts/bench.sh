#!/bin/sh
# Compares sessions through the router with sessions straight to the same databases, on the
# containers of the end-to-end tests. Each round measures every path once, in turn, so a busy
# machine slows them alike. Prints the median, lowest and highest round.
set -eu
cd "$(dirname "$0")/../e2e"
rounds="${1:-5}"
seconds="${2:-3}"
results="$(mktemp)"
trap 'rm -f "$results"; docker compose down -v --timeout 5 >/dev/null 2>&1' EXIT INT TERM

node -e 'import("./stack.mts").then((stack) => stack.start())'

in_client() { docker compose exec -T client sh -c "$1"; }
in_client "echo 'select 1' >/tmp/one.sql"

measure() {
	report="$(in_client "pgbench '$2 dbname=postgres' -n -f /tmp/one.sql -T $seconds $3" 2>/dev/null)"
	echo "$report" | sed -n "s/^$4 = \([0-9.]*\).*/\1/p" | while read -r value; do echo "$1	$value" >>"$results"; done
}

round=1
while [ "$round" -le "$rounds" ]; do
	for path in \
		"direct, no TLS|host=shop sslmode=disable" \
		"direct, TLS|host=vault-upstream.db.test" \
		"router, TLS to it only|host=shop.db.test" \
		"router, TLS on both sides|host=vault.db.test"; do
		name="${path%%|*}"
		connection="${path#*|}"
		measure "one query, ms: $name" "$connection" "-c 1" "latency average"
		measure "new sessions per second: $name" "$connection" "-c 4 -j 2 -C" "tps"
	done
	round=$((round + 1))
done

sort -t'	' -k1,1 -k2,2n "$results" | awk -F'\t' '
	function flush() { if (n) printf "%-52s median %9.3f   lowest %9.3f   highest %9.3f\n", name, v[int((n + 1) / 2)], v[1], v[n] }
	$1 != name { flush(); name = $1; n = 0 }
	{ v[++n] = $2 }
	END { flush() }'
