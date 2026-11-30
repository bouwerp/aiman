// Acceptance test for docs/specs/local-agents.md §4 (piece P3). Do not edit.
// Run by TestP3PluginNode with AIMAN_PLUGIN set to the installed server.ts.
import { test } from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, writeFileSync, readFileSync, existsSync, chmodSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const dir = mkdtempSync(join(tmpdir(), "aiman-oc-"));
const log = join(dir, "reports.log");
const fake = join(dir, "aiman");
writeFileSync(fake, `#!/bin/sh\ncat >> ${log}\necho >> ${log}\n`);
chmodSync(fake, 0o700);
process.env.AIMAN_ENV = "1";
process.env.AIMAN_ID = "11111111-2222-3333-4444-555555555555";
process.env.AIMAN_BIN_PATH = fake;

const plugin = (await import(process.env.AIMAN_PLUGIN)).default;

function feed(events) {
  let release;
  const done = new Promise((r) => (release = r));
  const ctx = {
    event: {
      subscribe: ({ signal } = {}) => ({
        async *[Symbol.asyncIterator]() {
          for (const e of events) yield e;
          await new Promise((r) => signal?.addEventListener("abort", r));
          release();
        },
      }),
    },
    session: { hook: async () => ({ dispose: async () => {} }) },
  };
  return { ctx, done };
}

async function reports() {
  for (let i = 0; i < 50; i++) {
    await new Promise((r) => setTimeout(r, 100));
    if (existsSync(log)) {
      const lines = readFileSync(log, "utf8").split("\n").filter((l) => l.trim());
      if (lines.length >= 5) return lines.map((l) => JSON.parse(l));
    }
  }
  return existsSync(log) ? readFileSync(log, "utf8").split("\n").filter((l) => l.trim()).map((l) => JSON.parse(l)) : [];
}

test("plugin reports identity and state with vendor opencode", async () => {
  assert.equal(typeof plugin.setup, "function");
  const ev = (type, data) => ({ id: type, created: Date.now(), type, data });
  const { ctx } = feed([
    ev("session.created", { sessionID: "ses_1" }),
    ev("session.execution.started", { sessionID: "ses_1" }),
    ev("permission.asked", { sessionID: "ses_1", title: "Run rm" }),
    ev("permission.replied", { sessionID: "ses_1" }),
    ev("session.execution.succeeded", { sessionID: "ses_1" }),
  ]);
  const cleanup = await plugin.setup(ctx, { lean: [] });
  const got = await reports();
  if (typeof cleanup === "function") cleanup();
  assert.ok(got.length >= 5, `reports: ${JSON.stringify(got)}`);
  for (const r of got) {
    assert.equal(r.vendor, "opencode");
    assert.equal(r.source, "lifecycle");
    assert.equal(r.session_id, "ses_1");
    assert.ok(Number.isFinite(r.seq));
  }
  // Reports run in child processes, so the log order can differ; seq is the order.
  got.sort((a, b) => a.seq - b.seq);
  assert.equal(new Set(got.map((r) => r.seq)).size, got.length, "seq must be unique");
  const states = got.map((r) => r.state).filter(Boolean);
  assert.deepEqual(states.slice(-4), ["working", "waiting_input", "working", "idle"]);
});
