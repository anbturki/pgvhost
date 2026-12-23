import assert from "node:assert/strict";
import { connect } from "node:net";
import { after, before, test } from "node:test";
import { setTimeout as sleep } from "node:timers/promises";
import pg from "pg";
import {
  askDatabase,
  compose,
  composeOrThrow,
  metric,
  psql,
  psqlInterruptedAfter,
  readiness,
  remove,
  routerPort,
  runningQueries,
  start,
  until,
  writeConfig,
  writeRawConfig,
} from "./stack.mts";

const WHO = "select name from me";
let ca = "";

// The driver has it, its type declarations do not.
type CancellingClient = pg.Client & { cancel(client: pg.Client, query: pg.Query): void };

function nodeClient(serverName: string, options?: string): pg.Client {
  const client = new pg.Client({
    host: "127.0.0.1",
    port: routerPort,
    user: "postgres",
    password: "test",
    database: "postgres",
    options,
    ssl: { ca, servername: serverName },
  });
  client.on("error", () => {});
  return client;
}

async function askFromNode(serverName: string, sql: string): Promise<unknown> {
  const client = nodeClient(serverName);
  await client.connect();
  try {
    const { rows } = await client.query<{ name: string }>(sql);
    return rows[0]?.name;
  } finally {
    await client.end();
  }
}

before(async () => {
  await start();
  ca = await composeOrThrow("exec", "-T", "client", "cat", "/certs/router/ca.pem");
});

after(remove);

test("a name reaches its own database, from psql and from Node.js", async () => {
  const answers = await Promise.all([
    psql("host=shop.db.test", WHO),
    psql("host=vault.db.test", WHO),
    psql("host=shop.db.test sslnegotiation=direct", WHO),
    psql("host=vault.db.test sslnegotiation=direct", WHO),
    psql("host=shop.db.test sslsni=0 options=route=blog channel_binding=disable", WHO),
  ]);
  assert.deepEqual(
    answers.map(({ output }) => output),
    ["shop", "vault", "shop", "vault", "blog"],
  );
  assert.equal(await askFromNode("shop.db.test", WHO), "shop");
  assert.equal(await askFromNode("blog.db.test", WHO), "blog");
});

