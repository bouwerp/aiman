# feed-stats: measure whether the intelligence feed is useful

Design (approved rev 5): https://aiman.fyi/a/tfj5v6dzecwa4du7noca/. Builds on `docs/specs/intel-feed.md`.

"Useful" is three numbers per period (Decision 1): what the condenser costs, the share of pushes that sessions act on (`opened` only), and how often agents read `.aiman_intel.md` (secondary). The operator does nothing new: the numbers sit in the `F` page Sources rows and header, and the push loop uses them itself (Decision 14). There are no operator read counters (Decision 13) and no ratings (answer to Q1).

Pieces: P1 condenser cost (§2), P2 push notes, outcomes and intel reads (§3-§5), P4 stats in Sources and auto-quiet (§6-§7). P1 and P2 run at the same time; P4 follows both.

## 1. Rules for every piece

1. No record stores transcript text, agent stdout or event text beyond what already exists. Evidence is a tool name, `process`, or a fact the note itself carried.
2. Counters live in serve's sqlite (`aiman.db`); `feed.db` stays the collector's.
3. Ledger rows never hold the note text.

## 2. P1 condenser cost

### 2.1 Job output format (`internal/agentjob`)

```go
// Output formats of a job's stdout.
const (
	OutputText = ""     // the agent's plain reply (image review)
	OutputJSON = "json" // the agent's JSON envelope (feed)
)

type Job struct { ...; Output string } // new field
type Launch struct { ...; Output string } // new field; Run copies Job.Output into Launch.Output

// EntrypointOutput is Entrypoint with an output format. Entrypoint stays
// EntrypointOutput(agent, model, cred, OutputText).
func EntrypointOutput(agent, model string, cred Credential, output string) ([]string, []string, error)
```

- Claude with `OutputJSON` runs `--output-format json` in place of `--output-format text`; every other flag stays.
- Codex with `OutputJSON` adds `--json` before the final `-`.
- `OutputText` argv is byte for byte today's for both agents (image review is unchanged).
- An unknown output value is an error from `Prepare` and `EntrypointOutput`.

### 2.2 Parsing the envelope (`internal/feed/jobusage.go`)

```go
// JobUsage is what one or more agent calls of a batch spent.
type JobUsage struct {
	Calls       int
	TokensIn    int64   // uncached input
	TokensOut   int64   // output, reasoning included
	TokensCache int64   // cache read plus cache write
	CostUSD     float64
	Duration    time.Duration
}

// Add returns the field-wise sum.
func (u JobUsage) Add(o JobUsage) JobUsage

// ParseJobOutput unwraps the agent's reply text from its JSON envelope and
// reads its usage. prices nil is usage.DefaultPrices().
func ParseJobOutput(agent, model, stdout string, prices usage.PriceTable) (reply string, u JobUsage, err error)
```

- **Claude**: stdout's last top-level JSON object with `"type":"result"`. `reply` is `result`. `TokensIn` is `usage.input_tokens`, `TokensOut` `usage.output_tokens`, `TokensCache` `usage.cache_read_input_tokens + usage.cache_creation_input_tokens`, `CostUSD` `total_cost_usd`. `is_error: true`, or a missing or non-string `result`, is an error.
- **Codex**: stdout is JSONL. `reply` is the `text` of the last `{"type":"item.completed","item":{"type":"agent_message",...}}`. Each `{"type":"turn.completed","usage":{...}}` adds `input_tokens - cached_input_tokens` to `TokensIn`, `cached_input_tokens` to `TokensCache` and `output_tokens` to `TokensOut`. `CostUSD` is `prices.Lookup(model)`'s `Cost` with `Input`, `Output` and `CacheRead` set, only when the price is `Confirmed`; else 0 with the tokens kept. No agent message is an error.
- **No envelope** (stdout holds neither shape): `reply` is stdout unchanged and usage is zero. This keeps a plain-text agent working; the reply then goes through `ParseReply` as today.
- `Calls` is 1 for every parse, error or not, once the agent ran. Errors never quote stdout: they name what is missing (`the claude envelope has no result`).
- The reply text, never the envelope, goes to `ParseReply`. An envelope whose `result` holds no reply object is the same unreadable reply as today (one more run).

