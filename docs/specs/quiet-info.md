# quiet-info: quiet info notes and finished-child notes

Design: `.aiman_design_quiet_info.md` rev 2 (approved). Follows `docs/specs/todo-steer.md`. Pieces: Q1 children, Q2 quiet text notes, Q3 skill rule.

## Behaviour

### Q1 children

1. `Classify` does not change. `merged_pr`, `report_idle`, `ended_with_report` and `closed_by_hand` give `finished_guess`.
2. aiman never calls `Finish` for a `finished_guess` child. This includes `merged_pr`.
3. A `landed` child goes through `finishLanded` as before.
4. A `finished_guess` child gives one part in the parent's children note: `<name> finished? (<reason> <age>): terminate it with aiman session terminate <name> when its work is merged`.
5. `careAct` records `child.verdict` with verdict `finished_guess` and the reason when it sends that part.
6. A `finished_guess` part is sent once per class, as a blocked or stalled part is. `lastSent` reads the class from the ledger after a serve restart.
7. A child that goes back to `working` records `working`. A later `finished_guess` is sent again.
8. The children note stays a wake note. It goes through `Tracker.Steer`, never `Tracker.SteerQuiet`.
9. `Tracker.SteerQuiet func(parentID, text string)` is new. When it is nil, a caller uses `Steer`.

### Q2 quiet text notes

10. `SteerNote.Quiet` marks a free-text note as quiet. Only the caller sets it.
11. `flush` puts the quiet texts of a window in one record and the other texts in one record. It writes at most three records, in this order: quiet text, to-do, wake text.
12. A quiet text record has `Quiet` set. A wake text record does not.
13. `deliver` treats a quiet text record as a quiet to-do record (todo-steer rules 9 to 11). With a claim path it is held. A quiet record in front of a typed wake batch goes along.
14. `EnqueuePeer` ignores `SteerNote.Quiet`. A peer record is never quiet.
15. The feed push note is quiet.
16. The `child <name> landed on <branch>` note is quiet only when another visible child of the same parent has the stored child-care verdict `working`. The landing child itself does not count. A hidden child does not count. A child with no stored verdict does not count.
17. The landed note wakes when no other child is `working`, also when other children are `blocked`, `stalled` or `finished_guess`.
18. All other `[aiman]` notes stay wake notes.

### Q3 skill

19. The skill tells the coordinator to terminate each child when its work is merged or abandoned, and never to finish with a child running.

## Contract

| Item | Change |
|---|---|
| `server.SteerNote.Quiet bool` | new: a text note the caller marks quiet; `flush` partitions texts by it and writes quiet text, to-do, wake text in that order; peer notes never quiet |
| `docs/specs/todo-steer.md` | amend: a text record is quiet only when the caller set `SteerNote.Quiet` |
| `coordinator.Tracker.SteerQuiet func(parentID, text string)` | new; nil falls back to `Steer` |
| `careAct` | `finished_guess` gives a note part once per class (ledger `child.verdict`) |
| `handlers_land.go` landed note | quiet only when another visible child of the parent has verdict `working` |
| `feedpush` note | quiet |
| `SKILL.md` | rule: terminate each child when its work is merged or abandoned; never finish with one running |

## Acceptance tests

1. `internal/coordinator/finished_guess_acceptance_test.go`:
   - Each `finished_guess` reason gives one part that names the child, `finished?` and `aiman session terminate <name>`, and records `child.verdict`.
   - A second pass sends nothing. `LastSent` returning `finished_guess` sends nothing.
   - `working` then `finished_guess` sends again.
   - `Finish` is never called for a guess, `merged_pr` included. A landed child is finished as before.
   - The children note goes through `Steer` when `SteerQuiet` is set.
2. `internal/server/steer_quiet_text_acceptance_test.go`:
   - A quiet text alone is stored quiet. For Claude it is held, the flag stays and a claim takes it. For Grok it is typed.
   - Quiet text and wake text in one window are typed in one batch, quiet text first.
   - Quiet text and a wake to-do are typed. Quiet text and a quiet to-do are held.
   - One flush writes quiet text, to-do, wake text in that order, with at most one record of each.
   - A peer note with `Quiet` set is stored as a wake note and typed.
   - The feed push note is stored quiet.
   - The landed note is quiet only with a `working` sibling (rules 16 and 17).
3. `internal/aimanskill/child_care_acceptance_test.go`: the rule of Q3.

## Out of scope

- aiman ending a `merged_pr` child. A merged child can have follow-up work.
- Any other `[aiman]` note becoming quiet.
