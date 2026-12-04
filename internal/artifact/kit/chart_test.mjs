// Acceptance tests for docs/specs/ART-STYLE.md piece G. Do not edit.
// Renders testdata/charts.html with the kit under the Worker's CSP in Chromium,
// 3 themes x 2 modes at 1100 and 390 px, and checks the kit chart renderer.
//
// Markup the renderer must output (the tests select on these names):
//   figure.kit-chart       the figure holding <script type="application/json">{spec}</script>.
//                          The renderer adds its output inside the figure and keeps the
//                          figure's other children (figcaption, ol.notes) after the chart.
//   svg.d                  one chart per figure, inside the figure; same role classes as hand SVG.
//   .ax                    axis lines and their tick and category labels (at least one element).
//   .grid                  grid lines (optional).
//   .bar.<token>           one element (rect or path) per bar; <token> is the series colour
//                          (c1..c5, new, chg, del). Bar fill or stroke is that token's colour.
//   .pt.<token>            one element per point of a dot chart (a line chart may draw them too).
//   .ln.<token>            one path per series of a line chart.
//   .val                   value labels on bars (text, the value as written in the spec).
//   .tgt                   one element per spec "lines" entry, a horizontal line at its y;
//                          its label text is drawn in the svg.
//   .band                  one element per spec "bands" entry {from, to, label?}: a rect over
//                          the y range from..to; its label text is drawn in the svg.
//   .mk                    one <g class="mk"><circle r="11"/><text>1</text></g> per spec "marks"
//                          entry {series, at, mark}, on that series' bar or point at x index "at".
//   .legend                inside the figure, one <span class="<token>"> per series, in spec order,
//                          holding the series name.
//   .kit-chart-error       for a spec that is not valid JSON or has an unknown type: an element
//                          in the figure with a message (naming the unknown type), and no svg.
// Spec (docs/specs/ART-STYLE.md "Graphs"): {type: bar|line|dot, stack, title, x: [labels],
// y: {label, min, max}, series: [{name, color, values}], lines: [{y, label}],
// bands: [{from, to, label}], marks: [{series, at, mark}]}. Bars start at y.min (0 here).
//
// Needs Playwright with Chromium. Run from e2e/console after npm ci:
//   cd e2e/console && npm ci && node --test ../../internal/artifact/kit/chart_test.mjs
// or set NODE_PATH to a node_modules that holds playwright.
import test from "node:test";
import assert from "node:assert/strict";
import { loadChromium, serve, THEMES, SCHEMES, BROWSER_HELPERS, themeURL } from "./testlib.mjs";

const chromium = await loadChromium();
if (!chromium) {
  test("charts (skipped: playwright not installed)", { skip: true }, () => {});
}