### 2.3 Batch cost (`internal/feed`, `internal/domain/feed.go`, `internal/infra/sqlite/repository_feed.go`)

`domain.FeedBatch` gains:

```go
Calls       int     `json:"calls,omitempty"`
TokensIn    int64   `json:"tokens_in,omitempty"`
TokensOut   int64   `json:"tokens_out,omitempty"`
TokensCache int64   `json:"tokens_cache,omitempty"`
CostUSD     float64 `json:"cost_usd,omitempty"`
DurationMS  int64   `json:"duration_ms,omitempty"`
```

- `feed_batches` gains the columns `calls INTEGER`, `tokens_in INTEGER`, `tokens_out INTEGER`, `tokens_cache INTEGER`, `cost_usd REAL`, `duration_ms INTEGER`, all `NOT NULL DEFAULT 0`, added to an older database with `ALTER TABLE`. `UpdateFeedBatch`, `GetFeedBatch`, `ListFeedBatches` and `RunningFeedBatches` read and write them.
- `runBatch` sets `Job.Output = agentjob.OutputJSON`, parses each run with `ParseJobOutput` and sums every run of the batch (the retry included) into the batch. `DurationMS` is the sum of `JobResult.Duration`. A failed batch keeps what its runs spent.
- `ManagerOptions.Prices usage.PriceTable` (nil is `usage.DefaultPrices()`).
- `feed.batches` and `aiman feed batches --json` carry the new fields through `domain.FeedBatch`.

## 3. P2 push notes

### 3.1 Steering (`internal/server/steer.go`, `internal/domain/steer.go`)

```go
// domain
const SteerKindFeed = "feed"
type SteerRecord struct { ...; Kind string } // "" for every other note

// server
type Steerer interface {
	...
	// EnqueueFeed persists a feed note at once as its own record and returns its id.
	EnqueueFeed(n SteerNote) (int64, error)
}
```

- `EnqueueFeed` needs `SessionID`, author `aiman` and non-empty text. It writes one `steer_notes` row with `kind = 'feed'` at once, outside the coalescing window, and never joins it with other text. `steer_notes` gains `kind TEXT NOT NULL DEFAULT ''`; `AddSteerNote` writes it and `ListUndeliveredSteerNotes` reads it, so a restart keeps the kind.
- `nextBatch` types a feed note alone, as a peer note: a feed note at the head is a batch of one, and a run of other notes stops before it.
- `steer.claim` never leases a feed note (as peer notes), so a feed note is always typed at a prompt, in its own turn.
- `Delivered(id)` answers for feed notes as for peer notes.
- `Forget` drops feed notes with the rest.

### 3.2 Push rules and facts (`internal/feedpush`)

```go
type Hit struct { SessionID string; Event domain.FeedEvent; Rule string } // Rule is new

// RuleOf names the match rule an event hit: its kind, except every pushed
// stack.* kind is "stack.failed".
func RuleOf(ev domain.FeedEvent) string

// NoteFacts are the facts new in a note: each event id in decimal, then each
// event's new value (deduplicated, order kept).
func NoteFacts(events []domain.FeedEvent) []string

// Pushed is what one sent note carried.
type Pushed struct {
	Note   int64
	Events []int64
	Subs   []string // distinct, sorted
	Rules  []string // distinct, sorted
	Topics []string // the events' entity topics (domain.FeedTopic), distinct, sorted
	Facts  []string
}
```

