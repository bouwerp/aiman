// Shared helpers for the kit browser tests (kit_test.mjs, chart_test.mjs).
// Not part of the kit: embed.go embeds only theme.css and kit.js.
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";

export const here = path.dirname(fileURLToPath(import.meta.url));

// loadChromium finds Playwright from this file, the working directory
// (e2e/console after npm ci) or NODE_PATH. ESM import ignores NODE_PATH, so the
// fallbacks use require. Returns undefined when Playwright is not installed.
export async function loadChromium() {
  try {
    return (await import("playwright")).chromium;
  } catch {}
  const roots = [process.cwd(), ...(process.env.NODE_PATH || "").split(path.delimiter).filter(Boolean)];
  for (const r of roots) {
    try {
      return createRequire(path.join(path.resolve(r), "noop.js"))("playwright").chromium;
    } catch {}
  }
  return undefined;
}

export function cspFromWorker() {
  const src = fs.readFileSync(path.join(here, "../worker/worker.js"), "utf8");
  const cdns = src.match(/const CDNS = "([^"]+)"/)[1];
  const block = src.match(/const CSP = \[([\s\S]*?)\]\.join/)[1];
  return [...block.matchAll(/(["`])(.*?)\1/g)].map((m) => m[2].replace("${CDNS}", cdns)).join("; ");
}

// serve answers like the Worker: every file with the Worker's CSP.
// "/" is testdata/page.html, "/<name>.html" is testdata/<name>.html,
// "/kit/<file>" is the kit file.
export function serve() {
  const csp = cspFromWorker();
  const types = { ".html": "text/html; charset=utf-8", ".css": "text/css", ".js": "text/javascript", ".woff2": "font/woff2" };
  const srv = http.createServer((req, res) => {
    const url = req.url.split("?")[0];
    let f;
    if (url === "/") f = path.join(here, "testdata/page.html");
    else if (/^\/[a-z0-9-]+\.html$/.test(url)) f = path.join(here, "testdata", url.slice(1));
    else f = path.join(here, url.replace(/^\/kit\//, ""));
    if (!f.startsWith(here) || !fs.existsSync(f) || !fs.statSync(f).isFile()) { res.writeHead(404); return res.end(); }
    res.writeHead(200, { "Content-Type": types[path.extname(f)] || "application/octet-stream", "Content-Security-Policy": csp });
    res.end(fs.readFileSync(f));
  });
  return new Promise((r) => srv.listen(0, "127.0.0.1", () => r(srv)));
}

export const THEMES = ["plex", "grotesk", "signal"];
export const SCHEMES = ["light", "dark"];

// Browser-side helpers, installed with page.evaluate(BROWSER_HELPERS).
// They define window.__t with colour parsing, token reads and contrast.
export const BROWSER_HELPERS = `
window.__t = (() => {
  function parse(c) {
    const m = String(c).match(/rgba?\\(([^)]+)\\)/);
    if (!m) return null;
    const p = m[1].split(/[ ,\\/]+/).filter(Boolean).map(Number);
    return { r: p[0], g: p[1], b: p[2], a: p.length > 3 ? p[3] : 1 };
  }
  function probe(css) {
    const d = document.createElement("div");
    d.style.cssText = css;
    document.body.append(d);
    const c = getComputedStyle(d).color;
    d.remove();
    return parse(c);
  }
  // token reads a --name as rgb, or null when the token is not defined.
  function token(name) {
    const raw = getComputedStyle(document.documentElement).getPropertyValue("--" + name).trim();
    if (!raw) return null;
    return probe("color:" + raw);
  }
  function dist(a, b) { return Math.hypot(a.r - b.r, a.g - b.g, a.b - b.b); }
  function lum(c) {
    const f = (v) => { v /= 255; return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4); };
    return 0.2126 * f(c.r) + 0.7152 * f(c.g) + 0.0722 * f(c.b);
  }
  function contrast(a, b) { const x = lum(a), y = lum(b); return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05); }
  function over(top, under) {
    const a = top.a;
    return { r: top.r * a + under.r * (1 - a), g: top.g * a + under.g * (1 - a), b: top.b * a + under.b * (1 - a), a: 1 };
  }
  // effectiveBg composites background colours from the element up to the root.
  function effectiveBg(el) {
    const layers = [];
    for (let n = el; n && n.nodeType === 1; n = n.parentElement) {
      const c = parse(getComputedStyle(n).backgroundColor);
      if (c && c.a > 0) { layers.push(c); if (c.a >= 1) break; }
    }
    let acc = { r: 255, g: 255, b: 255, a: 1 };
    for (let i = layers.length - 1; i >= 0; i--) acc = over(layers[i], acc);
    return acc;
  }
  function same(a, b, tol = 2) { return !!a && !!b && dist(a, b) <= tol; }
  const str = (c) => c ? "rgb(" + [c.r, c.g, c.b].map(Math.round).join(",") + ")" : "none";
  return { parse, token, dist, contrast, effectiveBg, same, str };
})();
`;

export function themeURL(base, page, theme) {
  return `${base}${page}?theme=${theme}`;
}