// chartChecks runs in the page and returns a list of failures (empty is a pass).
function chartChecks(width) {
  const t = window.__t;
  const fails = [];
  const spec = (fig) => { try { return JSON.parse(fig.querySelector('script[type="application/json"]').textContent); } catch { return null; } };
  const box = (el) => el.getBoundingClientRect();
  const cx = (r) => r.left + r.width / 2;
  const cy = (r) => r.top + r.height / 2;
  const svgText = (svg) => [...svg.querySelectorAll("text")].map((x) => x.textContent).join(" ");
  const colourOK = (el, tk) => {
    const want = t.token(tk);
    const cs = getComputedStyle(el);
    return t.same(t.parse(cs.fill), want) || t.same(t.parse(cs.stroke), want);
  };
  // bars of one series, left to right
  const bars = (svg, tk) => [...svg.querySelectorAll(".bar." + tk)].map(box).sort((a, b) => cx(a) - cx(b));

  if (document.documentElement.scrollWidth > innerWidth) fails.push(`page scrolls sideways: ${document.documentElement.scrollWidth} > ${innerWidth}`);

  const good = ["grouped", "stacked", "line", "dot", "annot"];
  for (const id of good) {
    const fig = document.getElementById(id);
    const s = spec(fig);
    const svg = fig.querySelector("svg.d");
    if (!svg) { fails.push(`#${id}: no svg.d in the figure`); continue; }
    if (fig.querySelector(".kit-chart-error")) fails.push(`#${id}: shows .kit-chart-error for a good spec`);
    // R11: keeps 720 px at a narrow width and scrolls in its panel; fits at full width.
    const w = box(svg).width;
    if (width < 720 && w < 719) fails.push(`#${id}: svg is ${w.toFixed(0)} px wide at ${width}, want at least 720 (R11)`);
    if (width >= 1000 && w > fig.clientWidth + 1) fails.push(`#${id}: svg is wider than its figure at ${width}`);
    if (!svg.querySelector(".ax")) fails.push(`#${id}: no .ax`);
    const txt = svgText(svg);
    if (!txt.includes(s.x[0])) fails.push(`#${id}: x label "${s.x[0]}" not drawn`);
    if (!fig.textContent.includes(s.title)) fails.push(`#${id}: title "${s.title}" not shown`);
    // Legend: one entry per series, in order, with the series name and token.
    const lg = fig.querySelector(".legend");
    if (!lg) fails.push(`#${id}: no .legend`);
    else {
      const spans = [...lg.querySelectorAll("span")].filter((x) => x.parentElement === lg);
      if (spans.length !== s.series.length) fails.push(`#${id}: legend has ${spans.length} entries, want ${s.series.length}`);
      s.series.forEach((se, i) => {
        const sp = spans[i];
        if (!sp) return;
        if (!sp.textContent.includes(se.name)) fails.push(`#${id}: legend entry ${i} is "${sp.textContent}", want "${se.name}"`);
        if (!sp.classList.contains(se.color)) fails.push(`#${id}: legend entry ${se.name} lacks class ${se.color}`);
      });
    }
    // The figure keeps its own caption and notes after the chart.
    for (const keep of fig.querySelectorAll("figcaption, ol.notes")) {
      if (!(svg.compareDocumentPosition(keep) & Node.DOCUMENT_POSITION_FOLLOWING)) fails.push(`#${id}: ${keep.tagName.toLowerCase()} is not after the chart`);
    }
  }

  // Grouped bars: one bar per value, side by side, heights proportional to the values.
  {
    const fig = document.getElementById("grouped"), s = spec(fig), svg = fig.querySelector("svg.d");
    if (svg) {
      const per = s.series.map((se) => bars(svg, se.color));
      const all = [];
      s.series.forEach((se, k) => {
        if (per[k].length !== se.values.length) fails.push(`#grouped: series ${se.name} (.bar.${se.color}) has ${per[k].length} bars, want ${se.values.length}`);
        per[k].forEach((r, i) => all.push({ r, v: se.values[i] }));
        if (per[k][0] && !colourOK(svg.querySelector(".bar." + se.color), se.color)) fails.push(`#grouped: .bar.${se.color} is not --${se.color}`);
      });
      if (all.length && per.every((p, k) => p.length === s.series[k].values.length)) {
        const top = all.reduce((a, b) => (b.v > a.v ? b : a));
        const k = top.r.height / top.v;
        for (const { r, v } of all) {
          if (Math.abs(r.height - k * v) > 1) fails.push(`#grouped: bar for ${v} is ${r.height.toFixed(1)} px, want ${(k * v).toFixed(1)} (±1)`);
        }
        const base = top.r.bottom;
        for (const { r, v } of all) if (Math.abs(r.bottom - base) > 1) fails.push(`#grouped: bar for ${v} does not start at the axis`);
        for (let i = 0; i < s.x.length; i++) {
          for (let j = 0; j + 1 < per.length; j++) {
            const a = per[j][i], b = per[j + 1][i];
            if (a.right > b.left + 0.5) fails.push(`#grouped: ${s.x[i]}: ${s.series[j].name} and ${s.series[j + 1].name} bars overlap or are out of order`);
          }
        }
      }
      const vals = [...svg.querySelectorAll(".val")].map((x) => x.textContent.trim());
      for (const want of ["20.4", "2.8", "10"]) if (!vals.includes(want)) fails.push(`#grouped: no .val label "${want}" (got ${vals.slice(0, 9).join(",")})`);
    }
  }

  // Stacked bars: the bars of one category share x and sum to the total height.
  {
    const fig = document.getElementById("stacked"), s = spec(fig), svg = fig.querySelector("svg.d");
    if (svg) {
      const per = s.series.map((se) => bars(svg, se.color));
      if (per.some((p, k) => p.length !== s.series[k].values.length)) fails.push(`#stacked: want ${s.x.length} bars per series, got ${per.map((p) => p.length).join(",")}`);
      else {
        const totals = s.x.map((_, i) => s.series.reduce((a, se) => a + se.values[i], 0));
        const heights = s.x.map((_, i) => per.reduce((a, p) => a + p[i].height, 0));
        const im = totals.indexOf(Math.max(...totals));
        const k = heights[im] / totals[im];
        s.x.forEach((label, i) => {
          if (Math.abs(heights[i] - k * totals[i]) > 1.5) fails.push(`#stacked: ${label} stack is ${heights[i].toFixed(1)} px, want ${(k * totals[i]).toFixed(1)}`);
          const xs = per.map((p) => cx(p[i]));
          if (Math.max(...xs) - Math.min(...xs) > 1) fails.push(`#stacked: ${label} bars are not in one column`);
          const seg = per.map((p) => p[i]).sort((a, b) => a.top - b.top);
          for (let j = 0; j + 1 < seg.length; j++) if (Math.abs(seg[j].bottom - seg[j + 1].top) > 1) fails.push(`#stacked: ${label} segments do not touch`);
          per.forEach((p, j) => {
            if (Math.abs(p[i].height - k * s.series[j].values[i]) > 1) fails.push(`#stacked: ${label} ${s.series[j].name} is ${p[i].height.toFixed(1)} px, want ${(k * s.series[j].values[i]).toFixed(1)}`);
          });
        });
      }
    }
  }

  // Line: one .ln.<token> path per series, through every point.
  {
    const fig = document.getElementById("line"), s = spec(fig), svg = fig.querySelector("svg.d");
    if (svg) {
      for (const se of s.series) {
        const paths = svg.querySelectorAll(".ln." + se.color);
        if (paths.length !== 1) { fails.push(`#line: want one .ln.${se.color} for ${se.name}, got ${paths.length}`); continue; }
        const p = paths[0];
        if (!colourOK(p, se.color)) fails.push(`#line: .ln.${se.color} stroke is not --${se.color}`);
        const nums = ((p.getAttribute("d") || p.getAttribute("points") || "").match(/-?\d*\.?\d+(e-?\d+)?/gi) || []).length;
        if (nums < 2 * se.values.length) fails.push(`#line: .ln.${se.color} has ${nums / 2} points, want ${se.values.length}`);
        if (box(p).width < box(svg).width * 0.5) fails.push(`#line: .ln.${se.color} does not span the plot`);
      }
      if (svg.querySelector(".bar")) fails.push("#line: a line chart draws .bar");
    }
  }

  // Dot: one .pt.<token> per value, heights on one linear scale.
  {
    const fig = document.getElementById("dot"), s = spec(fig), svg = fig.querySelector("svg.d");
    if (svg) {
      const pts = [];
      for (const se of s.series) {
        const el = [...svg.querySelectorAll(".pt." + se.color)].map(box).sort((a, b) => cx(a) - cx(b));
        if (el.length !== se.values.length) { fails.push(`#dot: series ${se.name} has ${el.length} .pt.${se.color}, want ${se.values.length}`); continue; }
        if (!colourOK(svg.querySelector(".pt." + se.color), se.color)) fails.push(`#dot: .pt.${se.color} is not --${se.color}`);
        el.forEach((r, i) => pts.push({ y: cy(r), v: se.values[i] }));
      }
      if (pts.length) {
        const lo = pts.reduce((a, b) => (b.v < a.v ? b : a)), hi = pts.reduce((a, b) => (b.v > a.v ? b : a));
        const k = (lo.y - hi.y) / (hi.v - lo.v);
        if (!(k > 0)) fails.push("#dot: larger values are not higher");
        for (const p of pts) if (Math.abs(p.y - (lo.y - k * (p.v - lo.v))) > 1) fails.push(`#dot: point ${p.v} is off the scale`);
      }
      if (svg.querySelector(".bar")) fails.push("#dot: a dot chart draws .bar");
    }
  }

  // Target line, band and mark on a bar chart.
  {
    const fig = document.getElementById("annot"), s = spec(fig), svg = fig.querySelector("svg.d");
    if (svg) {
      const per = s.series.map((se) => bars(svg, se.color));
      const all = [];
      s.series.forEach((se, k) => per[k].forEach((r, i) => all.push({ r, v: se.values[i] })));
      const txt = svgText(svg);
      const tgt = svg.querySelectorAll(".tgt");
      if (tgt.length !== 1) fails.push(`#annot: want one .tgt, got ${tgt.length}`);
      if (!txt.includes("target")) fails.push("#annot: target label not drawn");
      const band = svg.querySelectorAll(".band");
      if (band.length !== 1) fails.push(`#annot: want one .band, got ${band.length}`);
      if (!txt.includes("noisy")) fails.push("#annot: band label not drawn");
      const mk = [...svg.querySelectorAll(".mk")];
      if (mk.length !== 1) fails.push(`#annot: want one .mk, got ${mk.length}`);
      if (mk[0] && mk[0].textContent.trim() !== "1") fails.push(`#annot: .mk text is "${mk[0].textContent.trim()}", want "1"`);
      if (all.length === 6) {
        const top = all.reduce((a, b) => (b.v > a.v ? b : a));
        const k = top.r.height / top.v, base = top.r.bottom;
        const y = (v) => base - k * v;
        if (tgt[0]) {
          const r = box(tgt[0]);
          if (Math.abs(cy(r) - y(6)) > 1.5) fails.push(`#annot: .tgt at ${cy(r).toFixed(1)}, want ${y(6).toFixed(1)} (y = 6)`);
          if (r.width < box(svg).width * 0.5) fails.push("#annot: .tgt does not span the plot");
        }
        if (band[0]) {
          const r = box(band[0]);
          if (Math.abs(r.top - y(16)) > 1.5 || Math.abs(r.bottom - y(12)) > 1.5) fails.push(`#annot: .band spans ${r.top.toFixed(1)}..${r.bottom.toFixed(1)}, want ${y(16).toFixed(1)}..${y(12).toFixed(1)} (12 to 16)`);
        }
        const c = mk[0] && mk[0].querySelector("circle");
        if (!c) { if (mk[0]) fails.push("#annot: .mk has no circle"); }
        else {
          const m = box(c), b = per[1][2];
          if (cx(m) < b.left - 12 || cx(m) > b.right + 12) fails.push("#annot: .mk is not on series 1 at x index 2");
          if (Math.abs(cy(m) - b.top) > 30) fails.push("#annot: .mk is not at the top of its bar");
          if (!t.same(t.parse(getComputedStyle(c).fill), t.token("fg"))) fails.push("#annot: .mk circle is not --fg");
        }
      } else fails.push(`#annot: want 6 bars, got ${all.length}`);
      const notes = new Set([...fig.querySelectorAll("ol.notes .mk")].map((x) => x.textContent.trim()));
      for (const m of mk) if (!notes.has(m.textContent.trim())) fails.push(`#annot: marker ${m.textContent.trim()} lost its note`);
    }
  }

  // Bad specs: an error line in the figure, never a blank and never a chart.
  for (const [id, must] of [["bad", ""], ["unknown", "pie"]]) {
    const fig = document.getElementById(id);
    const err = fig.querySelector(".kit-chart-error");
    if (!err) { fails.push(`#${id}: no .kit-chart-error`); continue; }
    if (!err.textContent.trim()) fails.push(`#${id}: .kit-chart-error is empty`);
    if (must && !err.textContent.includes(must)) fails.push(`#${id}: error "${err.textContent.trim()}" does not name "${must}"`);
    if (!(box(err).height > 0)) fails.push(`#${id}: .kit-chart-error is not visible`);
    if (fig.querySelector("svg")) fails.push(`#${id}: draws an svg for a bad spec`);
  }
  return fails;
}

if (chromium) {
  test("chart renderer: types, geometry, legends, marks, errors, fit", { timeout: 300000 }, async () => {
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
            await page.goto(themeURL(base, "charts.html", theme));
            const drawn = await page.waitForFunction(() => {
              const figs = [...document.querySelectorAll("figure.kit-chart")];
              return figs.length === 7 && figs.every((f) => f.querySelector("svg.d") || f.querySelector(".kit-chart-error"));
            }, null, { timeout: 10000 }).then(() => true, () => false);
            if (!drawn) all.push(`${at}: not every figure.kit-chart was drawn or marked as an error`);
            await page.evaluate(BROWSER_HELPERS);
            for (const f of await page.evaluate(chartChecks, width)) all.push(`${at}: ${f}`);
            for (const e of errors) all.push(`${at}: page error: ${e}`);
            await page.close();
          }
        }
      }
    } finally {
      await browser.close();
      srv.close();
    }
    assert.deepEqual(all, [], `chart failures:\n${all.slice(0, 80).join("\n")}${all.length > 80 ? `\n… ${all.length - 80} more` : ""}`);
  });
}
