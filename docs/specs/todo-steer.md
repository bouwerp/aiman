# todo-steer: quiet to-do notes and prompt-time delivery

Design: `.aiman_design_todo_steer.md` rev 3 (approved). Pieces: P1 quiet notes, P2 prompt claim.

## Behaviour

1. A to-do change has one or more ops. A change wakes when one op or more wakes.
2. These ops wake: `OpAdd`; `OpState` to `active`; `OpState` to `pending` from `done` or `dropped`.
3. These ops do not wake: `OpState` to `done` or `dropped`; `OpState` from `active` to `pending`; `OpEdit`; `OpMove`; `OpRemove`; `OpRef`.
4. `Diff` sets `Op.From` on each `OpState` to the old state of the item.
5. `Steerer.flush` stores the to-do record of a window with `Quiet` set to `!Wakes()` of all the ops of that window.
6. A text record is quiet only when the caller set `SteerNote.Quiet`; `flush` writes quiet text, to-do and wake text as separate records in that order. `EnqueuePeer` never sets `Quiet` on a peer record.
7. The `steer_notes.quiet` column is `INTEGER DEFAULT 0`. A row written before the column existed reads as not quiet, so it wakes.
8. `deliver` reads `hasClaimPath(id)` at each pass.
9. When `hasClaimPath` is true, `deliver` passes over quiet rows and types the next wake batch or peer batch. A quiet row in front of a typed wake batch goes along in that batch. A peer note is still typed alone.
10. When `hasClaimPath` is true and the queue holds only quiet rows, `deliver` types nothing. The pending flag stays set, so a hook can claim the rows.
11. When `hasClaimPath` is false, `deliver` types quiet rows as it types wake rows.
12. `hasClaimPath(id)` is true only when `sessions.steer_hooks` is on and `agent.BaseOf(AgentName)` of the session row is in `steerPromptVendors`. An unknown session gives false.
13. `steerPromptVendors` holds `claude` only. Codex joins after a live check that includes the UserPromptSubmit group trusted by `TrustCodexHooks`. Grok joins after a UserPromptSubmit live check.
14. `SetSteerHooks(false)` kicks the delivery of every session, so held quiet rows are typed.
15. With `SteerHooks` on, the install writes a UserPromptSubmit group that runs `steer-hook.sh <vendor>` beside the PostToolUse group, for each vendor in `steerPromptVendors`.
16. With `SteerHooks` off, the install removes the UserPromptSubmit and PostToolUse steer groups. It keeps all other groups.
17. `aiman steer claim --hook <vendor>` passes the payload `hook_event_name` to `SteerHookOutput`. The output names that event.
18. If the live check shows the first-prompt JSON error (anthropics/claude-code#17550), Claude UserPromptSubmit can print plain text in place of JSON.
19. `steer.claim` and `steer.ack` do not change.

## Contract

| Item | Part | Change |
|---|---|---|
| `todo.Op.From domain.TodoState` | P1 | new: old state of an `OpState`, set by `Diff` |
| `func (c todo.Change) Wakes() bool` | P1 | new: rules 2 and 3 |
| `domain.SteerRecord.Quiet bool` | P1 | new |
| `steer_notes.quiet INTEGER DEFAULT 0` | P1 | new column, added with `ALTER TABLE` as `"from"` is |
| `Repository.AddSteerNote`, `ListUndeliveredSteerNotes` | P1 | write and read `quiet` |
| `Steerer.flush` | P1 | rules 5 and 6 |
| `Steerer.deliver` | P1 | rules 8 to 11 |
| `steerTarget.hasClaimPath(id string) bool` | P1 | new; `Server` implements rule 12 |
| `Server.SetSteerHooks(on bool)` | P1 | off kicks every session (rule 14) |
| `agenthook.steerPromptVendors` | P2 | new: `[]string{"claude"}` |
| `agenthook.SteerHookOutput(vendor, event, text string) ([]byte, error)` | P2 | takes the event; Claude, Codex and Grok put it in `hookEventName` |
| UserPromptSubmit steer group | P2 | rules 15 and 16 |
| `cmd/aiman/steer_cmd.go` | P2 | passes `hook_event_name` to `SteerHookOutput` |

## Acceptance tests

1. `internal/todo/wakes_acceptance_test.go`: `Diff` sets `Op.From`; `Wakes()` for each kind of op in rules 2 and 3; a change with one waking op among quiet ops wakes; an empty change does not wake.
2. `internal/server/steer_quiet_acceptance_test.go`:
   - A done-only change is stored quiet, is not typed while `hasClaimPath` is true, keeps its flag, and `Claim` takes it.
   - Each quiet kind is held. An add, a reopen and a change to active are typed.
   - A quiet row is typed when `hasClaimPath` is false, and when the path goes away between passes.
   - A text note is quiet only when the caller set `SteerNote.Quiet`, and carries the quiet row in front of it.
   - A quiet row goes along with a later wake batch in one typed text.
   - A peer note behind a quiet row is typed alone. The quiet row stays.
   - `Server.hasClaimPath`: true for `claude`; false for `grok`, `pi`, `codex`, `opencode`, `qwen`, no agent, an unknown session, and steer hooks off.
   - `SetSteerHooks(false)` types a held quiet row for a Claude session. Grok and Pi sessions get the quiet row typed.
   - sqlite: `Quiet` survives a round trip. A row without the column value reads as not quiet.
3. `internal/agenthook/steer_prompt_acceptance_test.go`: `steerPromptVendors` is `[claude]`; Claude gets one UserPromptSubmit steer group beside PostToolUse, and a second install adds no group; Codex and Grok get no UserPromptSubmit group; off removes both steer groups and keeps user groups; `SteerHookOutput` names the event it gets, for UserPromptSubmit and PostToolUse.

P2 also needs a live check on this host: a Claude session gets a held quiet note as context of a typed prompt, also on the first prompt of a new session.

## Out of scope

- Claim paths for Pi, Grok and OpenCode. The Pi plugin claims on the flag while the agent is idle and starts a turn; revisit with `deliverAs: "nextTurn"`.
- Pushing notes into Claude's own task list. Claude Code has no external write API for it.
- A to-do change that lands just after a prompt misses UserPromptSubmit. It waits for the next PostToolUse (decision 11, accepted).