- `Match` sets `Hit.Rule = RuleOf(ev)`.
- New values for `NoteFacts`: `issue.status` and `alarm.*` take the title's text after its last `→`, trimmed; `issue.assignee` the text after `assigned to `; `pr.review.approved` is `approved`, `pr.review.changes_requested` `changes requested`, `pr.merged` `merged`, `pr.closed` `closed`; `stack.<STATUS>` is `<STATUS>`. A value shorter than 3 runes is left out. Entity values (issue key, PR, repo) are never facts.
- `Pusher` gains `Deliver func(ctx, sessionID, text string) (int64, error)` and `RecordPush func(ctx, sessionID string, p Pushed) error`. When `Deliver` is set, `Step` sends through it (else `Send`, as today); when `RecordPush` is set, `Step` calls it with the note id and the note's shown events (else `Record`).

### 3.3 Server wiring (`internal/server/feed_push.go`)

- `FeedPusher` sets `Deliver` to `steer.EnqueueFeed` with author `aiman`, and `RecordPush` to `FeedPushRecordNote`.
- `func (s *Server) FeedPushRecordNote(ctx context.Context, sessionID string, p feedpush.Pushed) error` writes `feed.pushed {events, count, note, subs, rules, topics}` on the session's ledger and stores one `domain.FeedPushNote` (§3.4). `FeedPushRecord` stays for older callers.

### 3.4 Push notes table (`internal/infra/sqlite/repository_feed_push.go`, `internal/domain/feed.go`)

```go
type FeedPushNote struct {
	Note        int64     `json:"note"` // the steer_notes id
	SessionID   string    `json:"session_id"`
	PushedAt    time.Time `json:"pushed_at"`
	DeliveredAt time.Time `json:"delivered_at,omitzero"` // read from steer_notes
	Events      []int64   `json:"events"`
	Subs        []string  `json:"subs"`
	Rules       []string  `json:"rules"`
	Topics      []string  `json:"topics"`
	Facts       []string  `json:"facts"`
	Outcome     string    `json:"outcome,omitempty"` // "" while undecided
	Evidence    string    `json:"evidence,omitempty"`
	DecidedAt   time.Time `json:"decided_at,omitzero"`
}

func (r *Repository) AddFeedPushNote(ctx context.Context, n domain.FeedPushNote) error
// PendingFeedPushNotes lists notes with no outcome, oldest first, DeliveredAt
// joined from steer_notes.delivered_at (zero while queued or when the row is gone).
func (r *Repository) PendingFeedPushNotes(ctx context.Context) ([]domain.FeedPushNote, error)
func (r *Repository) SetFeedPushOutcome(ctx context.Context, note int64, outcome, evidence string, at time.Time) error
// ListFeedPushNotes lists notes pushed at or after since, oldest first.
func (r *Repository) ListFeedPushNotes(ctx context.Context, since time.Time) ([]domain.FeedPushNote, error)
// PruneFeedPushNotes deletes notes pushed before before.
func (r *Repository) PruneFeedPushNotes(ctx context.Context, before time.Time) error
```

Table `feed_push_notes(note INTEGER PRIMARY KEY, session_id TEXT, pushed_at INTEGER, events TEXT, subs TEXT, rules TEXT, topics TEXT, facts TEXT, outcome TEXT NOT NULL DEFAULT '', evidence TEXT NOT NULL DEFAULT '', decided_at INTEGER NOT NULL DEFAULT 0)`, lists as JSON, times in unix ms as the other feed tables. Serve prunes rows older than `feed.retention` (default 30d) hourly with `PruneFeedPushNotes`.

## 4. P2 outcomes

### 4.1 The rule (`internal/feedpush/outcome.go`)

```go
const (
	OutcomeOpened      = "opened"
	OutcomeReferenced  = "referenced"
	OutcomeIgnored     = "ignored"
	OutcomeUndelivered = "undelivered"
	OutcomeUnknown     = "unknown"
)

// OutcomeWindow is the longest a delivered note's turn is read.
const OutcomeWindow = 15 * time.Minute

type OutcomeInput struct {
	Note   domain.FeedPushNote // DeliveredAt is set
	Source string              // transcript.SourceTranscript or transcript.SourcePane
	Items  []transcript.Item   // the session's items; Classify picks the window
	IdleAt time.Time           // the first idle report after DeliveredAt; zero when none yet
	Now    time.Time
}

type OutcomeResult struct {
	Outcome  string // "" while undecided
	Evidence string
}

func Classify(in OutcomeInput) OutcomeResult
```

