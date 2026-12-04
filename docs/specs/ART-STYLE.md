# ART-STYLE: One page style for every aiman artifact and design page

**Rev:** 7 · **Size:** project · **Status:** as built

Task: "make the attached page style the standard for every aiman artifact and design page"; rev 2 adds "settings editable from the TUI (stored on the server) for default sharing of artifacts, domains and emails"; rev 4 adds "hand-drawing graphs with SVG, as mermaid's graphs don't allow custom legends/marks" · references: [Sleeve A Liquidity Bot](https://claude.ai/artifact/RCLfrAZD41WK3UJYyv4kSU), [CI-PERF design](https://aiman.fyi/a/etb6nlrovmamforpqxla/)

> Green = new · amber = changed · red = removed or risk

```text
classDef new fill:#d4f7d4
classDef changed fill:#fde9b8
classDef removed stroke-dasharray:4,fill:#f9d0d0
```

## Problem

| What the operator likes (reference) | What aiman gives an agent today | Gap |
|---|---|---|
| Hand-drawn SVG in a bordered figure panel | `svg.d` role classes and a `figure` panel | small: exists, the skill does not ask for it |
| Numbered or lettered marker circles on diagram parts, a notes list under the figure with the same markers | nothing | new component |
| A legend of line swatches under each figure | a legend of delta swatches only (`new`, `changed`, `removed`) | new variant |
| One colour per concern (4 in the reference), each with a soft fill, used the same in diagrams, tables and chips | `--accent` and the delta pairs only | new tokens |
| Coloured chips in table cells that point back to diagram parts | `.tag` for triage words only | new component |
| Graphs (Mermaid `xychart-beta`) where numbers compare | not asked for; xychart gets no theme colours | new rule, new theming |
| Terse captions and notes, one reading column, light and dark | yes (kit, ASD-STE100 rules) | none |

Fix: add these parts to the kit, teach them in the skill and the design template, and let design pages (markdown) use them.

| Sharing case | Today | Wanted |
|---|---|---|
| A new artifact | private: owners only, until someone runs `aiman artifact share` | shared at once with the host's default emails and domains |
| Change the defaults | not possible | TUI page per host, stored on the host by serve |

## Today vs proposed

<figure>
<svg class="d" viewBox="0 0 860 300" role="img" aria-label="Who makes a page and what styles it">
<defs><marker id="m1" class="mute" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto"><path d="M0,0 L10,5 L0,10 z"/></marker>
<marker id="m2" class="new" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto"><path d="M0,0 L10,5 L0,10 z"/></marker></defs>
<rect class="box chg" x="20" y="30" width="200" height="80" rx="10"/><text class="ttl" x="120" y="62" text-anchor="middle">SKILL.md</text><text class="lab" x="120" y="84" text-anchor="middle">Design first · Artifacts · Page style</text>
<rect class="box chg" x="20" y="170" width="200" height="80" rx="10"/><text class="ttl" x="120" y="202" text-anchor="middle">design-template.md</text><text class="lab" x="120" y="224" text-anchor="middle">figure, notes, chart blocks</text>
<rect class="box" x="300" y="30" width="200" height="80" rx="10"/><text class="ttl" x="400" y="62" text-anchor="middle">Agent</text><text class="lab" x="400" y="84" text-anchor="middle">writes .html or .md</text>
<rect class="box chg" x="300" y="170" width="200" height="80" rx="10"/><text class="ttl" x="400" y="202" text-anchor="middle">design/page.go</text><text class="lab" x="400" y="224" text-anchor="middle">md → kit page (marked)</text>
<rect class="box chg" x="600" y="30" width="240" height="220" rx="10"/><text class="ttl" x="720" y="62" text-anchor="middle">kit: theme.css + kit.js</text>
<text x="620" y="96">concern tokens c1–c5</text><text x="620" y="122">marker circles, notes</text><text x="620" y="148">legend lines, chips, pills</text><text x="620" y="174">xychart theme + series legend</text><text x="620" y="200">SVG chart renderer</text><text class="lab" x="620" y="232">copied into every version</text>
<line class="ln dash" x1="222" y1="70" x2="296" y2="70" marker-end="url(#m1)"/>
<line class="ln dash" x1="222" y1="210" x2="296" y2="90" marker-end="url(#m1)"/>
<line class="ln new" x1="502" y1="70" x2="596" y2="70" marker-end="url(#m2)"/><text class="lab" x="549" y="60" text-anchor="middle">.html</text>
<line class="ln" x1="400" y1="112" x2="400" y2="166" marker-end="url(#m1)"/><text class="lab" x="410" y="144">.md</text>
<line class="ln new" x1="502" y1="210" x2="596" y2="210" marker-end="url(#m2)"/>
<g text-anchor="middle" font-weight="600"><circle cx="20" cy="30" r="11" fill="currentColor"/><text x="20" y="34" style="fill:var(--surface)">1</text>
<circle cx="20" cy="170" r="11" fill="currentColor"/><text x="20" y="174" style="fill:var(--surface)">2</text>
<circle cx="300" cy="170" r="11" fill="currentColor"/><text x="300" y="174" style="fill:var(--surface)">3</text>
<circle cx="600" cy="30" r="11" fill="currentColor"/><text x="600" y="34" style="fill:var(--surface)">4</text></g>
</svg>
<figcaption>Amber: changed parts. Numbers match the notes. This figure uses today's kit; rev 2 of this page uses the new parts.</figcaption>
</figure>

<ol class="notes">
<li><b class="mk">1</b> <b>Skill.</b> Design first and Review mode ask for figures first; a new <code>### Page style</code> under Artifacts holds R1–R11.</li>
<li><b class="mk">2</b> <b>Template.</b> One complete figure, a notes list, a chip in a table and a data chart, all as copy-paste HTML.</li>
<li><b class="mk">3</b> <b>Renderer.</b> <code>ArtifactPage</code> keeps marked. It adds the eyebrow and the status pills from the meta line.</li>
<li><b class="mk">4</b> <b>Kit.</b> All new parts live here, so <code>.html</code> pages and design pages get the same look.</li>
</ol>

## The style, as rules

| # | Rule | Kit part |
|---|---|---|
| R1 | One reading column, 920 px at most. Sections: `h2`, one-line lead, then a figure or a table | `.kit-page` (changed: 880 → 920, no rule over `h2`) |
| R2 | Each architecture or flow is a figure: a bordered panel holding a diagram, a legend and a notes list | `figure`, `.legend`, `ol.notes` |
| R3 | Mark diagram parts with numbers (1, 2, 3) or letters (A, B). Each marker has one note under the figure. Markers are `--fg`; the colour goes on the box or line | `.mk` in SVG, `.mk` badge in notes |
| R4 | A figure is in one of two modes. **Concern mode**: each concern has one colour, `c1` to `c5`, on its boxes, lines, arrows, legend and chips; the legend names the concerns. **Delta mode** (design deltas): `new`, `chg`, `del` only. Never mix the modes in one figure | `--c1` … `--c5`, each with `-soft`; Mermaid `g.c1`…`g.c5` |
| R5 | A table row that belongs to a diagram part carries a chip with that part's marker or concern | `.chip.c1` … `.chip.c5`, `.chip.n` |
| R6 | Numbers that compare across time or categories get a graph (bar, line or dot). Use a kit data chart; draw by hand only for a shape it lacks; `xychart-beta` only for a quick chart with no legend needs. A table may follow the graph; it never replaces it | `figure.kit-chart`, chart classes, xychart theme |
| R7 | Delta (new, changed, removed) keeps its own colours and is only for design deltas and before/after | `--new`, `--chg`, `--del` (no change) |
| R8 | Captions and notes are one line where possible. ASD-STE100 for all prose | skill text (no change) |
| R9 | Light and dark from the tokens. No colour literals in page styles (Mermaid `classDef` hex is rewritten by the kit) | computed-style lint in kit test |
| R10 | Architecture, flow and graphs are SVG `<figure>`s (`svg.d`, `.mk`, `.legend`, `ol.notes`). Mermaid is for sequence, state and gantt | skill Design first, template |
| R11 | A figure keeps a readable size: it scales down to 720 px, then scrolls inside its panel. The page never scrolls sideways | `figure svg { min-width:720px }`, `figure { overflow-x:auto }` |

## Default sharing

```mermaid
sequenceDiagram
    autonumber
    participant Op as Operator (TUI)
    participant S as serve
    participant F as artifacts.yaml
    participant P as Publisher
    participant R as R2 meta.json
    rect rgb(212,247,212)
    Op->>S: artifact.defaults_set {emails?, domains?, design_pages?}
    S->>F: read, merge, write (lock, 0600)
    S-->>Op: artifact_defaults + Access warning
    end
    Note over P: later, a session publishes a new artifact
    rect rgb(212,247,212)
    S->>F: read defaults
    S->>P: Publish {Share: defaults} (new artifact, not private)
    P->>R: meta.share = Share
    end
    P-->>S: artifact {id, version, url, share}
```

- **1–3**: operator only. A session caller gets `needs_operator`. A key left out keeps its list; an empty list clears it.
- **4–6**: serve reads the defaults and passes them on `PublishRequest.Share`; `Publisher` reads no host file. Defaults apply once, when an artifact is created. A new version, and an artifact that exists, keep their share list.
- `--private` on publish skips the defaults. `aiman artifact share` and `unshare` still change one artifact.
- Cloudflare Access still admits only the viewers from setup. `defaults_set` and the TUI page say so and print `aiman artifact setup --viewer` / `--viewer-domain`. A stored default signs nobody in.
- Changing the defaults changes no page that exists. The TUI page says to use `aiman artifact share` on those.

```mermaid
flowchart LR
    classDef new fill:#d4f7d4
    classDef changed fill:#fde9b8
    T["T1 TUI: Admin Menu → Artifacts (per remote)"]:::new --> RPC["T2 artifact.defaults / defaults_set"]:::new
    C["T3 CLI: aiman artifact defaults [add|remove|clear]"]:::new --> RPC
    RPC --> ST["T4 artifacts.yaml: share_emails, share_domains, share_design_pages"]:::changed
    ST --> PUB["T5 serve: PublishRequest.Share for a new artifact"]:::changed
    PUB --> M["T6 meta.json, then Store.Save (share_json)"]:::changed
```

- **T1**: one row per remote with an agent API. `a` adds an email or a domain, `d` deletes the row, `enter` saves, `r` reads again, `esc` goes back.
- **T4**: new fields in `~/.aiman/artifacts.yaml` (`config.ArtifactsConfig`). `aiman artifact setup` changes to load, merge and save, so it keeps them. `MarshalServeConfig` never pushes it.
- **T5**: `artifact.publish` without `private`; `design.publish` only when `share_design_pages` is on (Q7).

## Numbers

Kit size per published version, KB (estimate). Drawn by hand in SVG with today's kit classes: grouped bars, a target line, a legend and part markers, which `xychart-beta` cannot draw.

<figure>
<svg class="d" viewBox="0 0 860 300" role="img" aria-label="Kit size per version, today and proposed, for theme.css, kit.js and total">
<g class="lab">
<line class="ln dash" x1="80" y1="40" x2="820" y2="40"/><text x="70" y="44" text-anchor="end">400</text>
<line class="ln dash" x1="80" y1="100" x2="820" y2="100"/><text x="70" y="104" text-anchor="end">300</text>
<line class="ln dash" x1="80" y1="160" x2="820" y2="160"/><text x="70" y="164" text-anchor="end">200</text>
<line class="ln dash" x1="80" y1="220" x2="820" y2="220"/><text x="70" y="224" text-anchor="end">100</text>
<text x="70" y="284" text-anchor="end">0</text><text x="20" y="24">KB</text>
</g>
<line class="ln" x1="80" y1="280" x2="820" y2="280"/>
<rect class="box" x="120" y="73" width="70" height="207" rx="2"/>
<rect class="box new" x="196" y="57" width="70" height="223" rx="2"/>
<rect class="box" x="370" y="275" width="70" height="5" rx="1"/>
<rect class="box new" x="446" y="265" width="70" height="15" rx="1"/>
<rect class="box" x="620" y="68" width="70" height="212" rx="2"/>
<rect class="box new" x="696" y="42" width="70" height="238" rx="2"/>
<g class="lab" text-anchor="middle"><text x="155" y="66">345</text><text x="231" y="50">372</text><text x="405" y="268">8</text><text x="481" y="258">25</text><text x="655" y="61">353</text><text x="731" y="35">397</text></g>
<g text-anchor="middle"><text x="193" y="298">theme.css</text><text x="443" y="298">kit.js</text><text x="693" y="298">total</text></g>
<line class="ln acc" x1="600" y1="28" x2="820" y2="28" stroke-dasharray="6 4"/><text class="lab" x="820" y="22" text-anchor="end">budget 420</text>
<g text-anchor="middle" font-weight="600"><circle cx="266" cy="57" r="11" fill="currentColor"/><text x="266" y="61" style="fill:var(--surface)">1</text>
<circle cx="516" cy="265" r="11" fill="currentColor"/><text x="516" y="269" style="fill:var(--surface)">2</text></g>
</svg>
<div class="legend"><span><i></i>today</span><span class="new"><i></i>proposed</span><span>dashed: budget</span></div>
<figcaption>Bars side by side, from zero. Numbers match the notes.</figcaption>
</figure>

1. **theme.css** grows by one Condensed font face (Decision 17) and the new classes.
2. **kit.js** grows by about 5 KB of style code and about 12 KB of chart renderer (Q6 A).

Every page version carries the kit, so the total counts once per version.

## Graphs

<figure>
<svg class="d" viewBox="0 0 860 210" role="img" aria-label="How a graph reaches the page">
<defs><marker id="g1" class="mute" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto"><path d="M0,0 L10,5 L0,10 z"/></marker></defs>
<rect class="box new" x="20" y="30" width="230" height="70" rx="10"/><text class="ttl" x="135" y="60" text-anchor="middle">figure.kit-chart</text><text class="lab" x="135" y="82" text-anchor="middle">data as inline JSON</text>
<rect class="box new" x="320" y="30" width="230" height="70" rx="10"/><text class="ttl" x="435" y="60" text-anchor="middle">kit.js chart()</text><text class="lab" x="435" y="82" text-anchor="middle">draws svg.d, legend, marks</text>
<rect class="box" x="620" y="30" width="220" height="70" rx="10"/><text class="ttl" x="730" y="60" text-anchor="middle">svg.d in the figure</text><text class="lab" x="730" y="82" text-anchor="middle">same classes as hand SVG</text>
<rect class="box chg" x="20" y="130" width="230" height="60" rx="10"/><text class="ttl" x="135" y="158" text-anchor="middle">hand SVG chart</text><text class="lab" x="135" y="176" text-anchor="middle">chart classes, any shape</text>
<rect class="box chg" x="320" y="130" width="230" height="60" rx="10"/><text class="ttl" x="435" y="158" text-anchor="middle">xychart-beta</text><text class="lab" x="435" y="176" text-anchor="middle">allowed, themed</text>
<line class="ln" x1="252" y1="65" x2="316" y2="65" marker-end="url(#g1)"/><line class="ln" x1="552" y1="65" x2="616" y2="65" marker-end="url(#g1)"/>
<path class="ln dash" d="M252 160 H590 V102" marker-end="url(#g1)"/>
<g text-anchor="middle" font-weight="600"><circle cx="20" cy="30" r="11" fill="currentColor"/><text x="20" y="34" style="fill:var(--surface)">A</text>
<circle cx="320" cy="30" r="11" fill="currentColor"/><text x="320" y="34" style="fill:var(--surface)">B</text>
<circle cx="20" cy="130" r="11" fill="currentColor"/><text x="20" y="134" style="fill:var(--surface)">C</text>
<circle cx="320" cy="130" r="11" fill="currentColor"/><text x="320" y="134" style="fill:var(--surface)">D</text></g>
</svg>
<figcaption>Green: new. Amber: changed. Letters match the notes.</figcaption>
</figure>

<ol class="notes">
<li><b class="mk">A</b> <b>Data chart</b> (default): <code>&lt;figure class="kit-chart"&gt;&lt;script type="application/json"&gt;{…}&lt;/script&gt;&lt;/figure&gt;</code>. Works in <code>.html</code> and <code>.md</code>; JSON in a script element does not run.</li>
<li><b class="mk">B</b> <b>Renderer</b>: bar (grouped or stacked), line, and dot. Series take a token (<code>c1</code>…<code>c5</code>, <code>new</code>, <code>chg</code>, <code>del</code>). Adds value labels, target lines, bands, and <code>.mk</code> markers keyed to notes.</li>
<li><b class="mk">C</b> <b>Hand SVG chart</b>: for a shape the renderer lacks. Chart classes <code>ax</code>, <code>grid</code>, <code>bar.c1</code>, <code>pt.c1</code>, <code>val</code>, <code>tgt</code>, <code>band</code>.</li>
<li><b class="mk">D</b> <b>xychart-beta</b>: allowed for a quick chart with no marks; themed by <code>%% series:</code>.</li>
</ol>

Chart spec (one figure, one chart):

```json
{"type": "bar", "stack": false, "title": "Slowest PR check (min)",
 "x": ["Offchain", "Backend", "Hardhat"],
 "y": {"label": "minutes", "min": 0, "max": 22},
 "series": [{"name": "before", "color": "del", "values": [20.4, 18.8, 15.9]},
            {"name": "after",  "color": "new", "values": [2.8, 2.4, 5.8]}],
 "lines": [{"y": 6, "label": "target"}],
 "marks": [{"series": 1, "at": 2, "mark": "1"}]}
```

## Contract

| Item | Change | Notes |
|---|---|---|
| `--c1`…`--c5`, `--c1-soft`…`--c5-soft` | New tokens, 3 themes × 2 modes | Hues: indigo, purple, slate, cool brown, magenta: off `--accent` and the delta hues in all 6 sets. Kit test checks contrast of chips and 3 px legend lines in both modes |
| `svg.d .box.c1`…`.c5`, `.ln.c1`…, `marker.c1`… | New role classes | Same pattern as `new`, `chg`, `del`, `acc` |
| `svg.d .mk` (`<g class="mk"><circle r="11"/><text>2</text></g>`) | New | Filled `--fg` circle, text in `--surface`, as in the reference |
| `pre.mermaid svg g.c1`…`g.c5` | New: concern colours on Mermaid nodes (`class X c1`) | Same CSS pattern as the delta classes |
| `svg.d text` | Changed: halo (`paint-order: stroke`, `--surface`) | Labels stay readable over lines, as in the reference |
| `.legend .c1`…`.c5` | New: line swatch (22×3 px), coloured label | Delta swatches stay |
| `ol.notes` (`<li><b class="mk c1">1</b> text</li>`) | New: two-column grid of keyed notes under a figure | |
| `.chip`, `.chip.c1`…`.c5`, `.chip.n` | New: small uppercase pill in table cells | `.tag` stays for triage |
| `.pill`, `.pill.off`, `.callout` | New: status pills under the title; a risk callout in `--del-soft` / `--del` | From the reference |
| xychart in `mermaidTheme()` | New: `xyChart.plotColorPalette` from the series tokens, else `c1`…`c5`; axis and title colours from tokens | An `%%{init}%%` `plotColorPalette` in the source wins, and the legend reads it |
| `figure.kit-chart` with inline JSON (`type`, `stack`, `title`, `x`, `y`, `series[{name,color,values}]`, `lines`, `bands`, `marks`) | New: kit.js draws an `svg.d` chart, a line legend and value labels; a bad spec shows an error line in the figure, never a blank | Bar grouped or stacked, line, dot. Fits 720 px, then scrolls (R11) |
| Chart classes `svg.d .ax`, `.grid`, `.bar.c1`…, `.pt.c1`…, `.val`, `.tgt`, `.band` | New: for hand SVG charts and the renderer | Tokens only |
| `%% series: today:del \| proposed:new` in an xychart | New: each series names a token (`c1`…`c5`, `new`, `chg`, `del`); the kit colours the series and draws a line legend under the chart | xychart has no legend of its own |
| Notes and chips in markdown | Raw HTML, the same as in `.html` pages: `<ol class="notes">`, `<span class="chip c2">` | No shorthand dialect (Decision 9) |
| `internal/design/page.go` | Changed: one meta grammar, `**Rev:** 3 · **Size:** project · **Status:** in review`; each labelled part becomes a pill, `.off` for `off`, `paused`, `draft`; width 920 | `page_test.go` covers it and the old unlabelled line |
| `artifact.defaults {}` | New: `{"type":"artifact_defaults","share":{"emails":[…],"domains":[…]},"design_pages":bool,"note"}` (`note`: the Access limit) | Any caller. Off the gateway device list |
| `artifact.defaults_set {emails?, domains?, design_pages?}` | New: a key left out keeps its value, an empty list clears it; answers `artifact_defaults` | `needs_operator` for a session caller; `invalid_params` by `ShareList.check`; off the gateway device list; ledger `artifact.defaults_set` on `domain.ArtifactsLedger` with counts, never addresses |
| `artifact.publish {…, private?}` | Changed: serve sets `PublishRequest.Share` from the defaults for a new artifact unless `private`; the result adds `share` | CLI `aiman artifact publish --private` |
| `artifact.PublishRequest.Share` | New field; `Publisher` copies it into `meta.json` for a new artifact only | No host path in `Publisher` |
| `~/.aiman/artifacts.yaml` | New fields `share_emails`, `share_domains`, `share_design_pages`; serve and setup both load, merge and save under `artifacts.yaml.lock` | 0600; missing fields mean no defaults |
| `aiman artifact defaults [add\|remove] [--email E …] [--domain D …]`, `aiman artifact defaults clear`, `--design-pages on\|off` | New CLI | Changes are the operator's |
| SKILL.md Artifacts, AGENTS.md Artifacts sections | Changed: a new page starts shared with the host defaults; `--private` keeps it owners-only; `artifact.share` widens one page; Access admits only setup's viewers | Skill acceptance check |
| `internal/ui/artifact_defaults.go` | New TUI page, Admin Menu → Artifacts | Messages routed globally (`routeRemoteServiceMsg`) |
| `api/openapi.yaml`, `allowlist_test.go` | Both methods in OpenAPI; both off the device list | `TestOpenAPIListsEveryMethodAndEvent` |
| `SKILL.md` | Design first and Review mode rewritten to R10 (figure first); new `### Page style` under Artifacts with R1–R11; points to `kit/testdata/style.html` as the look to match | ASD-STE100 |
| `design-template.md` | One complete copy-paste figure (`svg.d`, markers, legend, notes, a chip in a table) and one `%% series:` chart; meta line in the new grammar | Mermaid stays for sequence, state, gantt |
| `kit/testdata/page.html`, `kit/testdata/style.html` | New `style.html`: the reference page ported to kit classes; `page.html` gains a chart, notes and chips | `kit_test.mjs` renders both |
| `kit_test.mjs` | New checks: every `.mk` in a figure has a note; xychart drawn with the series colours; computed-style colour lint; contrast of chips and legend lines; the template rendered through `ArtifactPage` | Figure scroll allowed under 720 px, page scroll never |

## Open questions

| Question | Options | Cost |
|---|---|---|
| Q7 Do design pages (and review briefs) get the defaults? | A (recommended): yes, with a TUI switch `share_design_pages`, on by default. B: never; design pages stay owners-only | A: a review brief of a PR goes to the same viewers as every page; turn the switch off for that. B: the operator shares each design page by hand |
| Q6 How large may the chart renderer be? | A (recommended): bar, line and dot only, about 12 KB in kit.js, no axes beyond linear and category. B: also log scale, time axis, dual axis, about 25 KB | A: a log or time axis needs a hand chart. B: more code in every page version and more to test |
| Q3 Which theme is the default? | A (recommended): plex, as today, tuned to the reference. B: a new fourth theme `ref` | A: one theme to keep right. B: four themes, and the skill must name it |

## Risks

- **Concern and delta colours.** R4 keeps them in separate figures; the kit test checks the hues stay apart in all 6 sets.
- **Hand SVG is slow to write.** The skill asks for it for architecture and flow; Mermaid stays allowed for sequence, state and gantt.
- **Raw HTML in markdown** depends on marked keeping it. marked 15 does by default; the kit test renders the template through `ArtifactPage`.
- **`xychart-beta` is beta** and has no grouped bars. It is the one chart type the CSP allows without a new script; a breaking Mermaid change shows in the kit test.

## Decisions

| # | Decision | From |
|---|---|---|
| 1 | Concern colours are generic `c1`–`c5`; each page names them in its legend | agent |
| 2 | Delta colours stay separate and keep their meaning | agent |
| 3 | Graphs are SVG: a kit data chart by default, hand SVG for other shapes, `xychart-beta` only for quick charts. No chart library from a CDN | operator (rev 4) |
| 4 | PR descriptions are not in scope: GitHub renders Mermaid only | agent |
| 5 | Default sharing is stored on the host by serve, edited from the TUI or CLI through RPCs; the laptop config holds none of it | operator |
| 6 | Defaults apply when an artifact is created; `--private` skips them | agent |
| 7 | Concern and delta are two figure modes, never mixed; concern hues indigo, purple, slate, cool brown, magenta, contrast-checked | consult high |
| 8 | Marker circles are `--fg`; the concern colour goes on the box or line | consult high |
| 9 | Notes and chips are raw HTML in both `.html` and `.md`; the template holds copy-paste blocks (Q1 B) | consult high |
| 10 | (kept for xychart) `%% series: name:token` colours xychart series and draws the legend; an `%%{init}%%` palette wins; captions say that bars overlap | consult high |
| 11 | Graphs stay required where numbers compare across time or categories; a table alone is not enough | operator (consult high asked for optional: rejected) |
| 12 | Design first and Review mode are rewritten to figure first; the template holds a full figure; `style.html` is the look to match; tests render it | consult high |
| 13 | Concern classes on Mermaid nodes (`g.c1`…`g.c5`) | consult medium |
| 14 | A figure scales to 720 px, then scrolls inside its panel; the page never scrolls | consult medium |
| 15 | One labelled meta grammar for pills, tested with the old form | consult medium |
| 16 | `.callout` uses the risk colours `--del-soft` / `--del` | consult medium |
| 17 | Plex `--display` becomes IBM Plex Sans Condensed 600 (Q2 A) | consult low |
| 18 | Colour lint reads computed page styles, not Mermaid source | consult low |
| 19 | Serve passes the defaults on `PublishRequest.Share`; design pages take them only with `share_design_pages` (Q7) | consult high, consult medium |
| 20 | Piece P rewrites the Artifacts sections of SKILL.md and AGENTS.md for shared-by-default pages, with an acceptance check | consult high |
| 21 | `defaults_set` patches: a key left out keeps its list; CLI `add`, `remove`, `clear` | consult high |
| 22 | Defaults live in `artifacts.yaml`; setup loads, merges and saves | consult medium |
| 23 | Q4 A: a default Access does not admit is stored, with the setup command shown; serve does not edit Access | consult medium |
| 24 | Q5 A: defaults never change pages that exist; the TUI says so | consult medium |
| 25 | This page uses `<ol class="notes">`; no shorthand text remains; piece S checks R1–R11 | consult medium |
| 26 | Share is `share_json` on the `artifacts` row; no new table | consult low |
| 27 | Both defaults methods are off the gateway device list | consult low |

Rejected: graphs optional when a table is small (operator asked for graphs wherever numbers compare). Markdown shorthands for notes and chips (two dialects). A chart library such as Chart.js (a CDN script on every page; xychart already renders). Fixed concern names such as `aws` or `ops` (they fit one domain only).

## Breakdown

```mermaid
flowchart LR
    classDef s fill:#d4f7d4
    classDef m fill:#fde9b8
    classDef l fill:#f9d0d0
    K["K kit: tokens, classes, xychart, tests"]:::m
    D["D design/page.go: pills, width"]:::s
    S["S SKILL.md, design-template.md, Go tests"]:::m
    P["P default sharing: store, RPCs, publish, CLI"]:::m
    U["U TUI page: Admin Menu → Artifacts"]:::m
    G["G kit chart renderer"]:::m
    K --> G
    K --> D
    K --> S
    P --> U
```

| Piece | Owns files | Parallel group | Depends on | Complexity | Tier | Acceptance tests |
|---|---|---|---|---|---|---|
| K | `internal/artifact/kit/theme.css`, `kit.js` (style parts), `fonts/`, `testdata/style.html`, `kit_test.mjs` | 1 | none | M | smart | `node --test internal/artifact/kit/kit_test.mjs` (Chromium: both test pages, 3 themes × 2 modes, every `.mk` has a note, xychart drawn with series colours) |
| G | `internal/artifact/kit/kit.js` (chart renderer, one section), `testdata/charts.html`, `chart_test.mjs` | 2 | K | M | smart | `node --test internal/artifact/kit/chart_test.mjs` (each type and option drawn; bar heights match values within 1 px; legend and marks present; bad spec shows the error line; no page scroll at 390 px) |
| D | `internal/design/page.go`, `internal/design/page_test.go` | 2 | K | S | worker | `go test ./internal/design/` |
| P | `internal/artifact/publish.go`, `internal/infra/config/config.go` (`ArtifactsConfig`), `internal/server/handlers_artifact.go`, `handlers_design.go`, `cmd/aiman/artifact_cmd.go`, `artifact_serve.go`, `api/openapi.yaml`, `internal/gateway/allowlist_test.go`, `AGENTS.md`, the Artifacts section of `SKILL.md` | 1 | none | M | smart | `go test ./internal/artifact/ ./internal/server/ ./internal/infra/config/ ./internal/gateway/ ./internal/aimanskill/` (new artifact gets defaults; `private` skips; existing keeps its list; design page only with the switch; partial set keeps the other list; setup keeps the fields; session caller `needs_operator`; skill says shared by default and `--private`) |
| U | `internal/ui/artifact_defaults.go`, `internal/ui/artifact_defaults_test.go`, the Admin Menu entry | 2 | P | M | worker | `go test ./internal/ui/ -run ArtifactDefaults` (load, add, delete, save calls `artifact.defaults_set`, error shown) |
| S | `internal/aimanskill/SKILL.md`, `design-template.md`, `design_style_acceptance_test.go` | 2 | K | M | smart | `go test ./internal/aimanskill/` (Page style names R1–R11; the template has `<ol class="notes">`, a `kit-chart` figure and xychart, the graph rule is present) |

K, D, S share the style contract; P, U share the defaults contract. Groups 1 run at once (disjoint files). K and P can be children; D, S and U are small enough to build here.

## Explain it back

1. The kit gains five concern colours, marker circles, keyed notes, line legends, chips and pills, from the reference page.
2. Numbers that compare get an SVG graph: a kit data chart with a legend and markers, or one drawn by hand. A table alone is not enough.
3. Design pages in markdown get the same parts through the same raw HTML as `.html` pages.
4. The skill states the style once, in ASD-STE100, and every page section points to it.
5. Delta colours keep their meaning; concern colours are separate.
6. Each host keeps default share emails and domains in `artifacts.yaml`. The operator edits them in the TUI; new artifacts start shared with them unless `--private`. Access still admits only setup's viewers.

## Deviations from the approved design

| # | Deviation | Why |
|---|---|---|
| 1 | K and G ran as one child (`kit-style`). | The style test page holds a `kit-chart`, so K could not pass alone. |
| 2 | The kit renders Mermaid off the page with `mermaid.render()`. | `mermaid.run()` lays out inside the `pre`, which broke the fit checks. |
| 3 | `.c1`-`.c5`, `.new`, `.chg`, `.del`, `.acc` set the inherited properties `--k` and `--ks`. | One rule colours boxes, lines, legend swatches and chips. A plain chip inside such an element takes its colour. |
| 4 | Plex dark `--c4` is `#b8a090`. Each mode uses one concern set for all 3 themes. | The first value was too close to grotesk dark `--del`. |
| 5 | Chart bands are `{from, to, label?}`. The figure keeps its `figcaption` and `ol.notes` after the chart. `.val` shows the value as written. | Fixed by the acceptance tests; the design did not settle them. |
| 6 | The colour distance test applies to the concern colour (stroke), not the soft fill. | Soft tints cannot be 40 apart; the reference's own are 10-15 apart. |
| 7 | The kit tests share `testlib.mjs`, which also finds Playwright in the working directory. | ESM ignores `NODE_PATH`, so the old kit test always skipped. |
| 8 | U was built in this session, not as a child. With more than one remote the page shows a remote list first. | Small piece; the remote pick was not in the design. |
| 9 | Review briefs get the defaults through `design.publish`, the same switch. | A review brief is a design publish with key `pr-<n>`. |

