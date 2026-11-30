// Acceptance test for docs/specs/local-agents.md §6 (piece P5). Do not edit.
// Run by TestP5LeanNode with AIMAN_PLUGIN set to the installed server.ts.
import { test } from "node:test";
import assert from "node:assert/strict";

process.env.AIMAN_ENV = "0"; // no reports in this test
const plugin = (await import(process.env.AIMAN_PLUGIN)).default;

function fakeCtx() {
  const hooks = [];
  const ctx = {
    event: { subscribe: () => ({ async *[Symbol.asyncIterator]() {} }) },
    session: {
      hook: async (name, fn, scope) => {
        hooks.push({ name, fn, scope });
        return { dispose: async () => {} };
      },
    },
  };
  return { ctx, hooks };
}

const skills = (names) =>
  "<available_skills>\n" +
  names.map((n) => `  <skill>\n    <name>${n}</name>\n    <description>d ${n}</description>\n  </skill>`).join("\n") +
  "\n</available_skills>";

test("lean registers one scoped context hook per provider and slims the request", async () => {
  const { ctx, hooks } = fakeCtx();
  const cleanup = await plugin.setup(ctx, { lean: ["aiman-p4", "aiman-other"] });
  await new Promise((r) => setTimeout(r, 50));
  const ctxHooks = hooks.filter((h) => h.name === "context");
  assert.deepEqual(ctxHooks.map((h) => h.scope?.providerID).sort(), ["aiman-other", "aiman-p4"]);

  const event = {
    tools: { execute: {}, websearch: {}, webfetch: {}, read: {}, shell: {} },
    system: [
      { type: "text", text: "Header\n# Code Mode\nCall tools inside execute.\n## Code Mode tools (call only inside `execute`)\n- tools.x()\n" + skills(["aiman", "git", "aiman-harness", "jira"]) + "\nFooter" },
      { type: "text", text: "no skills here" },
    ],
    options: {},
  };
  await ctxHooks[0].fn(event);
  assert.deepEqual(Object.keys(event.tools).sort(), ["read", "shell"]);
  const text = event.system[0].text;
  assert.ok(text.startsWith("Header\n<available_skills>") && text.endsWith("\nFooter"), text);
  assert.ok(!text.includes("Code Mode") && !text.includes("execute"), text);
  assert.ok(text.includes("<name>aiman</name>") && text.includes("<name>aiman-harness</name>"), text);
  assert.ok(!text.includes("<name>git</name>") && !text.includes("<name>jira</name>"), text);
  assert.equal(event.system[1].text, "no skills here");
  if (typeof cleanup === "function") cleanup();
});

test("no lean list registers no context hook", async () => {
  for (const opts of [{ lean: [] }, {}, undefined]) {
    const { ctx, hooks } = fakeCtx();
    const cleanup = await plugin.setup(ctx, opts);
    await new Promise((r) => setTimeout(r, 20));
    assert.equal(hooks.filter((h) => h.name === "context").length, 0);
    if (typeof cleanup === "function") cleanup();
  }
});
