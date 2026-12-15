# CHILD-CARE: finished and stalled children

Design rev 3, approved by the operator 2026-12-05: https://aiman.fyi/a/chp62dpie7yyhseemvvq/

aiman sorts every child session into one verdict each minute. It ends a child by itself only on a certain signal. A guessed finish gets a `finished?` badge that the operator clears with `X`, and one part in the coordinator's children note naming `aiman session terminate <name>`. The coordinator gets one note per pass for children that are newly blocked, stalled, guessed finished or refused.

## Piece A: classify and pass (`internal/coordinator/children.go`, `track.go`)

### Types

```go
type Verdict string

const (
	VerdictWorking       Verdict = "working"
	VerdictBlocked       Verdict = "blocked"
	VerdictStalled       Verdict = "stalled"
	VerdictFinishedGuess Verdict = "finished_guess"
	VerdictFinished      Verdict = "finished"
)

// Reason classes. Working has no reason.
const (
	ReasonOrphanHelper = "orphan_helper"     // finished
	ReasonLanded       = "landed"            // finished
	ReasonClosedByHand = "closed_by_hand"    // finished_guess
	ReasonMergedPR     = "merged_pr"         // finished_guess
	ReasonEndedReport  = "ended_with_report" // finished_guess
	ReasonReportIdle   = "report_idle"       // finished_guess
	ReasonQuestion     = "question"          // blocked
	ReasonDeadNoReport = "dead_no_report"    // stalled
	ReasonIdleNoReport = "idle_no_report"    // stalled
	ReasonSilent       = "silent"            // stalled
)

type ChildVerdict struct {
	Verdict Verdict   `json:"verdict"`
	Reason  string    `json:"reason,omitempty"`
	Since   time.Time `json:"since,omitempty"`
}

type CareConfig struct {
	Auto          bool
	BlockedAfter  time.Duration // default 5m
	StalledAfter  time.Duration // default 15m
	SilentAfter   time.Duration // default 45m
	FinishedAfter time.Duration // default 10m
}

func DefaultCareConfig() CareConfig // Auto true and the defaults above

// ChildFacts is what Classify reads. The tracker sets Child, ParentGone and
// Item; serve's Probe sets the rest.
type ChildFacts struct {
	Child      domain.Session
	ParentGone bool             // Child.ParentID names no stored session
	Item       *domain.TodoItem // the parent's item whose Ref is child:<id>; nil when none
	State      domain.AgentState // last sampled state
	StateSince time.Time         // when the child entered State
	TurnOpen   bool              // agenthook.TurnOpen
	LastOutput time.Time         // holder's last output; zero is unknown
	Question   bool              // the last turn ends in a question
	Report     bool              // .aiman_report.md passes ValidateReport
	MergedPR   bool              // the child's branch has a merged PR
	CIRunning  bool              // a local CI run is queued or running
	Alive      bool              // the terminal holder runs
}

func Classify(f ChildFacts, cfg CareConfig, now time.Time) ChildVerdict
```

`ended` below means `Child.AgentEnded`, `State == AgentStateExited` or `!Alive`. Classify takes the first rule that holds:

| # | Rule | Verdict | Reason | Since |
|---|---|---|---|---|
| 1 | Role `consult` and `ParentGone` | finished | orphan_helper | zero |
| 2 | Any other hidden role | working | | zero |
| 3 | Item done, `UpdatedBy` aiman | finished | landed | `Item.UpdatedAt` |
| 4 | `Question`, state idle, not `TurnOpen`, idle for `BlockedAfter` | blocked | question | `StateSince` |
| 5 | Item done or dropped by anyone else | finished_guess | closed_by_hand | `Item.UpdatedAt` |
| 6 | No item and `MergedPR` | finished_guess | merged_pr | zero |
| 7 | `Report` and ended | finished_guess | ended_with_report | `StateSince` |
| 8 | `Report`, state idle, idle for `FinishedAfter` | finished_guess | report_idle | `StateSince` |
| 9 | ended and no `Report` | stalled | dead_no_report | `StateSince` |
| 10 | `CIRunning` or state `waiting_background` | working | | zero |
| 11 | state idle, not `TurnOpen`, no `Report`, idle for `StalledAfter` | stalled | idle_no_report | `StateSince` |
| 12 | state working, `LastOutput` set and older than `SilentAfter` | stalled | silent | `LastOutput` |
| 13 | otherwise | working | | zero |

