import { test } from "node:test";
import assert from "node:assert/strict";
import { randomBytes } from "node:crypto";
import { Scrubber, createOutput } from "./lib/scrub.mjs";
import { randomSecret } from "./lib/state.mjs";

function capture(scrubber) {
  const lines = [];
  const out = createOutput(scrubber, { out: (t) => lines.push(t), err: (t) => lines.push(t) });
  return { out, text: () => lines.join("") };
}

test("known secrets never reach the output, raw or URL-encoded", () => {
  for (let i = 0; i < 50; i++) {
    const secrets = [randomSecret(24), randomSecret(48), randomSecret(18), `p@ss/${randomBytes(6).toString("hex")}+=`];
    const { out, text } = capture(new Scrubber(secrets));
    for (const secret of secrets) {
      out.info(`value ${secret} end`);
      out.error(new Error(`failed with ${encodeURIComponent(secret)}`));
      out.info(`postgres://brain:${secret}@127.0.0.1:5432/brain`);
    }
    for (const secret of secrets) {
      assert.ok(!text().includes(secret), "raw secret leaked");
      assert.ok(!text().includes(encodeURIComponent(secret)), "encoded secret leaked");
    }
  }
});

test("unknown secrets are caught by pattern", () => {
  const { out, text } = capture(new Scrubber());
  const jwt = `eyJ${randomSecret(12)}.${randomSecret(30)}.${randomSecret(30)}`;
  const apiToken = `brain_${randomSecret(24)}`;
  const hex = randomBytes(32).toString("hex");
  const dsnPassword = randomSecret(16);
  out.info(`Authorization: Bearer ${apiToken}`);
  out.info(`token ${jwt}`);
  out.info(`DSN postgres://brain:${dsnPassword}@127.0.0.1:1/brain?sslmode=disable`);
  out.info(`BRAIN_JWT_SECRET=${randomSecret(8)} password: "${randomSecret(8)}"`);
  out.info(`digest ${hex}`);
  const printed = text();
  for (const secret of [jwt, apiToken, hex, dsnPassword]) assert.ok(!printed.includes(secret), `leaked ${secret.slice(0, 6)}`);
  assert.ok(!/password: "[^\[]/.test(printed));
  assert.ok(printed.includes("postgres://[redacted]@127.0.0.1"));
});

test("plain stand output is left alone", () => {
  const { out, text } = capture(new Scrubber([randomSecret()]));
  out.info("url:         http://127.0.0.1:18451");
  out.info("credentials: /tmp/lv24-brain-console-stand/creds/<login>.txt");
  out.info("  carol  member");
  assert.equal(text(), "url:         http://127.0.0.1:18451\ncredentials: /tmp/lv24-brain-console-stand/creds/<login>.txt\n  carol  member\n");
});

test("a secret that contains another is removed whole", () => {
  const short = "abcd1234";
  const long = `${short}efgh5678`;
  const scrubber = new Scrubber([short, long]);
  assert.equal(scrubber.scrub(`x ${long} y`), "x [redacted] y");
});