The window starts at `DeliveredAt` and ends at `IdleAt` when set, else at `DeliveredAt + OutcomeWindow`. First match wins:

| Outcome | Rule | Evidence |
|---|---|---|
| `unknown` | `Source` is `pane` | `pane` |
| `opened` | an item in the window, not `KindUser`, that runs `aiman feed show` or `aiman feed event` (or names `feed.event`) and names a pushed event id as a whole number: `KindToolCall` `ToolCall.Input` or `ToolCall.Summary` (Claude Bash input, Pi tool input or summary), `KindProcess` `Process.Command` (Codex) | the tool name, or `process` |
| `referenced` | the window has ended and a `KindAssistant` item in it names a fact of `Note.Facts`: an id as a whole number, a value as a whole phrase ignoring case | the matched fact |
| `ignored` | the window has ended with neither | empty |
| `""` | the window is still open | |

- `opened` is decided as soon as it is seen. Everything else waits for the window's end.
- Items before `DeliveredAt` or after the window's end are never read. `KindUser` items are never read (the typed note itself is one).
- Evidence never holds transcript text.

### 4.2 The pass (`internal/server/feed_outcome.go`)

```go
// FeedOutcomeEvery is how often RunFeedOutcomes runs a pass.
const FeedOutcomeEvery = time.Minute

func (s *Server) RunFeedOutcomes(ctx context.Context)
// FeedOutcomePass decides every pending note it can and records intel reads (§5).
func (s *Server) FeedOutcomePass(ctx context.Context, now time.Time) error
```

For each `PendingFeedPushNotes` row:

1. No stored session row (forgotten or terminated), or a row whose `AgentEnded` is set, while `DeliveredAt` is zero: `undelivered`. An undelivered note is never decided while its session lives and its agent has not ended.
2. `DeliveredAt` zero otherwise: skip.
3. The session's transcript through `s.transcripts.Open(sess, "")` and the newest page (`Page(nil, 200)`); `transcript.ErrNoTranscript`, no source set, or a page with `Source == pane`: `unknown`.
4. `IdleAt` is the session's `HookStateAt` when `HookState` is `idle` and `HookStateAt` is after `DeliveredAt`.
5. `feedpush.Classify`; a decided outcome is stored with `SetFeedPushOutcome` and recorded as `feed.push_outcome {note, outcome, evidence}` on the session's ledger (on no ledger when the row is gone: then only the table).

Serve starts `RunFeedOutcomes` beside `RunFeedPush` (`cmd/aiman/feed_serve.go`) only while push is on.

The acted-on rate is `opened / (opened + referenced + ignored)`; `undelivered` and `unknown` stay out of it.

## 5. P2 intel reads

```go
// internal/feedpush/intel.go
type IntelRead struct {
	At   time.Time
	Tool string // the tool name, or "process"
}

// IntelReads are the items that read workdir's .aiman_intel.md: a tool call
// whose Input or Summary, or a process whose Command, names
// <workdir>/.aiman_intel.md, or .aiman_intel.md with no directory before it.
// KindUser items never count.
func IntelReads(items []transcript.Item, workdir string) []IntelRead
```

- `FeedOutcomePass` also reads every stored, visible session whose agent has not ended and whose `WorkingDirectory` holds `.aiman_intel.md`. The file's version is its mtime (`os.Stat`). A read counts for the version whose mtime is at or before the read's time.
- One `feed.intel_read {file, version, tool}` row per session and version (`file` the absolute path, `version` the mtime as `mtime.UTC().Format(time.RFC3339Nano)`, `tool` of the first read of that version), however many reads; the pass reads the session's ledger for the last row so a serve restart does not count a version twice.
- Serve's own render of the file (`WriteIntelFile` running `aiman feed intel`) is not an agent item and never counts (Decision 10).

