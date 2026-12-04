// Acceptance tests for docs/specs/artifacts.md piece K (theme kit). Do not edit.
// Renders testdata/page.html (the design page) with the kit under the Worker's
// CSP in Chromium: 3 themes x 2 modes, every diagram drawn, nothing wider than
// the page at 1100 and 390 px, no page errors.
//
// Acceptance tests for docs/specs/ART-STYLE.md piece K. Do not edit.
// The later tests render testdata/style.html (the reference page in kit
// classes) and testdata/xychart.html: markers keyed to notes, concern colours
// c1-c5 apart from each other and from the delta and accent colours, chip and
// legend contrast, no colour literals in the page, R11 figure sizing, and
// xychart series coloured by "%% series:" with a legend under the chart.
//
// Needs Playwright with Chromium. Run from e2e/console after npm ci:
//   cd e2e/console && npm ci && node --test ../../internal/artifact/kit/kit_test.mjs
// or set NODE_PATH to a node_modules that holds playwright.
import test from "node:test";
import assert from "node:assert/strict";
import { loadChromium, serve, THEMES, SCHEMES, BROWSER_HELPERS, themeURL } from "./testlib.mjs";

const chromium = await loadChromium();
if (!chromium) {
  test("kit (skipped: playwright not installed)", { skip: true }, () => {});
}

