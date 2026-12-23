import { execFile, type ExecFileException } from "node:child_process";
import { mkdirSync, writeFileSync } from "node:fs";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";

const folder = fileURLToPath(new URL(".", import.meta.url));
const configFolder = `${folder}.work`;

export const routerPort = Number(process.env.PGVHOST_TEST_PORT ?? 3826);
const metricsPort = Number(process.env.PGVHOST_TEST_METRICS_PORT ?? 3827);

export const DATABASES = ["shop", "blog", "vault"] as const;
export type Database = (typeof DATABASES)[number];

export type Result = { code: number; output: string };

function exitCodeOf(error: ExecFileException | null): number {
  if (error === null) return 0;
  return typeof error.code === "number" ? error.code : 1;
}

export function compose(...args: string[]): Promise<Result> {
  return new Promise((resolve) => {
    execFile("docker", ["compose", ...args], { cwd: folder }, (error, stdout, stderr) => {
      resolve({ code: exitCodeOf(error), output: `${stdout}${stderr}`.trim() });
    });
  });
}

export async function composeOrThrow(...args: string[]): Promise<string> {
  const { code, output } = await compose(...args);
  if (code !== 0) throw new Error(`docker compose ${args.join(" ")}: ${output}`);
  return output;
}

export function psql(connection: string, sql: string): Promise<Result> {
  return compose("exec", "-T", "client", "psql", connection, "-Atc", sql);
}

export function psqlInterruptedAfter(seconds: number, connection: string, sql: string): Promise<Result> {
  return compose("exec", "-T", "client", "timeout", "-s", "INT", String(seconds), "psql", connection, "-Atc", sql);
}

export function askDatabase(database: Database, sql: string): Promise<string> {
  return composeOrThrow("exec", "-T", database, "psql", "-U", "postgres", "-Atc", sql);
}

export async function runningQueries(database: Database, marker: string): Promise<number> {
  const sql = `select count(*) from pg_stat_activity where state = 'active' and pid <> pg_backend_pid() and query like '%${marker}%'`;
  return Number(await askDatabase(database, sql));
}

const upstreams: Record<Database, string> = {
  shop: "{ host: shop.internal, tls: disable }",
  blog: "{ host: blog.internal, ca_file: /certs/blog/ca.pem }",
  vault: "{ host: vault-upstream.db.test, ca_file: /certs/router/ca.pem }",
};

export function writeConfig(shopGoesTo: Database): void {
  writeRawConfig(`
handshake_timeout: 5s
drain_timeout: 20s
certificates:
  - { cert_file: /certs/router/cert.pem, key_file: /certs/router/key.pem }
routes:
  - { name: shop, hostnames: [shop.db.test], upstream: ${upstreams[shopGoesTo]} }
  - { name: blog, hostnames: [blog.db.test], upstream: ${upstreams.blog} }
  - { name: vault, hostnames: [vault.db.test], upstream: ${upstreams.vault} }
  - { name: narrow, hostnames: [narrow.db.test], max_sessions: 1, upstream: ${upstreams.shop} }
  - { name: absent, hostnames: [absent.db.test], upstream: { host: absent.internal, tls: disable } }
`);
}

export function writeRawConfig(content: string): void {
  mkdirSync(configFolder, { recursive: true });
  writeFileSync(`${configFolder}/config.yaml`, content);
}

export async function metric(line: string): Promise<number> {
  const response = await fetch(`http://127.0.0.1:${metricsPort}/metrics`);
  const found = (await response.text()).split("\n").find((entry) => entry.startsWith(`${line} `));
  return found === undefined ? 0 : Number(found.slice(line.length + 1));
}

export async function readiness(): Promise<number> {
  return (await fetch(`http://127.0.0.1:${metricsPort}/readyz`)).status;
}

export async function until(what: string, holds: () => Promise<boolean>): Promise<void> {
  const deadline = Date.now() + 30_000;
  while (!(await holds())) {
    if (Date.now() > deadline) throw new Error(`still not so after 30 s: ${what}`);
    await sleep(200);
  }
}

export async function start(): Promise<void> {
  writeConfig("shop");
  await composeOrThrow("up", "-d", "--wait", "router", "client");
  await Promise.all(
    DATABASES.map((name) => askDatabase(name, `create table if not exists me as select '${name}'::text as name`)),
  );
}

export async function remove(): Promise<void> {
  await composeOrThrow("down", "-v", "--timeout", "5");
}
