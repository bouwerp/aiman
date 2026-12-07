// Unit tests for the kit's mermaid source theming (themeSource in kit.js).
// Runs kit.js in a vm with stub tokens, so it needs no browser:
//   node --test internal/artifact/kit/mermaid_test.mjs
import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));

const TOKENS = {
  fg: "#e4eaf0", sunk: "#141b22", surface: "#18212a",
  new: "#3fb950", "new-soft": "#123a1f", chg: "#d29922", "chg-soft": "#3a2c0f", del: "#f85149", "del-soft": "#3d1416",
  c1: "#9a9cf8", "c1-soft": "#272a55", c2: "#c98bf0", "c2-soft": "#3a2350", c3: "#8fb3d9", "c3-soft": "#283340",
  c4: "#e0a070", "c4-soft": "#40301f", c5: "#70d0b0", "c5-soft": "#1f4038",
};

function loadKit() {
  const root = { dataset: { kitAuto: "off" } };
  const ctx = {
    document: { documentElement: root, readyState: "complete" },
    getComputedStyle: () => ({ getPropertyValue: (n) => TOKENS[n.slice(2)] ?? "" }),
    matchMedia: () => ({ matches: true }),
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(here, "kit.js"), "utf8"), ctx);
  return ctx.window.aimanKit.themeSource;
}

const themeSource = loadKit();
const classDef = (out, name) => out.split("\n").find((l) => l.trim().startsWith(`classDef ${name} `));

test("c1 to c5 classDefs become the concern tokens", () => {
  const src = ["flowchart LR", ...[1, 2, 3, 4, 5].map((i) => `    classDef c${i} fill:#d4f7d4`), "    a:::c1"].join("\n");
  const out = themeSource(src);
  for (const i of [1, 2, 3, 4, 5]) {
    assert.equal(classDef(out, `c${i}`).trim(),
      `classDef c${i} fill:${TOKENS[`c${i}-soft`]},stroke:${TOKENS[`c${i}`]},color:${TOKENS.fg},stroke-width:1.6px`);
  }
  assert.ok(!out.includes("#d4f7d4"));
});

test("a used kit class with no classDef is defined", () => {
  const out = themeSource("flowchart LR\n    a[A]:::c3 --> b[B]\n    class b changed\n");
  assert.match(classDef(out, "c3"), new RegExp(`fill:${TOKENS["c3-soft"]},stroke:${TOKENS.c3},color:${TOKENS.fg}`));
  assert.match(classDef(out, "changed"), new RegExp(`fill:${TOKENS["chg-soft"]},stroke:${TOKENS.chg}`));
  assert.equal(out.match(/classDef c3 /g).length, 1);
});

test("a defined kit class is not defined twice", () => {
  const out = themeSource("flowchart LR\n    classDef new fill:#d4f7d4\n    a:::new\n");
  assert.equal(out.match(/classDef new /g).length, 1);
});

test("an unknown light fill gets dark text", () => {
  const out = themeSource("flowchart LR\n    classDef pale fill:#d4f7d4,stroke:#333\n    a:::pale\n");
  assert.equal(classDef(out, "pale").trim(), "classDef pale fill:#d4f7d4,stroke:#333,color:#111418");
  const short = themeSource("flowchart LR\n    classDef y fill:#ff0\n");
  assert.match(classDef(short, "y"), /color:#111418$/);
});

test("an unknown dark fill gets light text", () => {
  const out = themeSource("flowchart LR\n    classDef deep fill:#1a237e\n    style a fill:rgb(20,20,60)\n");
  assert.match(classDef(out, "deep"), /fill:#1a237e,color:#f5f7fa$/);
  assert.match(out, /style a fill:rgb\(20,20,60\),color:#f5f7fa/);
});

test("an explicit color is kept", () => {
  const out = themeSource("flowchart LR\n    classDef mine fill:#1a237e,color:#ff0000\n");
  assert.equal(classDef(out, "mine").trim(), "classDef mine fill:#1a237e,color:#ff0000");
});

test("a fill the kit cannot parse is left alone", () => {
  const out = themeSource("flowchart LR\n    classDef named fill:teal\n");
  assert.equal(classDef(out, "named").trim(), "classDef named fill:teal");
});

test("sequence rects map to theme backgrounds", () => {
  const src = "sequenceDiagram\n    rect rgb(212,247,212)\n    A->>B: x\n    end\n    rect rgb(253, 233, 184)\n    B->>A: y\n    end\n    rect rgba(200,220,255,0.5)\n    A->>B: z\n    end\n";
  const out = themeSource(src);
  assert.match(out, /rect rgb\(18,58,31\)/);
  assert.match(out, /rect rgb\(58,44,15\)/);
  assert.match(out, /rect rgb\(20,27,34\)/);
  assert.ok(!out.includes("200,220,255"));
});