if (chromium) {
  test("themes, modes and fit", { timeout: 180000 }, async () => {
    const srv = await serve();
    const base = `http://127.0.0.1:${srv.address().port}/`;
    const browser = await chromium.launch();
    try {
      for (const theme of THEMES) {
        for (const scheme of SCHEMES) {
          for (const width of [1100, 390]) {
            const page = await browser.newPage({ viewport: { width, height: 1200 }, colorScheme: scheme });
            const errors = [];
            page.on("pageerror", (e) => errors.push(String(e.message || e)));
            await page.goto(base);
            await page.evaluate((t) => { document.documentElement.dataset.kitTheme = t; return window.aimanKit.render(); }, theme);
            await page.waitForFunction(() => {
              const pres = [...document.querySelectorAll("pre.mermaid")];
              return pres.length > 0 && pres.every((p) => p.querySelector("svg"));
            }, null, { timeout: 30000 });
            const r = await page.evaluate(() => ({
              overflow: document.documentElement.scrollWidth > innerWidth,
              wide: [...document.querySelectorAll("pre.mermaid")].filter((p) => p.querySelector("svg").getBoundingClientRect().width > p.clientWidth + 1).length,
              bg: getComputedStyle(document.body).backgroundColor,
            }));
            assert.equal(r.overflow, false, `${theme}/${scheme}/${width}: page scrolls sideways`);
            assert.equal(r.wide, 0, `${theme}/${scheme}/${width}: a diagram is wider than its box`);
            assert.deepEqual(errors, [], `${theme}/${scheme}/${width}: page errors`);
            if (scheme === "dark") {
              const [rr, gg, bb] = r.bg.match(/\d+/g).map(Number);
              assert.ok(rr + gg + bb < 150, `${theme}: dark background expected, got ${r.bg}`);
            }
            await page.close();
          }
        }
      }
    } finally {
      await browser.close();
      srv.close();
    }
  });

  // styleChecks runs in the page and returns a list of failures (empty is a pass).
  // It adds probe elements for every concern class, so the checks do not depend
  // on which classes the page happens to use.
  function styleChecks(width) {
    const t = window.__t;
    const fails = [];
    const css = (el, p, pseudo) => getComputedStyle(el, pseudo || null).getPropertyValue(p);
    const C = ["c1", "c2", "c3", "c4", "c5"];
    const tok = {};
    for (const n of [...C, ...C.map((c) => c + "-soft"), "new", "chg", "del", "accent", "fg", "surface", "del-soft", "muted"]) tok[n] = t.token(n);
    for (const n of [...C, ...C.map((c) => c + "-soft")]) if (!tok[n]) fails.push(`token --${n} is not defined`);

    // 1. The page never scrolls sideways (R11).
    if (document.documentElement.scrollWidth > innerWidth) fails.push(`page scrolls sideways: ${document.documentElement.scrollWidth} > ${innerWidth}`);

    // 2. R11: a figure's svg keeps 720 px and scrolls inside its panel; at full width it fits.
    for (const svg of document.querySelectorAll("figure svg.d")) {
      const fig = svg.closest("figure");
      const w = svg.getBoundingClientRect().width;
      if (width < 720 && w < 719) fails.push(`#${fig.id}: svg is ${w.toFixed(0)} px wide at ${width}, want at least 720 (R11)`);
      if (width >= 1000 && w > fig.clientWidth + 1) fails.push(`#${fig.id}: svg ${w.toFixed(0)} px is wider than its figure ${fig.clientWidth} at ${width}`);
      if (width < 720 && css(fig, "overflow-x") === "hidden") fails.push(`#${fig.id}: figure clips its svg at ${width} (overflow-x hidden), want it to scroll`);
    }

    // 3. Every marker in a figure's svg has a note with the same marker in that figure (R3).
    let marked = 0;
    for (const fig of document.querySelectorAll("figure")) {
      const inSvg = [...fig.querySelectorAll("svg .mk text")].map((x) => x.textContent.trim());
      if (!inSvg.length) continue;
      marked++;
      const notes = new Set([...fig.querySelectorAll("ol.notes .mk")].map((x) => x.textContent.trim()));
      for (const m of inSvg) if (!notes.has(m)) fails.push(`#${fig.id}: marker ${m} has no note in ol.notes`);
    }
    if (marked < 4) fails.push(`want markers in at least 4 figures (3 hand SVG and the kit chart), got ${marked}`);

    // 4. Marker circles are --fg with --surface text, in svg and in notes (R3, Decision 8).
    for (const c of document.querySelectorAll("svg.d .mk circle")) {
      if (!t.same(t.parse(css(c, "fill")), tok.fg)) { fails.push(`svg .mk circle fill ${css(c, "fill")}, want --fg ${t.str(tok.fg)}`); break; }
    }
    for (const x of document.querySelectorAll("svg.d .mk text")) {
      if (!t.same(t.parse(css(x, "fill")), tok.surface)) { fails.push(`svg .mk text fill ${css(x, "fill")}, want --surface ${t.str(tok.surface)}`); break; }
      if (css(x, "text-anchor") !== "middle") { fails.push(`svg .mk text is not centred (text-anchor ${css(x, "text-anchor")})`); break; }
    }
    for (const b of document.querySelectorAll("ol.notes .mk:not(.c1):not(.c2):not(.c3):not(.c4):not(.c5)")) {
      if (!t.same(t.effectiveBg(b), tok.fg)) { fails.push(`ol.notes .mk background ${t.str(t.effectiveBg(b))}, want --fg`); break; }
    }
    const nl = document.querySelector("ol.notes");
    if (nl && css(nl, "list-style-type") !== "none") fails.push(`ol.notes shows list numbers (list-style ${css(nl, "list-style-type")})`);

    const pageChips = document.querySelectorAll(".kit-page .chip").length;

    // Probes: one box, line, chip and legend entry per concern and delta class.
    const NS = "http://www.w3.org/2000/svg";
    const fig = document.createElement("figure");
    fig.id = "probe";
    const svg = document.createElementNS(NS, "svg");
    svg.setAttribute("class", "d");
    svg.setAttribute("viewBox", "0 0 900 60");
    const roles = [...C, "new", "chg", "del", "acc"];
    const box = {}, ln = {};
    roles.forEach((r, i) => {
      const rect = document.createElementNS(NS, "rect");
      rect.setAttribute("class", "box " + r);
      Object.entries({ x: i * 80, y: 0, width: 70, height: 30 }).forEach(([k, v]) => rect.setAttribute(k, v));
      const line = document.createElementNS(NS, "line");
      line.setAttribute("class", "ln " + r);
      Object.entries({ x1: i * 80, y1: 50, x2: i * 80 + 70, y2: 50 }).forEach(([k, v]) => line.setAttribute(k, v));
      svg.append(rect, line);
      box[r] = rect; ln[r] = line;
    });
    const legend = document.createElement("div");
    legend.className = "legend";
    legend.innerHTML = C.map((c) => `<span class="${c}">${c}</span>`).join("");
    const tbl = document.createElement("div");
    tbl.className = "scroll";
    tbl.innerHTML = `<table><tbody><tr>${[...C, "n"].map((c) => `<td><span class="chip ${c}">${c}</span></td>`).join("")}</tr></tbody></table>`;
    fig.append(svg, legend);
    document.querySelector(".kit-page").append(fig, tbl);

    // 5. Concern colours: on box strokes and lines, each equal to its token, apart
    // from each other and from the delta and accent colours (R4, Decision 7).
    const stroke = {}, fill = {};
    for (const r of roles) { stroke[r] = t.parse(css(box[r], "stroke")); fill[r] = t.parse(css(box[r], "fill")); }
    for (const c of C) {
      if (tok[c] && !t.same(stroke[c], tok[c])) fails.push(`.box.${c} stroke ${t.str(stroke[c])}, want --${c} ${t.str(tok[c])}`);
      if (tok[c + "-soft"] && !t.same(fill[c], tok[c + "-soft"])) fails.push(`.box.${c} fill ${t.str(fill[c])}, want --${c}-soft ${t.str(tok[c + "-soft"])}`);
      if (tok[c] && !t.same(t.parse(css(ln[c], "stroke")), tok[c])) fails.push(`.ln.${c} stroke ${css(ln[c], "stroke")}, want --${c}`);
    }
    for (let i = 0; i < C.length; i++) {
      for (let j = i + 1; j < C.length; j++) {
        const d = t.dist(stroke[C[i]], stroke[C[j]]);
        if (!(d > 40)) fails.push(`.box.${C[i]} and .box.${C[j]} colours too close (distance ${d.toFixed(0)}, want > 40)`);
        const f = t.dist(fill[C[i]], fill[C[j]]);
        if (!(f > 6)) fails.push(`.box.${C[i]} and .box.${C[j]} fills look the same (distance ${f.toFixed(0)}, want > 6)`);
      }
      for (const [r, name] of [["new", "--new"], ["chg", "--chg"], ["del", "--del"], ["acc", "--accent"]]) {
        const d = t.dist(stroke[C[i]], stroke[r]);
        if (!(d > 40)) fails.push(`.box.${C[i]} colour too close to ${name} (distance ${d.toFixed(0)}, want > 40)`);
        const f = t.dist(fill[C[i]], fill[r]);
        if (!(f > 6)) fails.push(`.box.${C[i]} fill looks like the ${name} fill (distance ${f.toFixed(0)}, want > 6)`);
      }
      if (!(t.dist(fill[C[i]], tok.surface) > 4)) fails.push(`.box.${C[i]} fill is the plain --surface`);
    }

    // 6. Chips: readable text on their own background, uppercase (R5).
    const chips = [...document.querySelectorAll(".chip")];
    if (pageChips < 5) fails.push(`want chips in the page tables, got ${pageChips}`);
    for (const ch of chips) {
      const fg = t.parse(css(ch, "color"));
      const bg = t.effectiveBg(ch);
      const k = t.contrast(fg, bg);
      if (!(k >= 4.5)) fails.push(`.chip.${ch.classList[1] || ""} "${ch.textContent}" contrast ${k.toFixed(2)}, want >= 4.5`);
      if (css(ch, "text-transform") !== "uppercase") { fails.push(`.chip is not uppercase`); }
    }
    for (const c of C) {
      const ch = tbl.querySelector(".chip." + c);
      if (tok[c] && !t.same(t.parse(css(ch, "color")), tok[c])) fails.push(`.chip.${c} text ${css(ch, "color")}, want --${c}`);
      if (t.same(t.effectiveBg(ch), tok.surface)) fails.push(`.chip.${c} has no background of its own`);
    }

    // 7. Legend: a line swatch (about 22 x 3 px) in the concern colour, >= 3:1 on --surface.
    const swatch = (span) => {
      const b = getComputedStyle(span, "::before");
      if (b.content && b.content !== "none" && b.content !== "normal") {
        return { c: t.parse(b.backgroundColor).a ? t.parse(b.backgroundColor) : t.parse(b.borderTopColor), w: parseFloat(b.width), h: parseFloat(b.height) };
      }
      const i = span.querySelector("i");
      if (i) {
        const r = i.getBoundingClientRect();
        const bg = t.parse(getComputedStyle(i).backgroundColor);
        return { c: bg && bg.a ? bg : t.parse(getComputedStyle(i).borderTopColor), w: r.width, h: r.height };
      }
      return null;
    };
    for (const span of document.querySelectorAll(".legend span[class]")) {
      const c = C.find((x) => span.classList.contains(x));
      if (!c) continue;
      const s = swatch(span);
      if (!s) { fails.push(`.legend .${c} "${span.textContent}" has no swatch`); continue; }
      if (!(s.h <= 4 && s.w >= 14)) fails.push(`.legend .${c} swatch is ${s.w}x${s.h} px, want a line (about 22x3)`);
      if (tok[c] && !t.same(s.c, tok[c])) fails.push(`.legend .${c} swatch ${t.str(s.c)}, want --${c} ${t.str(tok[c])}`);
      const k = t.contrast(s.c, tok.surface);
      if (!(k >= 3)) fails.push(`.legend .${c} swatch contrast ${k.toFixed(2)} on --surface, want >= 3`);
    }

    // 8. No colour literals in the page itself (R9, Decision 18): no style attribute,
    // presentation attribute or page <style> holds #hex, rgb(), hsl().
    const lit = /#[0-9a-f]{3,8}\b|\b(rgba?|hsla?)\s*\(/i;
    for (const el of document.querySelectorAll("*")) {
      if (el.closest("#probe")) continue;
      const st = el.getAttribute("style");
      if (st && lit.test(st)) fails.push(`<${el.tagName.toLowerCase()}${el.id ? "#" + el.id : ""}> style="${st}" holds a colour literal`);
      for (const a of ["fill", "stroke", "color", "bgcolor", "stop-color"]) {
        const v = el.getAttribute(a);
        if (v && lit.test(v)) fails.push(`<${el.tagName.toLowerCase()}> ${a}="${v}" holds a colour literal`);
      }
    }
    for (const s of document.querySelectorAll("style")) {
      if (!s.closest("svg") && lit.test(s.textContent)) fails.push(`a page <style> holds a colour literal`);
    }

    // 9. Pills and the callout (contract: .pill, .pill.off, .callout in --del-soft / --del).
    const pills = [...document.querySelectorAll(".pill")];
    if (pills.length < 5) fails.push(`want 5 status pills, got ${pills.length}`);
    const on = document.querySelector(".pill:not(.off)"), off = document.querySelector(".pill.off");
    if (on && off) {
      if (t.same(t.parse(css(on, "color")), t.parse(css(off, "color")), 0)) fails.push(`.pill.off looks like .pill`);
      if (!(parseFloat(css(on, "border-top-left-radius")) >= 8)) fails.push(`.pill is not rounded`);
    }
    const co = document.querySelector(".callout");
    if (co) {
      if (!t.same(t.parse(css(co, "background-color")), tok["del-soft"])) fails.push(`.callout background ${css(co, "background-color")}, want --del-soft`);
      if (!t.same(t.parse(css(co, "border-left-color")), tok.del) || !(parseFloat(css(co, "border-left-width")) >= 2)) fails.push(`.callout left border is not --del`);
    } else fails.push(`no .callout`);

    // 10. One reading column of at most 920 px (R1).
    const col = document.querySelector(".kit-page").getBoundingClientRect().width;
    if (width >= 1000 && Math.abs(col - 920) > 1) fails.push(`.kit-page is ${col.toFixed(0)} px wide at ${width}, want 920 (R1)`);

    fig.remove(); tbl.remove();
    return fails;
  }

  test("style page: markers, concern colours, chips, legends, no colour literals, fit", { timeout: 300000 }, async () => {
    const srv = await serve();
    const base = `http://127.0.0.1:${srv.address().port}/`;
    const browser = await chromium.launch();
    const all = [];
    try {
      for (const theme of THEMES) {
        for (const scheme of SCHEMES) {
          for (const width of [1100, 390]) {
            const at = `${theme}/${scheme}/${width}`;
            const page = await browser.newPage({ viewport: { width, height: 1200 }, colorScheme: scheme });
            const errors = [];
            page.on("pageerror", (e) => errors.push(String(e.message || e)));
            await page.goto(themeURL(base, "style.html", theme));
            const drawn = await page.waitForFunction(() => {
              const charts = [...document.querySelectorAll("figure.kit-chart")];
              return charts.length > 0 && charts.every((f) => f.querySelector("svg.d") || f.querySelector(".kit-chart-error"));
            }, null, { timeout: 10000 }).then(() => true, () => false);
            if (!drawn) all.push(`${at}: figure.kit-chart was not drawn`);
            await page.evaluate(BROWSER_HELPERS);
            const fails = await page.evaluate(styleChecks, width);
            for (const f of fails) all.push(`${at}: ${f}`);
            for (const e of errors) all.push(`${at}: page error: ${e}`);
            if (scheme === "dark") {
              const bg = await page.evaluate(() => getComputedStyle(document.body).backgroundColor);
              const [rr, gg, bb] = bg.match(/\d+/g).map(Number);
              if (!(rr + gg + bb < 150)) all.push(`${at}: dark background expected, got ${bg}`);
            }
            await page.close();
          }
        }
      }
    } finally {
      await browser.close();
      srv.close();
    }
    assert.deepEqual(all, [], `style page failures:\n${all.slice(0, 80).join("\n")}${all.length > 80 ? `\n… ${all.length - 80} more` : ""}`);
  });

  test("xychart: %% series colours the bars and adds a legend", { timeout: 240000 }, async () => {
    const srv = await serve();
    const base = `http://127.0.0.1:${srv.address().port}/`;
    const browser = await chromium.launch();
    const all = [];
    try {
      for (const theme of THEMES) {
        for (const scheme of SCHEMES) {
          const at = `${theme}/${scheme}`;
          const page = await browser.newPage({ viewport: { width: 1100, height: 1000 }, colorScheme: scheme });
          const errors = [];
          page.on("pageerror", (e) => errors.push(String(e.message || e)));
          await page.goto(themeURL(base, "xychart.html", theme));
          await page.waitForFunction(() => document.querySelector("pre.mermaid svg"), null, { timeout: 30000 });
          await page.evaluate(BROWSER_HELPERS);
          const fails = await page.evaluate(() => {
            const t = window.__t;
            const fails = [];
            const want = [["today", "del"], ["proposed", "new"]];
            const pre = document.querySelector("pre.mermaid");
            want.forEach(([name, tk], i) => {
              const rects = [...pre.querySelectorAll(`svg g.bar-plot-${i} rect`)];
              if (rects.length !== 3) { fails.push(`bar series ${i} (${name}): want 3 bars, got ${rects.length}`); return; }
              const col = t.token(tk);
              for (const r of rects) {
                const f = t.parse(getComputedStyle(r).fill);
                if (!t.same(f, col)) { fails.push(`bar series ${i} (${name}) fill ${t.str(f)}, want --${tk} ${t.str(col)}`); break; }
              }
            });
            let lg = pre.nextElementSibling;
            if (!lg || !lg.matches(".legend")) lg = pre.parentElement.querySelector(":scope > .legend");
            if (!lg || !(pre.compareDocumentPosition(lg) & Node.DOCUMENT_POSITION_FOLLOWING)) {
              fails.push("no .legend after the chart");
              return fails;
            }
            const spans = [...lg.querySelectorAll(":scope > span")];
            if (spans.length !== 2) fails.push(`legend has ${spans.length} entries, want 2`);
            want.forEach(([name, tk], i) => {
              const s = spans[i];
              if (!s) return;
              if (!s.textContent.includes(name)) fails.push(`legend entry ${i} is "${s.textContent}", want "${name}"`);
              const b = getComputedStyle(s, "::before");
              const ic = s.querySelector("i");
              const c = b.content && b.content !== "none" && b.content !== "normal"
                ? t.parse(b.backgroundColor)
                : ic ? t.parse(getComputedStyle(ic).backgroundColor) : t.parse(getComputedStyle(s).color);
              if (!t.same(c, t.token(tk))) fails.push(`legend entry ${name} swatch ${t.str(c)}, want --${tk}`);
            });
            return fails;
          });
          for (const f of fails) all.push(`${at}: ${f}`);
          for (const e of errors) all.push(`${at}: page error: ${e}`);
          await page.close();
        }
      }
    } finally {
      await browser.close();
      srv.close();
    }
    assert.deepEqual(all, [], `xychart failures:\n${all.join("\n")}`);
  });
}
