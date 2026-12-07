# KEY: Title in plain words

<!-- Copy to .aiman_design.md, fill in order, delete comments. Follow the skill's Page style (R1-R11). Lead each section with a figure, graph or table; captions of one line; no paragraph over two lines. The look to match: kit/testdata/style.html in the aiman repository. -->

**Rev:** 1 · **Size:** small | project · **Status:** draft | in review | approved | as built · **Spec:** `docs/specs/KEY.md`

<!-- Each "**Label:** value" part becomes a status pill. draft, off and paused show as muted pills. -->

> Green = new · amber = changed · red = removed or risk

<!-- The classDef lines below become a swatch legend. Copy them into a Mermaid flowchart to mark its nodes. -->

```text
classDef new fill:#d4f7d4
classDef changed fill:#fde9b8
classDef removed stroke-dasharray:4,fill:#f9d0d0
```

## Problem

<!-- Who is hit, today, in a table. One line under it for the fix. When the problem has numbers that compare (times, sizes, counts), show them as a graph first. -->

| Case | Today | Wanted |
|---|---|---|

## Today vs proposed

<!-- A hand-drawn figure of the touched part. Delta mode: box classes new, chg, del. Number each part with a marker; give each marker one note under the figure. Link files as path:line in the notes. -->

<figure>
<svg class="d" viewBox="0 0 860 220" role="img" aria-label="One line that says what the figure shows">
<defs>
<marker id="a-fg" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M0,0 L10,5 L0,10 z"/></marker>
<marker id="a-new" class="new" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse"><path d="M0,0 L10,5 L0,10 z"/></marker>
</defs>
<rect class="box" x="20" y="60" width="200" height="90" rx="10"/>
<text class="ttl" x="120" y="98" text-anchor="middle">Caller</text>
<text class="lab" x="120" y="120" text-anchor="middle">what it does today</text>
<rect class="box chg" x="330" y="60" width="200" height="90" rx="10"/>
<text class="ttl" x="430" y="98" text-anchor="middle">Changed part</text>
<text class="lab" x="430" y="120" text-anchor="middle">path/file.go</text>
<rect class="box new" x="640" y="60" width="200" height="90" rx="10"/>
<text class="ttl" x="740" y="98" text-anchor="middle">New part</text>
<text class="lab" x="740" y="120" text-anchor="middle">path/new.go</text>
<line class="ln" x1="222" y1="105" x2="326" y2="105" marker-end="url(#a-fg)"/>
<line class="ln new" x1="532" y1="105" x2="636" y2="105" marker-end="url(#a-new)"/>
<text class="lab" x="584" y="95" text-anchor="middle">new call</text>
<g class="mk" transform="translate(20 60)"><circle r="11"/><text>1</text></g>
<g class="mk" transform="translate(330 60)"><circle r="11"/><text>2</text></g>
<g class="mk" transform="translate(640 60)"><circle r="11"/><text>3</text></g>
</svg>
<div class="legend"><span class="new">new</span><span class="chg">changed</span><span class="del">removed</span></div>
<ol class="notes">
<li><b class="mk">1</b> <b>Caller.</b> One line: what it does and the file.</li>
<li><b class="mk">2</b> <b>Changed part.</b> One line: what changes.</li>
<li><b class="mk">3</b> <b>New part.</b> One line: what it adds.</li>
</ol>
</figure>

## Flow

<!-- The main behaviour. Mermaid sequenceDiagram is fine here: wrap new steps in rect rgb(212,247,212), changed in rect rgb(253,233,184). Use a hand figure with concern colours (c1-c5) when the flow has more than one concern (for example money in and money out). -->

```mermaid
sequenceDiagram
    autonumber
```

## States

<!-- When it applies: anything with a lifecycle. -->

```mermaid
stateDiagram-v2
    [*] --> start
```

## Numbers

<!-- Required when the page has numbers that compare across time or categories: a graph first, a table may follow. Colours: del for before, new for after, c1-c5 for other series. Say in the caption whether bars are side by side or stacked. Leave this section out only when the page has no such numbers. -->

<figure class="kit-chart">
<script type="application/json">
{"type": "bar", "stack": false, "title": "What is measured (unit)",
 "x": ["Case A", "Case B", "Case C"],
 "y": {"label": "unit", "min": 0, "max": 20},
 "series": [{"name": "before", "color": "del", "values": [18, 12, 9]},
            {"name": "after", "color": "new", "values": [4, 3, 5]}],
 "lines": [{"y": 6, "label": "target"}],
 "marks": [{"series": 1, "at": 2, "mark": "1"}]}
</script>
<figcaption>Bars side by side, from zero. Measured on DATE.</figcaption>
<ol class="notes">
<li><b class="mk">1</b> One line on the marked bar.</li>
</ol>
</figure>

## Contract

<!-- Methods, fields, codes, files: one row each, with what changed. A row that belongs to a figure part carries a chip with that part's marker or concern. -->

| Item | Part | Change | Notes |
|---|---|---|---|
| `path/file.go` | <span class="chip n">2</span> | | |

## Open questions

<!-- Optional: when questions remain. One row each: what it decides, options, cost. -->

| Question | Options | Cost |
|---|---|---|

## Decisions

<!-- One row per decision and per consult objection. From: consult high, consult medium, consult low or operator. -->

| # | Decision | From |
|---|---|---|

Rejected: option and reason, one line each.

## Breakdown

<!-- Pieces in one parallel group own disjoint files. Acceptance tests are exact commands. -->

```mermaid
flowchart LR
    %% One node per piece, classed by complexity: S is c1, M is c3, L is c5. The kit themes these classes.
    p1[P1 S]:::c1 --> p2[P2 M]:::c3 --> p3[P3 L]:::c5
```

| Piece | Owns files | Parallel group | Depends on | Complexity | Tier | Acceptance tests |
|---|---|---|---|---|---|---|

## Explain it back

<!-- Three to five points the reader can explain without the agent. -->

1.

## Deviations from the approved design

<!-- Optional, as built only: each place the shipped code differs, and why. -->