## 6. P4 stats

### 6.1 Computation (`internal/server/handlers_feed_stats.go`)

```go
type FeedStats struct {
	CostUSD    float64  `json:"cost_usd"`
	Batches    int      `json:"batches"`
	Pushes     int      `json:"pushes"`
	Opened     int      `json:"opened"`
	Referenced int      `json:"referenced"`
	Ignored    int      `json:"ignored"`
	Pending    int      `json:"pending"`  // no outcome yet
	Excluded   int      `json:"excluded"` // undelivered plus unknown
	ActedRate  *float64 `json:"acted_rate"` // opened / (opened+referenced+ignored); null when that is 0
	Quiet      []string `json:"quiet,omitempty"` // rules quiet now (§7), per subscription only
}
```

- **Cost per subscription**: each batch started in the period splits its `CostUSD` evenly over its `EventIDs`; an event's share goes to its subscription (`Sub`, read through `FeedDeps.Events.ByIDs`). A digest id (negative) goes to the subscription of its first member; a share whose event is gone goes to no subscription (totals only).
- **Pushes per subscription**: a note counts once for each subscription in its `Subs`.
- The period is the last `days` days by serve's clock.

### 6.2 Surfaces

- `feed.sources` rows gain `stats_7d` (`FeedStats` for the last 7 days of that subscription).
- `feed.status` gains `stats_7d`: the totals, plus `intel_reads` (count of `feed.intel_read` rows in 7 days over every session) and `cost_per_acted` (`cost_usd / opened`, null when opened is 0).
- `feed.stats {days?}` (default 7, 1-90, else `invalid_params`) answers `{"type":"feed_stats","days":n,"since":t,"total":FeedStats+intel_reads+cost_per_acted,"subs":[{"id",...FeedStats}]}`. It is a device read on the gateway, on `aiman rpc`'s allowlist and in `api/openapi.yaml`.
- `aiman feed stats [--days N] [--json]` prints it (for agents and checks).
- TUI: the Sources tab (`internal/ui/feed_page.go`) shows two more columns per row, `$ 7d` (cost, two decimals) and `acted` (`opened/rated`, `-` when nothing is rated); the `F` page header shows one line `7d: $<cost> · <opened>/<rated> acted · <reads> intel reads`. No new tab.

## 7. P4 auto-quiet (`internal/feedpush/quiet.go`)

```go
const (
	QuietMinRated = 10
	QuietWindow   = 14 * 24 * time.Hour
)

// RuleOutcome is one decided push for one (subscription, rule).
type RuleOutcome struct {
	Sub, Rule string
	At        time.Time // pushed at
	Outcome   string
}

type Pusher struct {
	...
	// Outcomes lists decided pushes since a time; nil turns quiet off.
	Outcomes func(ctx context.Context, since time.Time) ([]RuleOutcome, error)
	// OnQuiet runs once when a rule goes quiet, with the rated pushes counted.
	OnQuiet func(ctx context.Context, sub, rule string, rated int)
}

// Quiet lists "sub|rule" keys quiet now, sorted.
func (p *Pusher) Quiet() []string
// Unquiet ends every quiet rule of sub and resets its count.
func (p *Pusher) Unquiet(sub string) error
```