`waiting_input` (a menu) is `working`: the operator's existing `waiting_input` notification covers it.

### Tracker

New fields:

```go
	Care     func() CareConfig // nil is DefaultCareConfig()
	// Probe fills the runtime facts of one child. An error skips the child this pass.
	Probe    func(ctx context.Context, child domain.Session) (ChildFacts, error)
	// Sample takes a fresh state sample just before a terminate. nil never terminates.
	Sample   func(ctx context.Context, child domain.Session) (domain.AgentState, error)
	// OnVerdicts gets every child's verdict, keyed by child id, after each pass.
	OnVerdicts func(map[string]ChildVerdict)
	// LastSent reads the last class sent for a child from the parent's ledger
	// (child.verdict). nil, or "", is none. Read once per child per serve run.
	LastSent func(ctx context.Context, parentID, childID string) Verdict
```

`const ChildInterval = time.Minute`, `const FinishRetry = 10 * time.Minute`.

`func (t *Tracker) RunChildCare(ctx context.Context, interval time.Duration)` calls `ChildPass` now and then every interval.

`func (t *Tracker) ChildPass(ctx context.Context)`:

1. Lists sessions. A child is a session with a `ParentID` that is visible or has role `consult`.
2. Per child: finds the parent's linking item (the newest by `UpdatedAt` when more than one), calls `Probe`, sets `Child`, `ParentGone` and `Item`, and calls `Classify` with `Care()` and `Now()`.
3. `finished` with `Care().Auto`:
   - `orphan_helper`: `Retire(child)`; no sample is needed. `keep_landed_children` does not apply.
   - `landed`: only when `Finish` is set. `Sample` must answer `idle` or `exited` (or the child's `AgentEnded`); any other answer, or an error, waits for the next pass. A refusal is retried no sooner than `FinishRetry` after it. A success records `child.finished` `{child, reason}` on the parent's ledger.
4. Never terminates `finished_guess`; it names the child once per class in the children note (`<name> finished? (<reason> <age>): terminate it with aiman session terminate <name> when its work is merged`).
5. Notes, one per parent per pass: `[aiman] children: <part>; <part>. Run aiman session children for all.` A part is
   - `<name> blocked (question <age>)`,
   - `<name> stalled (<phrase> <age>)` with phrases `idle, no report`, `no output`, `agent ended, no report`,
   - `<name> finished, terminate refused: <error>` for a refusal, once per child per error text.

   `<age>` is `now - Since` as `6m` under an hour, else `1h5m`. A blocked or stalled child goes in only when its last sent class differs. Sending records `child.verdict` `{child, verdict, reason}` on the parent's ledger. A `working` verdict after a sent class records `child.verdict` with `working` and clears it, so the class can fire again. Guesses and orphan helpers are never in a note. A parent that is gone gets no note.
6. Calls `OnVerdicts` with every child's verdict.

`trackChild`'s `finish` adds `reason: landed` to `child.finished`.

## Piece B: serve and CLI

Owns `internal/server/handlers_children.go` (new), `server.go` (dispatch), `handlers_session.go`, `handlers_events.go`, `handlers_lifecycle.go` and the forget path, `internal/infra/config/coordinator.go`, `cmd/aiman/serve.go`, `cmd/aiman/session_children_cmd.go` (new), `cmd/aiman/rpc_cmd.go`, `internal/gateway/allowlist.go`, `api/openapi.yaml`.

### Config

```go
type ChildCareConfig struct {
	Auto          *bool  `yaml:"auto,omitempty"`           // nil is on
	BlockedAfter  string `yaml:"blocked_after,omitempty"`  // Go duration; unset or bad keeps 5m
	StalledAfter  string `yaml:"stalled_after,omitempty"`  // 15m
	SilentAfter   string `yaml:"silent_after,omitempty"`   // 45m
	FinishedAfter string `yaml:"finished_after,omitempty"` // 10m
}

type ChildCareValues struct {
	Auto                                                   bool
	BlockedAfter, StalledAfter, SilentAfter, FinishedAfter time.Duration
}

func (c ChildCareConfig) Resolve() ChildCareValues
```

`CoordinatorConfig.ChildCare ChildCareConfig` (`yaml:"child_care,omitempty"`). `MarshalServeConfig` pushes it with the rest of `coordinator`. `keep_landed_children: true` keeps `Tracker.Finish` nil, so landed children stay; orphan consults still go.

### Server

- `func (s *Server) SetChildVerdicts(map[string]coordinator.ChildVerdict)` stores a copy. Serve wires it as `Tracker.OnVerdicts`.
- `SessionInfo.Child *coordinator.ChildVerdict` (`json:"child,omitempty"`): set for a session with a `ParentID`; a child with no verdict yet has none. `session.list`, `session.get`, `session_created` and `session_activity` carry it.
- `collectRepoCreatedEventsWith(sessions, announced, verdicts)` is `collectRepoCreatedEvents` with verdicts: a verdict change announces `session_created` again. `collectRepoCreatedEvents` calls it with the stored verdicts.
- Serve wires `Probe` (sampled state and its start from `sessionStates`, `agenthook.TurnOpen`, the holder's `activity.json` `last_output`, `pane.AsksQuestion` on the last capture, `ValidateReport` of the child's `.aiman_report.md`, `GHPR` merged for a child with no open linking item (cached 10 minutes per child), the CI runner's queued or running record, holder running), `Sample` (a fresh `sampleState`), `LastSent` (the newest `child.verdict` row for the child on the parent's ledger), `Care` (from `coordinator.child_care`), and runs `RunChildCare(ctx, coordinator.ChildInterval)`.
- `session.children {session?}` answers `{"type":"children","children":[{id,name,role,state,verdict,reason,since,last_output,report,pr,todo}]}` for every descendant (recursively) of the target. The target is `session` (id or name). With no `session`, a session caller gets its own descendants and the operator gets every session that has a `ParentID`. A session caller naming a session outside its own tree (itself and its descendants) gets `session_scope`. A child with no verdict reads `working`. `todo` is the parent's linking item id; `pr` is a merged PR's state when known.
- `session.forget` and a `session.terminate` retire the target's consults (`RetireConsult`) before `dropSession`, as do review abandon paths.
- `session.children` is a device read method (`internal/gateway/allowlist.go`), on `aiman rpc`'s allowlist (`rpcMethods`) and in `api/openapi.yaml`.

### CLI

`aiman session children [--session NAME] [--json]`. `--json` prints the reply. Text is `formatSessionChildren(w io.Writer, raw []byte, now time.Time) error`: one line per child, fields `<name> <verdict> [<reason>] [<age>]` separated by two spaces, with `<age>` as `now - since` in the piece A format and left out when `since` is zero.

## Piece C: TUI

Owns `internal/ui/children_care.go` (new), `session_events.go`, `a1_rows.go`, `terminate_workspace.go`, and the sessions-list key handler for `X`.

- `Model.childCare map[string]coordinator.ChildVerdict`, set from `SessionInfo.Child` on `session_created` and `session_activity`.
- `func childCareBadge(v coordinator.Verdict) string`: `finished?` for `finished_guess`, `stalled`, `blocked`; empty for anything else. A child row shows it.
- `func finishedGuessLeaves(sessions []domain.Session, care map[string]coordinator.ChildVerdict) []domain.Session`: every `finished_guess` session whose descendants are all `finished_guess` too, ordered so a child comes before its parent. A guess with any other descendant is left out.
- `X` on the sessions list sets `Model.finishedGuessConfirm` to those leaves and shows a confirm that lists their names. With none, nothing opens. `enter` runs `startBackgroundTerminate` for each in order; `esc` clears it. Each of these teardowns uses serve's `session.terminate` with `keep_children: true` (the workspace teardown steps, `terminateViaServe` true for them), so `runTerminateStep(workspaceServeStep, s, false)` calls serve.
- `x` in the to-do panel is unchanged.

## Piece D: skill and AGENTS.md

- The skill's coordinator text says to run `aiman session children` on an `[aiman] children:` note and before reporting a piece done.
- AGENTS.md documents the contract above.
