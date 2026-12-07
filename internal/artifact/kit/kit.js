// aiman artifact kit: themes mermaid from the page's CSS tokens, draws data charts and legends,
// wraps tables, and adds a theme switcher. Load after the content.
// A sandboxed artifact has no storage, so the switcher does not persist.
// Classic script (a sandboxed page cannot load a same-host module: no CORS).
// It runs on DOMContentLoaded unless <html data-kit-auto="off">; window.aimanKit.init(scope) runs it by hand.
(() => {

const MERMAID = "https://cdn.jsdelivr.net/npm/mermaid@11.4.1/dist/mermaid.esm.min.mjs";
const root = document.documentElement;

function token(name) {
  return getComputedStyle(root).getPropertyValue("--" + name).trim();
}

function hexToRgb(hex) {
  const m = hex.replace("#", "").match(/^([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})$/i);
  return m ? `rgb(${parseInt(m[1], 16)},${parseInt(m[2], 16)},${parseInt(m[3], 16)})` : hex;
}

function isDark() {
  const mode = root.dataset.kitMode;
  if (mode === "dark") return true;
  if (mode === "light") return false;
  return matchMedia("(prefers-color-scheme: dark)").matches;
}

// themeVariables for mermaid's "base" theme, from the active tokens.
function mermaidTheme() {
  const t = (n) => token(n);
  return {
    darkMode: isDark(),
    background: t("surface"),
    fontFamily: t("sans"),
    fontSize: "14px",
    primaryColor: t("surface"),
    primaryTextColor: t("fg"),
    primaryBorderColor: t("muted"),
    secondaryColor: t("accent-soft"),
    secondaryTextColor: t("fg"),
    secondaryBorderColor: t("accent"),
    tertiaryColor: t("sunk"),
    tertiaryTextColor: t("fg"),
    tertiaryBorderColor: t("line"),
    mainBkg: t("surface"),
    nodeBorder: t("muted"),
    nodeTextColor: t("fg"),
    lineColor: t("muted"),
    textColor: t("fg"),
    titleColor: t("fg"),
    clusterBkg: t("sunk"),
    clusterBorder: t("line"),
    edgeLabelBackground: t("surface"),
    actorBkg: t("surface"),
    actorBorder: t("muted"),
    actorTextColor: t("fg"),
    actorLineColor: t("line"),
    signalColor: t("fg"),
    signalTextColor: t("fg"),
    labelBoxBkgColor: t("sunk"),
    labelBoxBorderColor: t("line"),
    labelTextColor: t("fg"),
    loopTextColor: t("fg"),
    noteBkgColor: t("chg-soft"),
    noteBorderColor: t("chg"),
    noteTextColor: t("fg"),
    activationBkgColor: t("accent-soft"),
    activationBorderColor: t("accent"),
    sequenceNumberColor: t("surface"),
    classText: t("fg"),
    xyChart: xyTheme(TOKENS.slice(0, 5)),
  };
}

// Series tokens a chart may name, and the xychart colours for a list of them.
const TOKENS = ["c1", "c2", "c3", "c4", "c5", "new", "chg", "del"];
function xyTheme(series) {
  const m = token("muted");
  return {
    backgroundColor: token("surface"), titleColor: token("fg"),
    xAxisLabelColor: m, xAxisTitleColor: m, xAxisTickColor: m, xAxisLineColor: m,
    yAxisLabelColor: m, yAxisTitleColor: m, yAxisTickColor: m, yAxisLineColor: m,
    plotColorPalette: series.map((s) => token(s)).join(","),
  };
}

// "%% series: today:del | proposed:new" in an xychart names each series and its token.
function xySeries(src) {
  if (!/^\s*xychart/m.test(src)) return null;
  const m = src.match(/^\s*%%\s*series:(.*)$/m);
  if (!m) return null;
  return m[1].split("|").map((p) => {
    const i = p.lastIndexOf(":");
    const tk = p.slice(i + 1).trim();
    return { name: (i < 0 ? p : p.slice(0, i)).trim(), token: TOKENS.includes(tk) ? tk : "" };
  }).filter((x) => x.name);
}

// An %%{init}%% plotColorPalette in the source wins over the series tokens.
function initPalette(src) {
  const m = src.match(/plotColorPalette["']?\s*:\s*["']([^"']+)["']/);
  return m ? m[1].split(",").map((x) => x.trim()) : null;
}

// Classes the kit themes from tokens: the delta classes and the concern classes c1 to c5.
function kitClasses() {
  const soft = (k) => `fill:${token(k + "-soft")},stroke:${token(k)},color:${token("fg")},stroke-width:1.6px`;
  const cls = { new: soft("new"), changed: soft("chg"), removed: soft("del") + ",stroke-dasharray:5 4" };
  for (const c of TOKENS.slice(0, 5)) cls[c] = soft(c);
  return cls;
}

// parseColor reads #rgb, #rrggbb and rgb()/rgba() as [r, g, b], else null.
function parseColor(s) {
  s = s.trim();
  let m = s.match(/^#([0-9a-f])([0-9a-f])([0-9a-f])$/i);
  if (m) return m.slice(1).map((h) => parseInt(h + h, 16));
  m = s.match(/^#([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})$/i);
  if (m) return m.slice(1).map((h) => parseInt(h, 16));
  m = s.match(/^rgba?\(\s*(\d+(?:\.\d+)?)[\s,]+(\d+(?:\.\d+)?)[\s,]+(\d+(?:\.\d+)?)/i);
  return m ? m.slice(1, 4).map(Number) : null;
}

// WCAG relative luminance of [r, g, b].
function luminance(rgb) {
  const [r, g, b] = rgb.map((v) => {
    const c = Math.min(255, v) / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

// Text for a fill the kit does not theme: whichever of the two contrasts more with it.
// The fill is a literal colour, so the text is one too, the same in light and dark mode.
const DARK_TEXT = "#111418";
const LIGHT_TEXT = "#f5f7fa";
function textOn(fill) {
  const l = luminance(fill);
  const ratio = (a, b) => (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
  const dark = ratio(l, luminance(parseColor(DARK_TEXT)));
  const light = ratio(l, luminance(parseColor(LIGHT_TEXT)));
  return dark >= light ? DARK_TEXT : LIGHT_TEXT;
}

// withTextColor adds a contrasting color to a style that sets a parseable fill and no color.
function withTextColor(style) {
  if (/(?:^|[,;])\s*color\s*:/i.test(style)) return style;
  const m = style.match(/(?:^|[,;])\s*fill\s*:\s*(#[0-9a-f]+|rgba?\([^)]*\))/i);
  const rgb = m && parseColor(m[1]);
  return rgb ? `${style.replace(/[\s;]+$/, "")},color:${textOn(rgb)}` : style;
}

// A sequence rect's background: the template's two delta colours map to their
// soft tokens and any other rgb()/rgba() to --sunk, so message text stays on a theme background.
function rectFill(value) {
  const rgb = parseColor(value);
  if (!rgb) return value;
  const key = rgb.join(",");
  if (key === "212,247,212") return hexToRgb(token("new-soft"));
  if (key === "253,233,184") return hexToRgb(token("chg-soft"));
  return hexToRgb(token("sunk"));
}

// Kit class names a flowchart or state diagram uses (class X name, X:::name)
// without a classDef of its own.
function undefinedKitClasses(src, cls) {
  if (!/^[ \t]*(flowchart|graph|stateDiagram)/m.test(src)) return [];
  const defined = new Set();
  for (const m of src.matchAll(/^[ \t]*classDef[ \t]+([\w,-]+)/gm)) m[1].split(",").forEach((n) => defined.add(n));
  const used = new Set();
  for (const m of src.matchAll(/:::([\w-]+)/g)) used.add(m[1]);
  for (const m of src.matchAll(/^[ \t]*class[ \t]+\S+[ \t]+([\w-]+)[ \t]*;?[ \t]*$/gm)) used.add(m[1]);
  return [...used].filter((n) => cls[n] && !defined.has(n));
}

// Before each render: the kit classes (defined or only used) and the template's
// sequence rects become theme tokens, and any other classDef or style with a
// literal fill gets a text colour that contrasts with that fill.
function themeSource(src) {
  const cls = kitClasses();
  const ser = xySeries(src);
  if (ser && !initPalette(src)) {
    const pal = ser.map((x, i) => x.token || TOKENS[i % 5]);
    src = `%%{init: ${JSON.stringify({ themeVariables: { xyChart: xyTheme(pal) } })}}%%\n` + src;
  }
  const add = undefinedKitClasses(src, cls);
  if (add.length) src = src.replace(/\s*$/, "\n") + add.map((n) => `    classDef ${n} ${cls[n]}`).join("\n") + "\n";
  return src
    .replace(/^([ \t]*)classDef[ \t]+([\w,-]+)(?:[ \t]+(.*))?$/gm, (line, ind, names, style = "") => {
      const list = names.split(",");
      if (list.every((n) => cls[n])) return list.map((n) => `${ind}classDef ${n} ${cls[n]}`).join("\n");
      return style ? `${ind}classDef ${names} ${withTextColor(style)}` : line;
    })
    .replace(/^([ \t]*)style[ \t]+(\S+)[ \t]+(.*)$/gm, (_, ind, id, style) => `${ind}style ${id} ${withTextColor(style)}`)
    .replace(/^([ \t]*)rect[ \t]+(rgba?\([^)]*\))/gm, (_, ind, v) => `${ind}rect ${rectFill(v)}`);
}

let mermaidMod = null;
const blocks = [];

// Renders run one at a time: an overlap makes mermaid lay out a half-built SVG.
let queue = Promise.resolve();
function renderMermaid() {
  queue = queue.then(renderOnce, renderOnce);
  return queue;
}

async function renderOnce() {
  for (const s of document.querySelectorAll(".kit-switch select")) {
    if (s.getAttribute("aria-label") === "Theme") s.value = root.dataset.kitTheme || "plex";
  }
  if (!blocks.length) return;
  mermaidMod ??= (await import(MERMAID)).default;
  mermaidMod.initialize({
    startOnLoad: false, theme: "base", themeVariables: mermaidTheme(), securityLevel: "strict",
    // Fit the page width. Tight spacing and wrapped labels keep the text readable when a wide diagram shrinks.
    flowchart: { useMaxWidth: true, curve: "basis", padding: 10, nodeSpacing: 28, rankSpacing: 36, wrappingWidth: 160 },
    class: { useMaxWidth: true }, sequence: { useMaxWidth: true, wrap: true }, state: { useMaxWidth: true },
    er: { useMaxWidth: true },
  });
  // render() builds each diagram off the page; the finished svg replaces the block in one step,
  // so the block never holds a half-built svg (run() lays out inside the block).
  for (const b of blocks) {
    try {
      const { svg, bindFunctions } = await mermaidMod.render("kit-mermaid-" + ++renders, themeSource(b.src));
      b.el.innerHTML = svg;
      bindFunctions?.(b.el);
    } catch (e) {
      console.warn("mermaid", e);
      b.el.textContent = "mermaid: " + (e && e.message || e);
    }
  }
}
let renders = 0;

// Click a diagram to see it at the window's width.
function zoom(scope) {
  scope.addEventListener("click", (e) => {
    const src = e.target.closest("pre.mermaid, figure");
    if (!src) return;
    const svg = src.querySelector("svg");
    if (!svg) return;
    const box = document.createElement("div");
    box.className = "kit-zoom";
    const inner = document.createElement("div");
    inner.append(svg.cloneNode(true));
    box.append(inner);
    const close = () => { box.remove(); removeEventListener("keydown", esc); };
    const esc = (ev) => ev.key === "Escape" && close();
    box.addEventListener("click", close);
    addEventListener("keydown", esc);
    document.body.append(box);
  });
}

function legends(scope) {
  // A ```text block holding only "classDef …" lines becomes a swatch legend.
  for (const code of scope.querySelectorAll("pre > code.language-text")) {
    const lines = code.textContent.trim().split("\n");
    if (!lines.length || !lines.every((l) => l.startsWith("classDef "))) continue;
    const box = document.createElement("div");
    box.className = "legend";
    const map = { new: "new", changed: "chg", removed: "del" };
    for (const l of lines) {
      const name = l.split(" ")[1];
      const span = document.createElement("span");
      span.className = map[name] || "";
      span.append(document.createElement("i"), document.createTextNode(name));
      box.append(span);
    }
    code.parentElement.replaceWith(box);
  }
}

// xychart has no legend: draw a line legend under a chart that names its series.
function xyLegend(b) {
  const ser = xySeries(b.src);
  if (!ser || b.legend) return;
  const pal = initPalette(b.src);
  b.legend = document.createElement("div");
  b.legend.className = "legend";
  ser.forEach((x, i) => {
    const sp = document.createElement("span");
    if (pal) { sp.className = "acc"; sp.style.color = pal[i % pal.length]; } else sp.className = x.token || TOKENS[i % 5];
    sp.textContent = x.name;
    b.legend.append(sp);
  });
  b.el.after(b.legend);
}

function tables(scope) {
  for (const t of scope.querySelectorAll("table")) {
    if (t.parentElement.classList.contains("scroll")) continue;
    const wrap = document.createElement("div");
    wrap.className = "scroll";
    t.replaceWith(wrap);
    wrap.append(t);
  }
  // Triage words in tables become tags.
  for (const td of scope.querySelectorAll("td")) {
    const w = td.textContent.trim();
    if (["accept", "reject", "defer"].includes(w)) td.innerHTML = `<span class="tag ${w}">${w}</span>`;
  }
}

function switcher() {
  const box = document.createElement("div");
  box.className = "kit-switch";
  box.innerHTML = `<select aria-label="Theme"><option value="plex">Plex</option><option value="grotesk">Grotesk</option><option value="signal">Signal</option></select>
<select aria-label="Mode"><option value="">Auto</option><option value="light">Light</option><option value="dark">Dark</option></select>`;
  const [theme, mode] = box.querySelectorAll("select");
  theme.value = root.dataset.kitTheme || "plex";
  mode.value = root.dataset.kitMode || "";
  theme.onchange = () => { root.dataset.kitTheme = theme.value; renderMermaid(); };
  mode.onchange = () => {
    if (mode.value) root.dataset.kitMode = mode.value; else delete root.dataset.kitMode;
    renderMermaid();
  };
  document.body.append(box);
}

// ---- data charts: <figure class="kit-chart"><script type="application/json">{spec}</script></figure>
// Spec (docs/specs/ART-STYLE.md "Graphs"): type bar (grouped or stack), line or dot; x labels;
// y {label, min, max}; series [{name, color, values}]; lines [{y, label}]; bands [{from, to, label}];
// marks [{series, at, mark}]. Draws an svg.d with the chart classes, then a line legend.
const SVG = "http://www.w3.org/2000/svg";
function el(tag, attrs, parent, text) {
  const e = document.createElementNS(SVG, tag);
  for (const k in attrs) e.setAttribute(k, attrs[k]);
  if (text != null) e.textContent = text;
  if (parent) parent.append(e);
  return e;
}

// Round a span to 1, 2, 2.5 or 5 times a power of ten.
function niceStep(span, n) {
  const raw = span / n, p = Math.pow(10, Math.floor(Math.log10(raw)));
  return [1, 2, 2.5, 5, 10].map((m) => m * p).find((s) => s >= raw);
}

function checkSpec(s) {
  if (!s || typeof s !== "object") throw new Error("the spec is not a JSON object");
  if (!["bar", "line", "dot"].includes(s.type)) throw new Error(`unknown type "${s.type}": use bar, line or dot`);
  if (!Array.isArray(s.x) || !s.x.length) throw new Error('"x" must be a list of labels');
  if (!Array.isArray(s.series) || !s.series.length) throw new Error('"series" must be a list');
  s.series.forEach((se, i) => {
    if (!se || !Array.isArray(se.values) || se.values.some((v) => typeof v !== "number")) throw new Error(`series ${i}: "values" must be a list of numbers`);
    if (!TOKENS.includes(se.color)) se.color = TOKENS[i % 5];
  });
}

function drawChart(fig, s) {
  const W = 860, H = 330, L = 64, R = 24, T = 52, B = 46;
  const n = s.x.length, pw = W - L - R, band = pw / n, yb = H - B;
  const y = s.y || {}, stack = s.type === "bar" && !!s.stack;
  const vals = s.series.flatMap((se) => se.values);
  if (stack) s.x.forEach((_, i) => vals.push(s.series.reduce((a, se) => a + (se.values[i] || 0), 0)));
  for (const l of s.lines || []) vals.push(+l.y);
  for (const b of s.bands || []) vals.push(+b.from, +b.to);
  let lo = y.min ?? (s.type === "bar" ? 0 : Math.min(0, ...vals));
  let hi = y.max ?? Math.max(...vals);
  if (!(hi > lo)) hi = lo + 1;
  const step = niceStep(hi - lo, 5);
  if (y.max == null) hi = Math.ceil(hi / step) * step;
  const py = (v) => yb - ((v - lo) / (hi - lo)) * (yb - T);
  const cx = (i) => L + band * (i + 0.5);

  const svg = el("svg", { class: "d", viewBox: `0 0 ${W} ${H}`, role: "img", "aria-label": s.title || "chart" });
  if (s.title) el("text", { class: "ttl", x: 0, y: 18 }, svg, s.title);
  if (y.label) el("text", { class: "ax", x: 0, y: 38 }, svg, y.label);
  for (let v = Math.ceil(lo / step) * step; v <= hi + step / 1e6; v += step) {
    const yy = py(v), t = +v.toFixed(10);
    if (Math.abs(v - lo) > 1e-9) el("line", { class: "grid", x1: L, x2: W - R, y1: yy, y2: yy }, svg);
    el("text", { class: "ax", x: L - 8, y: yy + 4, "text-anchor": "end" }, svg, String(t));
  }
  for (const b of s.bands || []) {
    const a = py(Math.max(+b.from, +b.to)), z = py(Math.min(+b.from, +b.to));
    el("rect", { class: "band", x: L, y: a, width: pw, height: z - a }, svg);
    if (b.label) el("text", { class: "ann", x: L + 6, y: a + 14 }, svg, b.label);
  }
  // top[k][i]: where series k draws category i (centre x, top y), for marks.
  const top = s.series.map(() => []);
  if (s.type === "bar") {
    const gw = band * 0.62, ns = s.series.length, bw = stack ? gw * 0.75 : gw / ns;
    const acc = s.x.map(() => lo);
    s.series.forEach((se, k) => {
      se.values.forEach((v, i) => {
        if (i >= n) return;
        const x = stack ? cx(i) - bw / 2 : cx(i) - gw / 2 + k * bw;
        const from = stack ? acc[i] : lo;
        const y0 = py(from), y1 = py(stack ? from + v : v);
        if (stack) acc[i] += v;
        el("rect", { class: "bar " + se.color, x: x + (stack ? 0 : 1), y: Math.min(y0, y1), width: Math.max(bw - (stack ? 0 : 2), 1), height: Math.abs(y0 - y1) }, svg);
        top[k][i] = [x + bw / 2, Math.min(y0, y1)];
        if (!stack) el("text", { class: "val", x: x + bw / 2, y: Math.min(y0, y1) - 5, "text-anchor": "middle" }, svg, String(v));
      });
    });
    if (stack) acc.forEach((v, i) => el("text", { class: "val", x: cx(i), y: py(v) - 5, "text-anchor": "middle" }, svg, String(+v.toFixed(10))));
  } else {
    const ns = s.series.length;
    s.series.forEach((se, k) => {
      const dx = s.type === "dot" ? (k - (ns - 1) / 2) * 7 : 0;
      const pts = se.values.slice(0, n).map((v, i) => [cx(i) + dx, py(v)]);
      if (s.type === "line") el("path", { class: "ln " + se.color, d: pts.map((p, i) => (i ? "L" : "M") + p[0].toFixed(1) + " " + p[1].toFixed(2)).join(" "), "stroke-width": 2.2 }, svg);
      pts.forEach((p, i) => { el("circle", { class: "pt " + se.color, cx: p[0], cy: p[1], r: s.type === "dot" ? 5.5 : 3.5 }, svg); top[k][i] = p; });
    });
  }
  el("line", { class: "ax", x1: L, x2: W - R, y1: py(lo), y2: py(lo) }, svg);
  s.x.forEach((lab, i) => el("text", { class: "ax", x: cx(i), y: yb + 20, "text-anchor": "middle" }, svg, String(lab)));
  for (const l of s.lines || []) {
    const yy = py(+l.y);
    el("line", { class: "tgt", x1: L, x2: W - R, y1: yy, y2: yy }, svg);
    if (l.label) el("text", { class: "ann", x: W - R, y: yy - 6, "text-anchor": "end" }, svg, l.label);
  }
  for (const m of s.marks || []) {
    const p = (top[m.series] || [])[m.at];
    if (!p) continue;
    const g = el("g", { class: "mk", transform: `translate(${p[0].toFixed(1)} ${(p[1] - (s.type === "bar" ? 26 : 18)).toFixed(1)})` }, svg);
    el("circle", { r: 11 }, g);
    el("text", {}, g, String(m.mark));
  }
  const lg = document.createElement("div");
  lg.className = "legend";
  for (const se of s.series) {
    const sp = document.createElement("span");
    sp.className = se.color;
    sp.textContent = se.name || se.color;
    lg.append(sp);
  }
  return [svg, lg];
}

function charts(scope) {
  for (const fig of scope.querySelectorAll("figure.kit-chart:not([data-kit])")) {
    fig.dataset.kit = "1";
    const js = fig.querySelector('script[type="application/json"]');
    let out;
    try {
      const s = JSON.parse(js ? js.textContent : "");
      checkSpec(s);
      out = drawChart(fig, s);
    } catch (e) {
      const p = document.createElement("p");
      p.className = "kit-chart-error";
      p.textContent = "chart: " + (e && e.message || e);
      out = [p];
    }
    if (js) js.after(...out); else fig.prepend(...out);
  }
}

async function init(scope = document) {
  for (const code of scope.querySelectorAll("pre > code.language-mermaid")) {
    const el = document.createElement("pre");
    el.className = "mermaid";
    blocks.push({ el, src: code.textContent });
    code.parentElement.replaceWith(el);
  }
  for (const el of scope.querySelectorAll("pre.mermaid:not([data-kit])")) {
    if (blocks.some((b) => b.el === el)) continue;
    el.dataset.kit = "1";
    blocks.push({ el, src: el.textContent });
  }
  for (const b of blocks) xyLegend(b);
  charts(scope);
  legends(scope);
  tables(scope);
  zoom(scope);
  if (root.dataset.kitSwitch !== "off") switcher();
  matchMedia("(prefers-color-scheme: dark)").addEventListener("change", () => {
    if (!root.dataset.kitMode) renderMermaid();
  });
  await renderMermaid();
}

// themeSource is exposed for mermaid_test.mjs.
window.aimanKit = { init, render: renderMermaid, themeSource };
if (root.dataset.kitAuto !== "off") {
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", () => init());
  else init();
}
})();