- At the start of each `Step` (when `Outcomes` is set) the pusher reads outcomes since `now - QuietWindow`. Per (sub, rule) it counts rated pushes (`opened`, `referenced`, `ignored`) pushed after the key's reset time. With `rated >= QuietMinRated` and no `opened`, the key goes quiet (`quiet[key] = now`) and `OnQuiet` runs once.
- A hit whose (`Event.Sub`, `Rule`) is quiet is dropped before it joins pending. A note mixing quiet and live rules sends only the live ones.
- A quiet key ends `QuietWindow` after it began, and its reset time becomes that end. `Unquiet(sub)` ends every key of sub now and sets their reset time to now.
- `push.json` keeps `quiet` and `reset` maps (`"sub|rule"` to RFC 3339) beside `high_water` and `last_sent`, so a restart keeps them.
- Serve wires `Outcomes` from `ListFeedPushNotes` (one `RuleOutcome` per decided note per (sub, rule) pair in it) and `OnQuiet` to `feed.push_quiet {sub, rule, pushes}` on `domain.FeedLedger`. Serve keeps its pusher (`Server.FeedPusher` stores it), and `feed.source_set` with `push: true` calls `Unquiet(id)`.
- Thresholds are fixed (answer to Q2): 10 rated pushes, none opened, 14 days.

## 8. Tests per piece

Acceptance files carry `//go:build acceptance_fs<N>`; children never edit them. Every piece also keeps `TMPDIR=/tmp make ci` green. `make ci` runs `gofmt -s -w .`, which rewrites the build line of `cmd/aiman/google_acceptance_test.go`; restore it before a commit.

### P1

- Files: `internal/agentjob/output_acceptance_test.go`, `internal/feed/jobusage_acceptance_test.go`, `internal/infra/sqlite/feed_cost_acceptance_test.go`.
- `go test -tags acceptance_fs1 ./internal/agentjob ./internal/feed ./internal/infra/sqlite -run 'TestFeedJobUsage|TestBatchCost'`
- May update: `internal/feed/manager_test.go`, `internal/feed/condense_acceptance_test.go` and `internal/feed/manager_acceptance_test.go` only where their fake `RunJob` must accept `Job.Output`; no assertion may be weakened.

### P2

- Files: `internal/server/feed_stats_push_acceptance_test.go`, `internal/feedpush/outcome_acceptance_test.go`, `internal/infra/sqlite/feed_push_notes_acceptance_test.go`.
- `go test -tags acceptance_fs2 ./internal/server ./internal/feedpush ./internal/infra/sqlite -run 'TestPushNoteID|TestPushOutcome|TestIntelRead'`
- May update: `internal/server/steer_test.go`, `steer_delivery_test.go` and `steer_claim_acceptance_test.go` where a fake store or target must carry `Kind`; `internal/server/feed_push_acceptance_test.go` and `internal/feedpush/push_acceptance_test.go` stay untouched (the old `Send` and `Record` remain).

### P4

- Files: `internal/feedpush/quiet_acceptance_test.go`, `internal/server/feed_stats_acceptance_test.go`.
- `go test -tags acceptance_fs4 ./internal/feedpush ./internal/server -run 'TestFeedStats|TestPushQuiet'`, then `go test ./internal/server ./internal/gateway ./cmd/aiman -run 'TestOpenAPI|TestAllowlist|TestRPCMethods'`.
- May update: `internal/server/feed_browse_acceptance_test.go` only to read new row fields; `internal/gateway/allowlist_test.go` and the `aiman rpc` allowlist test for `feed.stats`.

At merge the coordinator removes the build tags so `make ci` runs every acceptance test.

## Settled while writing the tests

- The design's `feed.pushed` payload adds `rules` beside `note`, `topics` and `subs`: auto-quiet keys on (subscription, rule).
- P2 keeps a `feed_push_notes` table, not only ledger rows: the outcome pass needs a work list that survives a restart, and P4 reads one table instead of every session's ledger.
- A note with no envelope from the agent (plain text) is parsed as today with zero usage, so a host whose agent ignores the JSON flag still condenses.
- `steer.claim` never leases a feed note, so a feed note always gets its own turn.
- An undelivered note is decided only when its row is gone or its agent ended (Decision 11 named "ended or forgotten").
- Batch cost per subscription is split evenly over the batch's events.
- Intel file versions are the file's mtime, read by serve on the host.
