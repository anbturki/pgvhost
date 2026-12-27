import assert from "node:assert/strict";
import { chmodSync, existsSync, mkdirSync, readFileSync, rmSync } from "node:fs";
import { after, before, test } from "node:test";
import { fileURLToPath } from "node:url";
import { compose, psql, remove, type Result, start, until, writeConfig, writeRawConfig } from "./stack.mts";

const folder = fileURLToPath(new URL(".work/setup", import.meta.url));
const written = `${folder}/config.yaml`;
const WHO = "select name from me";

const names = ["-domain", "db.test", "-cert", "/certs/router/cert.pem", "-key", "/certs/router/key.pem"];
const shop = ["-database", "shop=postgres://shop.internal?sslmode=disable"];
const blog = ["-database", "blog=postgres://blog.internal:5432/postgres?sslrootcert=/certs/blog/ca.pem"];

function setup(...flags: string[]): Promise<Result> {
  const place = ["-v", `${folder}:/setup`, "-e", "PGVHOST_CONFIG=/setup/config.yaml"];
  return compose("run", "--rm", "--no-deps", "-T", ...place, "router", "setup", ...flags);
}

before(async () => {
  rmSync(folder, { recursive: true, force: true });
  mkdirSync(folder, { recursive: true });
  // The image runs as a user of its own, which has to write here.
  chmodSync(folder, 0o777);
  await start();
});

after(async () => {
  await remove();
  rmSync(folder, { recursive: true, force: true });
});

test("setup writes nothing while a database or the certificate is wrong", async () => {
  const absent = await setup(...names, ...shop, "-database", "absent=absent.internal?sslmode=disable");
  assert.equal(absent.code, 1);
  assert.match(absent.output, /database absent at absent\.internal:5432 does not answer/);

  const untrusted = await setup(...names, "-database", "blog=blog.internal");
  assert.match(untrusted.output, /certificate signed by unknown authority/);

  const uncovered = await setup(...names, ...shop, "-domain", "example.com");
  assert.match(uncovered.output, /does not cover shop\.example\.com/);

  const password = await setup(...names, "-database", "shop=postgres://ana:hunter2@shop.internal");
  assert.match(password.output, /leave out the user and password/);
  assert.doesNotMatch(password.output, /hunter2/);
  assert.equal(existsSync(written), false);
});

test("the router serves what setup wrote, and setup never writes over it", async () => {
  const made = await setup(...names, ...shop, ...blog);
  assert.equal(made.code, 0, made.output);
  writeConfig("vault");
  await until("the old route is served", async () => (await psql("host=shop.db.test", WHO)).output === "vault");
  writeRawConfig(readFileSync(written, "utf8"));
  await until("the new route is served", async () => (await psql("host=shop.db.test", WHO)).output === "shop");
  assert.equal((await psql("host=blog.db.test channel_binding=disable", WHO)).output, "blog");

  const again = await setup(...names, ...shop);
  assert.equal(again.code, 1);
  assert.match(again.output, /never writes over a file/);
});