test("a client that names no database it may reach is told why", async () => {
  const [unknown, unnamed, disagreeing, clear, absent] = await Promise.all([
    psql("host=stray.db.test", WHO),
    psql("host=shop.db.test sslsni=0", WHO),
    psql("host=shop.db.test options=route=blog", WHO),
    psql("host=shop.db.test sslmode=disable", WHO),
    psql("host=absent.db.test", WHO),
  ]);
  assert.match(unknown.output, /FATAL: {2}No database answers to this name/);
  assert.match(unnamed.output, /FATAL: {2}Connect with the database's host name/);
  assert.match(disagreeing.output, /FATAL: {2}The host name and the route option name different databases/);
  assert.match(clear.output, /FATAL: {2}The connection must be encrypted/);
  assert.match(absent.output, /FATAL: {2}The database cannot accept connections right now/);
  await assert.rejects(askFromNode("stray.db.test", WHO), { code: "3D000" });
});

test("a full route refuses the next client until a session ends", async () => {
  const first = nodeClient("narrow.db.test");
  await first.connect();
  await assert.rejects(askFromNode("narrow.db.test", WHO), { code: "53300" });
  assert.equal(await askFromNode("shop.db.test", WHO), "shop");
  await first.end();
  await until("the route has room", () => askFromNode("narrow.db.test", WHO).then(() => true, () => false));
});

test("a cancel stops the query of its own session only", async () => {
  const bystander = psql("host=shop.db.test", "select 'finished' from pg_sleep(12) /* bystander */");
  const interrupted = await psqlInterruptedAfter(5, "host=shop.db.test", "select pg_sleep(100) /* from psql */");
  assert.match(interrupted.output, /canceling statement due to user request/);
  assert.equal(await runningQueries("shop", "from psql"), 0);

  const overTLS = await psqlInterruptedAfter(5, "host=vault.db.test", "select pg_sleep(100) /* over tls */");
  assert.match(overTLS.output, /canceling statement due to user request/);

  const client = nodeClient("shop.db.test");
  await client.connect();
  const query = new pg.Query("select pg_sleep(100)");
  const failure = new Promise<Error>((resolve) => query.once("error", resolve));
  client.query(query);
  await sleep(500);
  (nodeClient("shop.db.test") as CancellingClient).cancel(client, query);
  assert.match((await failure).message, /canceling statement due to user request/);
  await client.end();
  assert.equal((await bystander).output, "finished");
});

test("SCRAM works, and channel binding only where the certificate is shared", async () => {
  const [plain, ownCertificate, ownCertificateNoBinding, shared, plainRequired] = await Promise.all([
    psql("host=shop.db.test", WHO),
    psql("host=blog.db.test", WHO),
    psql("host=blog.db.test channel_binding=disable", WHO),
    psql("host=vault.db.test channel_binding=require", WHO),
    psql("host=shop.db.test channel_binding=require", WHO),
  ]);
  assert.equal(plain.output, "shop");
  assert.match(ownCertificate.output, /SCRAM channel binding negotiation error/);
  assert.equal(ownCertificateNoBinding.output, "blog");
  assert.equal(shared.output, "vault");
  assert.match(plainRequired.output, /channel binding is required/);
});

test("a client that says nothing is closed at the handshake timeout", async () => {
  const began = Date.now();
  const socket = connect(routerPort, "127.0.0.1");
  socket.resume();
  await new Promise((resolve) => socket.once("close", resolve));
  const seconds = (Date.now() - began) / 1000;
  assert.ok(seconds > 4 && seconds < 10, `closed after ${seconds} s`);
});

test("a route change keeps live sessions, and a broken file changes nothing", async () => {
  const live = nodeClient("shop.db.test");
  await live.connect();
  writeConfig("vault");
  await until("shop leads to vault", async () => (await psql("host=shop.db.test", WHO)).output === "vault");
  assert.equal((await live.query<{ name: string }>(WHO)).rows[0]?.name, "shop");

  writeRawConfig("routes: [{ name: shop, upstream: { hots: nowhere } }]");
  await until("the broken file is refused", async () => (await metric('pgvhost_config_reloads_total{result="refused"}')) === 1);
  assert.equal((await psql("host=shop.db.test", WHO)).output, "vault");
  assert.equal((await live.query<{ name: string }>(WHO)).rows[0]?.name, "shop");
  assert.equal((await compose("exec", "-T", "router", "/pgvhost", "healthcheck")).code, 0);

  writeConfig("shop");
  await until("shop leads back to shop", async () => (await psql("host=shop.db.test", WHO)).output === "shop");
  await live.end();
});

test("a stopping router ends its sessions before itself", async () => {
  const idle = nodeClient("shop.db.test");
  await idle.connect();
  const idleClosed = new Promise((resolve) => idle.once("end", resolve));
  const finishing = psql(
    "host=shop.db.test",
    "do $$ begin while (select count(*) from me) = 1 loop perform pg_sleep(0.2); end loop; end $$ /* finishing */; select 'finished'",
  );
  const interrupted = psql("host=blog.db.test channel_binding=disable", "select pg_sleep(100) /* to interrupt */");
  await until("both queries run", async () => {
    const running = await Promise.all([runningQueries("shop", "finishing"), runningQueries("blog", "to interrupt")]);
    return running.every((count) => count === 1);
  });

  await composeOrThrow("kill", "-s", "TERM", "router");
  await until("the router is not ready", async () => (await readiness()) === 503);
  const [refused] = await Promise.all([
    psql("host=shop.db.test", WHO),
    askDatabase("shop", "insert into me values ('released')"),
    composeOrThrow("exec", "-T", "client", "pkill", "-INT", "-f", "to interrupt"),
  ]);
  assert.match(refused.output, /FATAL: {2}The router is shutting down/);
  assert.match((await finishing).output, /finished/);
  assert.match((await interrupted).output, /canceling statement due to user request/);
  await idleClosed;
  await until("the router has stopped", async () => (await composeOrThrow("ps", "-aq", "--status", "exited", "router")) !== "");
  assert.match(await composeOrThrow("ps", "-a", "--format", "{{.ExitCode}}", "router"), /^0$/);
});
