# KEY: Title in plain words

<!-- Copy to .aiman_design.md, fill in order, delete comments. Lead each section with a table or diagram; captions of one line; no paragraph over two lines. Model: docs/specs/aws-console-login.md -->

**Rev n** · small | project · draft | in review | approved | as built · task link · spec `docs/specs/KEY.md`

> Green = new · amber = changed · red = removed or risk

```text
classDef new fill:#d4f7d4
classDef changed fill:#fde9b8
classDef removed stroke-dasharray:4,fill:#f9d0d0
```

<!-- Sequence diagrams have no classes: wrap new steps in rect rgb(212,247,212), changed in rect rgb(253,233,184). -->

## Problem

<!-- Who is hit, today, in a table. One line under it for the fix. -->

| Case | Today | Wanted |
|---|---|---|

## Today vs proposed

<!-- One flowchart of the touched part. Mark each node new, changed or removed. Link files as path:line in a caption. -->

```mermaid
flowchart LR
    classDef new fill:#d4f7d4
    classDef changed fill:#fde9b8
    classDef removed stroke-dasharray:4,fill:#f9d0d0
```

## Flow

<!-- The main behaviour, new steps in a green rect. Add a gantt timeline or a trust-boundary flowchart when it applies (lifetimes, credentials, who can read what). -->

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

## Contract

<!-- Methods, fields, codes, files: one row each, with what changed. -->

| Item | Change | Notes |
|---|---|---|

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
    classDef s fill:#d4f7d4
    classDef m fill:#fde9b8
    classDef l fill:#f9d0d0
```

| Piece | Owns files | Parallel group | Depends on | Complexity | Tier | Acceptance tests |
|---|---|---|---|---|---|---|

## Explain it back

<!-- Three to five points the reader can explain without the agent. -->

1.

## Deviations from the approved design

<!-- Optional, as built only: each place the shipped code differs, and why. -->
