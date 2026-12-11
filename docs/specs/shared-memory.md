# shared-memory: spec

> **Retired.** memory-notes P5 removed the Hindsight engine, the broker, the `memory.*` RPCs (except the `aiman memory hook` and `aiman memory eval` commands) and the memory-candidate jobs. Shared memory is now notes: see `docs/specs/memory-notes.md`. Serve retires an old engine once at start (`remotesvc.RetireMemoryEngine`, memory-notes section 19). This file is kept as history and no longer describes the code.

The approved design is "shared-memory: One memory for every agent, built on Hindsight" (rev 3, a copy is `.aiman_design_memory.md` in the coordinator's worktree). This file is the contract for the six pieces M1 to M6. Each piece builds exactly what its section says. When a piece needs a change here, it escalates to the coordinator. It does not change this file.

Operator answers (design decision 14):

- Q1: the engine's LLM is Claude Haiku (`claude-haiku-5-5`) through Pi's Anthropic API key (`internal/sharedkeys`).
- Q2: the engine runs in Docker. Every image is pinned by digest.
- Q3: the TUI gate stays for handover memory candidates only. Turn-end retain has no gate.

Style: short sentences, imperative for rules. "Must" is a hard rule. A rule with no test is still a rule.

## 1. Summary

1. Hindsight runs on the host as a Docker compose project, `aiman-memory`, under the user unit `aiman-memory.service`.
2. serve is the only Hindsight client. Agents never get the API key, the port or an MCP server.
3. One bank per repository (`repo:<owner>__<name>`) and one bank `host`. Groups and issues are tags. The broker sets every filter.
4. A visible session retains its normalised, redacted transcript delta at turn end, at most once per `memory.retain_every`, plus at each PreCompact, handover and end. A daily token cap holds the queue.
5. A session gets recalled memory at SessionStart and after each compact, never on each prompt.
6. Agents keep `aiman context find|put|pack`. serve answers from Hindsight when the engine is up, else from the contextstore files.

## 2. Terms

| Term | Meaning |
|---|---|
| engine | the Hindsight API, its worker and Postgres, in the compose project |
| broker | `internal/memory` in serve (M2): scope, normalisation, queue, budget, ledger |
| bank | a Hindsight memory bank. Ids: `repo:<owner>__<name>` (slug lower case, 4.1) and `host` |
| visible session | a session whose role is not hidden (`domain.SessionRole.Hidden()` is false) and is not a fixer |
| hidden helper | a session with role consult, handover, reviewer, overview or fixer |
| key | the engine's tenant API key. Only serve and `aiman memory engine run` read it |

## 3. M1: engine

M1 owns `internal/memory/engine/`, `internal/infra/remotesvc/memory.go`, `cmd/aiman/memory_engine.go`, plus the small additions listed in 3.7 to 3.10. M1 builds no broker, no RPC other than the daemon rows, and no hook.

### 3.1 Images

Use the upstream images directly, pinned by index digest. Never use a tag alone. Never use `images.hindsight.ai` (it is a `hindsight.ai` name; serve must never name a `hindsight.ai` host).

```go
const (
    // Hindsight API 1.3.2, full variant (local embedder and reranker, so no
    // external embedding provider). Index digest, all platforms.
    HindsightImage = "ghcr.io/vectorize-io/hindsight-api:1.3.2@sha256:d0b69080da1ac67179a7646803ffa5a35b6d88a160c4b01cb33104fe4a1de35a"
    // pgvector on Postgres 17. Index digest.
    PostgresImage = "pgvector/pgvector:pg17@sha256:5b07d56d9dff59b4dcfa6bb385f1870c9c4a2f30389bab4444e8d361e0739061"
)
```

Both digests were read with `docker buildx imagetools inspect` on 2026-12-11. A later release changes the constants in one commit with the reason.

Deviation from the design: the design asks for a custom image built `FROM` the Hindsight digest that adds the static-key tenant extension. The extension is built in (`hindsight_api.extensions.builtin.tenant:ApiKeyTenantExtension`, Hindsight 1.3.2). Do not build a custom image. A built image would carry no registry digest, and the pin is the approval (Q2). The worker uses the same image with the command `hindsight-worker`.

The images are not run through harness image vetting in M1. The digest in aiman's code is the approval, as for a harness builtin image.

### 3.2 Package `internal/memory/engine`

```go
package engine

const (
    Project          = "aiman-memory" // compose project name
    DefaultPort      = 18888          // host loopback port of the API
    LLMMaxConcurrent = 2
    DefaultLLMProvider = "anthropic"
    DefaultLLMModel    = "claude-haiku-5-5"
    ComposeFile      = "compose.yaml" // in Options.Dir
    KeyFile          = "api-key"      // in Options.Dir, 0600
    APIEnvFile       = "api.env"      // in Options.Dir, 0600: api and worker
    DBEnvFile        = "db.env"       // in Options.Dir, 0600: db
    WorkerID         = "aiman-memory-worker"
)

// Options describes one engine. Dir is absolute; the zero value of every
// other field means its default.
type Options struct {
    Dir         string // ~/.aiman/memory on a host (DefaultDir)
    Project     string // "" is Project
    Port        int    // 0 is DefaultPort
    LLMProvider string // "" is DefaultLLMProvider; "none" runs with no LLM
    LLMModel    string // "" is DefaultLLMModel
}

// DefaultDir is <home>/.aiman/memory.
func DefaultDir(home string) string

// Compose returns the compose file for o. It never reads or holds a secret:
// every secret reaches the containers through the env files.
func Compose(o Options) ([]byte, error)

// EnsureKey returns the engine's API key. It creates dir with mode 0700 when
// it is missing (and sets 0700 on an existing dir), and creates dir/api-key
// with mode 0600 holding 32 random bytes as base64url (43 characters, no
// padding, no newline) when the file is missing or empty. Later calls return
// the same key. Errors never quote the key.
func EnsureKey(dir string) (string, error)

// WriteEnv writes dir/api.env and dir/db.env with mode 0600 (temp file and
// rename). It calls EnsureKey, and creates dir/db-password (0600, 32 random
// bytes base64url) once, so the database password never changes after the
// volume is first made. llmKey may be empty.
func WriteEnv(dir, llmKey string) error

// Prepare runs EnsureKey and WriteEnv, then writes dir/compose.yaml (0600).
func Prepare(o Options, llmKey string) error

// ComposeArgs is the docker argv (without "docker") for a compose
// subcommand of o: compose -p <project> -f <dir>/compose.yaml <sub...>.
func ComposeArgs(o Options, sub ...string) []string

// Up runs Prepare, then `docker compose ... up -d --wait --wait-timeout 300`.
// It is for tests and `aiman memory engine up`; the unit uses Run.
func Up(ctx context.Context, o Options, llmKey string) error

// Down runs `docker compose ... down`, with -v when volumes is true.
func Down(ctx context.Context, o Options, volumes bool) error

// Run runs Prepare, then `docker compose ... up --abort-on-container-exit
// --remove-orphans` in the foreground, and returns when compose exits. A
// SIGTERM to the process stops compose, which stops the containers.
func Run(ctx context.Context, o Options, llmKey string) error

// BaseURL is http://127.0.0.1:<port>.
func BaseURL(port int) string

// Health asks GET <baseURL>/health with "Authorization: Bearer <key>" under
// a 3s timeout (or ctx's, when shorter). A 200 is nil. Anything else is an
// error naming the status, never the key or the body.
func Health(ctx context.Context, baseURL, key string) error
```

`Options.Dir` must be absolute; `Compose`, `Prepare`, `Up`, `Down` and `Run` return an error for a relative or empty Dir. `ComposeArgs` does not check.

### 3.3 Compose file

`Compose` writes YAML with these rules. Order of keys is free.

- Top level `name: <project>`.
- Three services: `api`, `worker`, `db`. No other service. No control plane.
- `api`: image `HindsightImage`. `ports` has exactly one entry, `127.0.0.1:<port>:8888`. No other port anywhere in the file. `env_file` is the absolute path `<dir>/api.env`. `environment` holds:
  - `HINDSIGHT_API_LLM_PROVIDER`, `HINDSIGHT_API_LLM_MODEL` from Options.
  - `HINDSIGHT_API_LLM_MAX_CONCURRENT: "2"`.
  - `HINDSIGHT_API_TENANT_EXTENSION: hindsight_api.extensions.builtin.tenant:ApiKeyTenantExtension`.
  - `HINDSIGHT_API_WORKER_ENABLED: "false"` (the worker service runs background work).
  - `HINDSIGHT_API_MCP_ENABLED: "false"` (no agent may reach an MCP server).
  - `HINDSIGHT_API_SKIP_LLM_VERIFICATION: "true"` (start does not wait on the provider).
  - No `*_BASE_URL`, no OpenTelemetry exporter, no value naming `hindsight.ai`.
- `worker`: image `HindsightImage`, `command: ["hindsight-worker", "--worker-id", "aiman-memory-worker"]`, the same `env_file` and the same `environment` as `api` except `HINDSIGHT_API_WORKER_ENABLED`, plus `HINDSIGHT_API_WORKER_ID: aiman-memory-worker`. No `ports`. `stop_grace_period: 75s`.
- `db`: image `PostgresImage`, `env_file` `<dir>/db.env`, `environment` `POSTGRES_USER: hindsight` and `POSTGRES_DB: hindsight`, volume `aiman-memory-pg:/var/lib/postgresql/data`, a `pg_isready` health check. No `ports`.
- `api` and `worker` `depends_on` `db` with `condition: service_healthy`. `api` has a health check on `/health/live` (no auth needed, no database) so `up --wait` works.
- No `restart` policy on any service. The unit restarts the whole project.
- Every service has `pull_policy: missing` (A1, 14): the reconciler runs `docker compose pull` before it starts or restarts the unit, so `up` never pulls under the unit's start timeout.
- Memory and CPU limits (the real bound, see 3.6): `api` `mem_limit: 1200m`, `cpus: "1.0"`; `worker` `mem_limit: 1300m`, `cpus: "1.0"`; `db` `mem_limit: 500m`, `cpus: "0.5"`. The sum is 3000 MiB, under 3G.
- Every literal `$` in a value is written as `$$` (`sandbox.EscapeInterpolation` or the same rule).
- The file never holds the key, the database password, the LLM key or a `DATABASE_URL`.

`api.env` holds `HINDSIGHT_API_TENANT_API_KEY=<key>`, `HINDSIGHT_API_DATABASE_URL=postgresql://hindsight:<password>@db:5432/hindsight` and, when llmKey is not empty, `HINDSIGHT_API_LLM_API_KEY=<llmKey>`. `db.env` holds `POSTGRES_PASSWORD=<password>`. Values are base64url, so no quoting is needed.

### 3.4 Key directory

- `~/.aiman/memory/` is mode 0700. `api-key`, `db-password`, `api.env`, `db.env` and `compose.yaml` are mode 0600.
- Never print the key. Never pass it on argv, in a log line, in an error, in the compose file or in a ledger row.
- M3's `memory-guard.sh` refuses Bash commands that name `.aiman/memory` in a session (see 6.3). M1 only fixes the path.

### 3.5 LLM key

`aiman memory engine run` reads Pi's Anthropic key through `sharedkeys.PiAnthropicKey(home)` (M1 adds this exported wrapper of `readPiAnthropic`; it returns `(key string, ok bool, err error)` and its errors never quote the file). It passes the key to `engine.Run`.

- With `memory.llm.provider` other than `anthropic`, M1 reads no key and passes "". Only `anthropic` and `none` are supported in M1; another value is a config warning and runs as `none`.
- With no Pi key, run with provider `none` and log one line: `memory: no Anthropic API key in Pi's auth; retain is held until one exists`. M2 reports this in `memory.status` as `llm: "missing_key"` and holds retains.
- The key is read at each start. A new key takes effect at the next restart (`aiman host restart memory`).

### 3.6 Unit and daemon (`internal/infra/remotesvc/memory.go`)

```go
const KindMemory Kind = "memory"
```

| Method | Value |
|---|---|
| `Unit()` | `aiman-memory` |
| `Binary()` | `aiman` |
| `ExecLine()` | `%h/.local/bin/aiman memory engine run` |
| `LogFile()` | `$HOME/.aiman/memory.log` |
| `PidFile()` | `$HOME/.aiman/memory.pid` |
| `procPattern()` | `[a]iman memory engine run` |

`UnitFile(KindMemory)` adds these `[Service]` lines: `MemoryMax=3G`, `CPUQuota=200%`, `TimeoutStopSec=100`. It has no `KillMode` line.

The containers run under `docker.service`, not in this unit's cgroup. So `MemoryMax` and `CPUQuota` bound only the compose client. The compose limits in 3.3 bound the engine. The pressure gate does not count the engine (it counts `harness-` projects only). That is accepted for M1.

M1 adds `KindMemory` to every switch in `remotesvc.go` (put the values in `memory.go` where a switch can call out to it), to `nohupStart` (command `$HOME/.local/bin/aiman memory engine run`), and to:

- `cmd/aiman/host_daemons.go`: the `others` list, so `host.daemons` has a `memory` row.
- `internal/server/handlers_host_daemons.go`: `daemonKinds` gains `"memory"`, so `host.logs` and `host.restart` accept it.
- `internal/selfupdate/operation.go`: `OpRestartMemory = "restart-memory"` in `operations`.

The serve update script does not restart the engine. Since A1, serve's engine reconciler (14) installs, starts, upgrades and restarts the unit: a new aiman release with new digests writes a different `compose.yaml`, and the reconciler pulls, then restarts. `memory.status` (M2) still reports a digest mismatch.

Memory is on unless `memory.enabled` is false (A1, 14.1). With memory on, serve manages the unit itself (14.3) on a host with user systemd and Docker compose, through its own systemctl path, never `StartScript`. `memory.enabled: false` makes serve stop and disable the unit and keep the volume. On a host without user systemd serve installs nothing (`no_systemd`); there `aiman memory engine install` (M1, operator, on the host) still runs `StartScript(KindMemory)` after a check that `docker compose version` answers. M3 adds the operator commands around it.

### 3.7 Command (`cmd/aiman/memory_engine.go`)

`aiman memory engine run|up|down|health`:

- `run`: the unit's command. Reads config, the Pi key, then `engine.Run` with `Options{Dir: engine.DefaultDir(home), Port, LLMProvider, LLMModel}`. Exits with compose's status.
- `up`: `engine.Up`, for a host with no user systemd and for tests.
- `down [--volumes]`: `engine.Down`. `--volumes` deletes every memory. It asks for no confirmation; the operator CLI in M3 wraps it.
- `health`: reads the key file and calls `engine.Health`. Prints `ok` or the error. Never prints the key.

M1 routes `case "memory":` in `cmd/aiman/main.go` to a dispatcher that only knows `engine` in M1. M3 adds the other subcommands to that dispatcher.

### 3.8 Config (`internal/infra/config/memory.go`)

```go
const (
    DefaultMemoryRetainEvery       = 10 * time.Minute
    DefaultMemoryDailyRetainTokens = 2_000_000
    DefaultMemoryRecallBudget      = 1500
    DefaultMemoryLLMProvider       = "anthropic"
    DefaultMemoryLLMModel          = "claude-haiku-5-5"
    DefaultMemoryPort              = 18888
)

type MemoryConfig struct {
    Enabled           *bool           `yaml:"enabled,omitempty"`
    LLM               MemoryLLMConfig `yaml:"llm,omitempty"`
    RetainEvery       string          `yaml:"retain_every,omitempty"`
    DailyRetainTokens *int            `yaml:"daily_retain_tokens,omitempty"`
    RecallBudget      *int            `yaml:"recall_budget,omitempty"`
    Port              *int            `yaml:"port,omitempty"`
}

type MemoryLLMConfig struct {
    Provider string `yaml:"provider,omitempty"`
    Model    string `yaml:"model,omitempty"`
}

func (m MemoryConfig) EnabledOrDefault() bool            // unset is true; only an explicit false is off (A1, 14.1)
func (m MemoryConfig) LLMProviderOrDefault() string       // "" is anthropic
func (m MemoryConfig) LLMModelOrDefault() string          // "" is claude-haiku-5-5
func (m MemoryConfig) RetainEveryOrDefault() time.Duration // Go duration; unparseable or below 1m keeps 10m
func (m MemoryConfig) DailyRetainTokensOrDefault() int    // nil or negative is 2,000,000; 0 is no cap
func (m MemoryConfig) RecallBudgetOrDefault() int         // nil, 0 or negative is 1500; above 8000 is 8000
func (m MemoryConfig) PortOrDefault() int                 // nil or outside 1024..65535 is 18888
```

`Config.Memory` and the serve config's `Memory` are `MemoryConfig` with YAML key `memory`. `MarshalServeConfig` pushes the block as written.

`engine.DefaultLLMModel` and `config.DefaultMemoryLLMModel` must be equal. `engine.DefaultPort` and `config.DefaultMemoryPort` must be equal. A test checks both.

### 3.9 Ledger

M1 writes no ledger row.

### 3.10 M1 acceptance tests

Files (do not edit; they fail to compile until M1 exists):

- `internal/memory/engine/engine_acceptance_test.go`
- `internal/memory/engine/engine_docker_acceptance_test.go`
- `internal/infra/remotesvc/memory_acceptance_test.go`
- `internal/infra/config/memory_acceptance_test.go`
- `internal/server/host_daemons_memory_acceptance_test.go`
- `internal/selfupdate/memory_operation_acceptance_test.go`
- `cmd/aiman/memory_daemon_acceptance_test.go`

M1 also updates the existing `TestHostDaemonsReadsCachesAndLogs` (`cmd/aiman/host_daemons_test.go`), which expects four rows; with the memory row there are five.

Commands:

```bash
go test ./internal/memory/engine -run TestEngine
go test ./internal/infra/remotesvc -run TestMemory
go test ./internal/infra/config -run TestMemory
go test ./internal/server -run TestHostLogsAndRestartAcceptMemory
go test ./internal/selfupdate -run TestMemory
go test ./cmd/aiman -run 'TestMemoryDaemonRow|TestHostDaemons'
AIMAN_TEST_DOCKER=1 go test ./internal/memory/engine -run TestEngineDocker -timeout 20m
```

The Docker test pulls about 2.5 GB on first run, uses a project name and port of its own (never `aiman-memory`), runs with LLM provider `none`, and removes its volume.

## 4. Banks, tags and scope (M2)

M2 owns `internal/memory/` (not `engine/`), `internal/server/handlers_memory_v2.go`, the sqlite tables `memory_retain_queue`, `memory_cursors` and `memory_banks`, and the additions to `internal/domain/events.go`, `internal/gateway/allowlist.go`, `cmd/aiman/rpc_cmd.go` and `api/openapi.yaml` that section 5 names. `internal/memory/memorytest/` is the fake engine the acceptance tests use; M2 does not edit it.

### 4.1 Banks

| Bank id | Holds | Read | Write |
|---|---|---|---|
| `repo:<owner>__<name>` | facts, observations and pages of one repository; all worktrees share it | sessions in that repository (scoped by 4.2), the operator | visible sessions in that repository, the operator |
| `host` | cross-repo conventions, operator preferences, tooling facts | every session | the operator only |

- A Hindsight bank id is at most 192 bytes of UTF-8 with no `/` and no control character. So the repository's `owner/name` is written `owner__name` (the `cigate.RepoKey` rule; a GitHub owner has no `_`, so the first `__` splits it back). Both parts are lower case. `RepoBank("Owner/App")` is `repo:owner__app`. A slug that is not exactly `owner/name` (one `/`, both parts non-empty, characters `[A-Za-z0-9._-]`) is an error. The client escapes the id with `url.PathEscape` in every path.
- A session with no `RepoName` and no members has no repo bank. It reads `host` only and retains nothing: `memory.retain` answers `invalid_params`, `memory.retain_turns` answers `skipped: "no_bank"`.
- The broker creates a bank before its first write and records it in sqlite `memory_banks (id, created_at)`, so it creates each bank once per database. Creation is, in order:
  1. `PUT /v1/default/banks/{id}` with `retain_mission` and `reflect_mission` set to the mission (4.5) and `retain_extraction_mode: "concise"`. It never sets `observations_mission`: in Hindsight 1.3.2 that field replaces the built-in consolidation rules.
  2. One `PATCH /v1/default/banks/{id}/config` with `{"updates": {"memory_defense": {"enabled": true, "rules": [{"on": "sensitive_data", "action": "redact"}]}, "retain_strategies": {"notes": {"retain_extraction_mode": "chunks"}}}}`.
  3. For a repo bank only: `POST /v1/default/banks/{id}/pages` with `name: "overview"` and `source_query: "What does this repository do, how is it built and tested, and which conventions and pitfalls should a new contributor know?"`. `host` gets no page.
- A workspace session (`IsWorkspace()`) reads and writes each member's repo bank. A retain of a turn goes to every member bank whose `WorktreePath` contains one of the turn's tool paths; a turn with no tool path goes to every member bank. `memory.retain` from a workspace session goes to every member bank.

### 4.2 Tags

The broker sets every tag and filter. A caller never passes a tag, a bank id or a filter: the RPC handlers decode only the parameters section 5 lists and ignore any other key (`tags`, `tags_match`, `bank`, `banks`).

| Tag | Set on retain | Used on recall and reflect |
|---|---|---|
| `group:<g>` | when the session's group is not empty and not `ungrouped` | filter on repo banks: `tags: ["group:<g>"]`, `tags_match: "all"` (Hindsight's `all` includes untagged memories). A session with no group sends no `tags` |
| `issue:<key>` | when the session has an issue key | rank only: the broker multiplies the result's `scores.final` by 1.2. Never sent as a filter |
| `session:<id>` | always, for a session's retain | rank only: × 1.1. Never sent as a filter |
| `kind:<k>` | `turns`, `note`, `handover` or `import` | not used |

- The `host` bank has no filter.
- Each retain item carries `entities: [{"text": "<owner/name>"}, {"text": "<issue key>"}]` (the issue entry only with an issue key) and, with an issue key, `observation_scopes: [["issue:<key>"]]` (one consolidation pass over the memories tagged with that issue). With no issue key it sends no `observation_scopes` (Hindsight's default, `combined`).
- The operator may pass `repo` on recall, reflect and pages. The operator's recall and reflect have no filter. An operator retain carries `kind:<k>` only.

### 4.3 Hidden-role policy

- Hidden helpers (consult, handover, reviewer, overview) and fixers never retain. `memory.retain` and `memory.retain_turns` from one answer `session_scope` with the message `hidden sessions do not retain`. The broker never reads a hidden helper's transcript.
- A hidden helper's recall, reflect and pages use its parent's scope (repo, group, members), read-only, whatever repository its own row names. A helper with no parent reads `host` only.
- Hooks are installed per agent, not per role, so a hidden helper's agent runs the memory hook too. serve decides from the caller's row: `memory.retain_turns` from a hidden helper answers `session_scope`, and the hook prints nothing on any error.
- A handover child's `memories.json` candidates go to the TUI gate (Memory candidates page, unchanged). An accepted candidate is retained into the session's repo bank with tag `kind:handover`. This is the only path with a person in the loop (Q3).

### 4.4 Normalisation of a turn delta

The broker reads the session transcript through its `TurnReader` (serve's wraps `internal/transcript`) from the cursor stored in sqlite `memory_cursors (session_id, path, offset, updated_at)`. A reader answering `ErrNoReader` gives `skipped: "no_reader"`; such an agent retains only notes and handovers. `NormaliseTurns(items, redactions)` is a pure function:

1. Keep `user` and `assistant` items. Drop `thinking`, `system`, `subagent`, `process` and `pane` items, and every item with `Hidden` set.
2. A `tool_call` item becomes `Tool <name> <path>` when its `Input` JSON has a string `file_path`, `path` or `notebook_path` (first found, in that order), else `Tool <name>`. When its `Result` is not empty, a newline and the result follow, cut at 2000 runes with a line `[cut <n> chars]` (n in runes) after it. The paths go to `Delta.Paths` in order.
3. From user, assistant and tool result text remove: each block that starts with a line `[aiman] memory:` or `[aiman] notes queued for you while you worked:`, up to the next blank line or the end of the text; every `<system-reminder>…</system-reminder>` span (across lines); every line containing `"hookSpecificOutput"`. Trim the text; an item left empty is dropped.
4. Run `redact.Lines` with the redactions (serve passes `Server.exactRedactions`: every stored secret value and the gateway token).
5. Render each item as one block: `User: <text>`, `Agent: <text>` or the tool block. Join blocks with one blank line (`\n\n`).
6. When fewer than 200 characters remain, the delta is empty (`Delta.Text == ""`).
7. Over 64 KiB, drop whole blocks from the oldest until it fits, set `Delta.Cut` and note the cut in the retain `metadata` (`{"cut": "true"}`).

`memory.retain_turns` then queues one row per target bank with document `session:<id>`, `update_mode: "append"` and tag `kind:turns`. The cursor moves to the reader's new cursor only after the queue rows are stored. An empty delta queues nothing, answers `skipped: "empty"` and leaves the cursor, so the next call reads the same items plus any new ones.

`memory.retain` text goes through steps 3 and 4 only. The queue file always holds redacted text, and the stored text is sent as the item's `content` unchanged.

### 4.5 Mission

Every bank gets this mission (`memory.Mission`; extraction and reflect, see 4.1): "Keep decisions and their reasons, pitfalls and how they were fixed, repository conventions, commands that work, and operator preferences. Drop chatter, transient status, file listings and anything that looks like a secret."

### 4.6 Retain queue and budget

sqlite `memory_retain_queue (id, bank, document, kind, strategy, session_id, bytes, sha256, state, attempts, next_at, op, error, created_at, updated_at)`. `id` is the integer the RPC answers as `op`. The text lives in `<dir>/queue/<id>.txt` (0600, dir 0700; serve's dir is `~/.aiman/memory`), removed when the row reaches `done` or `dropped`. A queue row's document is `session:<id>` for turns and `note:<first 16 hex of sha256(text)>` for `memory.retain` (so the same note retained twice replaces itself). Strategy is `notes` for `memory.retain` with type `note` (the default) and empty for type `fact` and for turns.

States:

| From | To | When |
|---|---|---|
| (new) | `queued` | retain, write-through, retain_turns |
| `queued` | `sent` | the row's gate is open and its bank has no `sent` row |
| `queued` | `held` | the row's gate is closed |
| `held` | `queued` | the row's gate is open again (engine healthy, key present, or local midnight reset the count) |
| `sent` | `done` | the Hindsight operation reports `completed` |
| `sent` | `failed` | the POST fails (any non-2xx or transport error), or the operation reports `failed`, `cancelled` or `not_found` |
| `failed` | `queued` | `next_at` has passed: 1m after the first failure, 5m after the second |
| `failed` | `dropped` | at once on the third failure |

- Gate: the engine answers `GET /health` with 200. Every row, notes included (each still starts consolidation, dedup and a page refresh, which spend LLM tokens), also needs `LLM()` `ok` and today's spend below the cap.
- `Drain(ctx)` is one pass, run by serve every 10s: (1) poll each `sent` row with `GET /v1/default/banks/{bank}/operations/{op}`; (2) requeue `failed` rows whose `next_at` passed; (3) evaluate the gates and move rows between `queued` and `held`; (4) for each bank with no `sent` row, create the bank if needed (4.1) and send its oldest `queued` row. At most one `sent` row per bank at a time.
- Send: `POST /v1/default/banks/{bank}/memories` with `{"items": [item], "async": true, "operation_id": <uuid>}`. The broker makes the UUID, stores it in `op` before the POST, and polls that id. The item holds `content`, `document_id`, `tags`, `entities`, `observation_scopes` (4.2), `update_mode: "append"` for turns, `strategy: "notes"` for notes, and `metadata` (`{"cut": "true"}` for a cut delta).
- The health result is cached for 5s by the broker's clock.
- Rate: `retain_turns` for a session queues at most once per `memory.retain_every` (default 10m), measured from the last call that queued; a call inside the interval answers `skipped: "interval"` without reading the transcript. The events `pre_compact`, `handover` and `session_end` skip the interval; `stop` and an empty event do not; any other event is `invalid_params`.
- Budget: `memory.daily_retain_tokens` (default 2,000,000; 0 is no cap) counts every LLM token the engine spends on extraction, consolidation and page refresh since local midnight: for every bank `GET /v1/default/banks` lists, `GET /v1/default/banks/{bank}/llm-requests/stats?call_type=llm&period=1d`, summing `tokens.total` of the buckets whose `time` is at or after local midnight. A queue held by the budget drains after midnight; step (4) still sends one row per bank per pass.
- Each row that ends records `memory.retained` (5) with state `done` or `dropped`.
- `put` through `context.put` uses the `notes` strategy (chunks, no LLM) and does not count against the budget.

### 4.7 Recall

- `memory.recall` sends one `POST /v1/default/banks/{bank}/memories/recall` per scoped bank with `query`, `max_tokens` (`budget_tokens`, default `memory.recall_budget`, 1500), `types` and the filter of 4.2. Types map: `fact` is `world` and `experience`, `observation` is `observation`; no `types` is all three. `page` adds no recall type: it reads each repo bank's `overview` page (`GET .../pages/tree`, then `GET .../pages/{page_id}`, text is the page's `body`) and puts it first as an item of type `page`. Any other type is `invalid_params`.
- The broker merges the results of every bank, multiplies `scores.final` by the rank hints of 4.2, sorts by the result (stable), and builds `text`: the line `[aiman] memory:`, then pages, then one `- <text>` line per item, cut so the whole text is at most `budget_tokens * 4` runes (`truncated` true when anything was cut).
- The hook path (SessionStart and after PreCompact, M4) asks with `types: [page, fact, observation]`.
- Recall costs no LLM tokens. Reflect does: `POST /v1/default/banks/{bank}/reflect` with `query`, `budget: "low"`, `include: {"facts": {}}` and the filter of 4.2, on the caller's first repo bank (a workspace's first member, a session with no repo the `host` bank). `answer` is the response `text`, `cited` its `based_on.memories[].id`. It is refused with `memory_budget` when the budget is spent.
- Pages: list is `GET .../pages/tree` (every node of kind `page`, flattened) of the caller's first repo bank, else `host`; read takes a page id or name and answers `not_found` for neither.
- Forget: `PATCH /v1/default/banks/{bank}/memories/{id}` with `{"state": "invalidated", "reason": "aiman memory forget"}`. Hindsight 1.3.2 has no delete for one memory; invalidation removes it from recall and consolidation and stays reversible. A 404 is `not_found`.
- A recall that fails (engine down, timeout, any error) records `memory.recall_failed` and counts in `memory.status`'s `recall_failed_24h` (kept in memory for the process).

### 4.8 Hindsight HTTP contract (1.3.2)

Read from `hindsight-docs/static/openapi.json` (API version 1.3.2). Every request carries `Authorization: Bearer <key>`. serve's base URL is `engine.BaseURL(memory.port)`.

| Use | Method and path | Request fields used | Response fields read |
|---|---|---|---|
| health | `GET /health` | | status 200 |
| version | `GET /version` | | `api_version` |
| list banks (budget) | `GET /v1/default/banks` | | `banks[].bank_id` |
| create bank | `PUT /v1/default/banks/{id}` | `retain_mission`, `reflect_mission`, `retain_extraction_mode` | |
| bank config | `PATCH /v1/default/banks/{id}/config` | `updates.memory_defense`, `updates.retain_strategies` | |
| overview page | `POST /v1/default/banks/{id}/pages` | `name`, `source_query` | |
| retain | `POST /v1/default/banks/{id}/memories` | `items[]` (`content`, `document_id`, `update_mode`, `strategy`, `tags`, `entities[].text`, `observation_scopes`, `metadata`), `async`, `operation_id` | `operation_id` |
| operation | `GET /v1/default/banks/{id}/operations/{op}` | | `status`: pending, processing, completed, failed, cancelled, not_found |
| recall | `POST /v1/default/banks/{id}/memories/recall` | `query`, `types`, `max_tokens`, `tags`, `tags_match` | `results[]` (`id`, `text`, `type`, `tags`, `mentioned_at`, `scores.final`) |
| reflect | `POST /v1/default/banks/{id}/reflect` | `query`, `budget`, `include.facts`, `tags`, `tags_match` | `text`, `based_on.memories[].id` |
| page tree | `GET /v1/default/banks/{id}/pages/tree` | | `roots[]` (`id`, `kind`, `name`, `timestamp`, `children`) |
| page | `GET /v1/default/banks/{id}/pages/{page_id}` | | `id`, `name`, `body`, `timestamp` |
| forget | `PATCH /v1/default/banks/{id}/memories/{memory_id}` | `state: "invalidated"`, `reason` | 404 is not found |
| bank stats | `GET /v1/default/banks/{id}/stats` | | `total_documents`, `total_nodes` |
| LLM spend | `GET /v1/default/banks/{id}/llm-requests/stats?call_type=llm&period=1d` | | `trunc`, `buckets[].time`, `buckets[].tokens.total`, `buckets[].tokens.thoughts` |

LLM-spend stats: each bucket's `time` is its start, truncated to `trunc` (`hour` for `period=1d`) and written in Python isoformat (`2026-12-11T08:00:00+00:00`); `tokens.total` is input plus output and excludes `thoughts`. Read rule (`Client.LLMTokensSince`): a bucket counts when it overlaps `[since, now]`, that is when `time` plus one `trunc` is after `since`, and it adds `total + thoughts`. A bucket that starts before `since` still holds the calls made after it, so the count may include up to an hour before `since`, which errs toward the cap. Trace rows are flushed within 0.5 s and kept `retention_days` (1), so there is no lag to wait for and `since` must be under a day old. `internal/memory/testdata/llm_stats_1d.json` is a captured answer.

Recall cost: the api reranks fused candidates with the local cross-encoder `hindsight-ai/hs-rerank-1` on CPU, which is nearly all of a recall's time. The compose file's recall block (`internal/memory/engine/compose.go`) sets `HINDSIGHT_API_RERANKER_MAX_CANDIDATES=30`, `HINDSIGHT_API_RERANKER_MAX_TOKENS_PER_CANDIDATE=128` and `HINDSIGHT_API_RERANKER_LOCAL_BUCKET_BATCHING=true` on the api, and gives the api 2 CPUs.

Enums: recall `types` is `world`, `experience`, `observation`; `tags_match` is `any`, `all`, `any_strict`, `all_strict`, `exact`; `budget` is `low`, `mid`, `high`; `update_mode` is `replace` or `append` (append needs `document_id`). The fake in `internal/memory/memorytest` refuses anything outside this table.

### 4.9 Package `internal/memory`

```go
package memory

const HostBank = "host"
const Mission = "Keep decisions and their reasons, ..." // 4.5, verbatim

func RepoBank(slug string) (string, error)     // 4.1
func RepoOfBank(bank string) (slug string, ok bool)

type Client struct{ /* base URL, key, *http.Client */ }
func NewClient(baseURL, key string, hc *http.Client) *Client // nil hc: a default client

// Caller is who asks. The server builds it: the operator, or the caller's
// stored row plus, for a hidden helper, its parent's row.
type Caller struct {
    Operator bool
    Session  domain.Session
    Parent   *domain.Session
}

type Config struct {
    RetainEvery       time.Duration // 0 is 10m
    DailyRetainTokens int           // 0 is no cap
    RecallBudget      int           // 0 is 1500
}

type Cursor struct {
    Path   string
    Offset int64
}
type TurnReader interface {
    Turns(ctx context.Context, s domain.Session, after Cursor) ([]transcript.Item, Cursor, error)
}
var ErrNoReader error

type Options struct {
    Client *Client
    DB     *sql.DB // creates memory_retain_queue, memory_cursors, memory_banks
    Dir    string  // queue text in Dir/queue
    Config Config
    Now    func() time.Time // nil is time.Now
    LLM    func() string    // "ok", "missing_key" or "none"; nil is "ok"
    Turns  TurnReader       // nil: every session is no_reader
}

type LedgerFunc func(ctx context.Context, ledger string, kind domain.EventKind, payload any)

func NewBroker(o Options) (*Broker, error)
func (b *Broker) SetRedactions(fn func() []string)
func (b *Broker) SetLedger(fn LedgerFunc)

func (b *Broker) Recall(ctx context.Context, c Caller, r RecallRequest) (RecallResult, error)
func (b *Broker) Retain(ctx context.Context, c Caller, r RetainRequest) (RetainResult, error)
func (b *Broker) RetainTurns(ctx context.Context, c Caller, event string) (RetainResult, error)
func (b *Broker) Reflect(ctx context.Context, c Caller, question, repo string) (ReflectResult, error)
func (b *Broker) Pages(ctx context.Context, c Caller, repo, page string) (PagesResult, error)
func (b *Broker) Forget(ctx context.Context, c Caller, bank, id string) error
func (b *Broker) Status(ctx context.Context) (Status, error)
func (b *Broker) Drain(ctx context.Context) error
func (b *Broker) QueueRows(ctx context.Context) ([]QueueRow, error)
func NormaliseTurns(items []transcript.Item, redactions []string) Delta

type RecallRequest struct { Query string; BudgetTokens int; Types []string; Repo string }
type RecallResult  struct { Banks []string; Items []RecallItem; Text string; Truncated bool }
type RecallItem    struct { ID, Bank, Type, Text string; Score float64; At time.Time }
type RetainRequest struct { Text, Type, Repo string; Host bool }
type RetainResult  struct { Queued bool; Op int64; Ops []int64; Banks []string; Skipped string }
type ReflectResult struct { Answer string; Cited []string }
type PagesResult   struct { Pages []Page; Page *Page }
type Page          struct { ID, Bank, Name, Text string; UpdatedAt time.Time }
type QueueRow      struct { ID int64; Bank, Document, Kind, SessionID, State string; Attempts int; Error string }
type Delta         struct { Text string; Paths []string; Cut bool }
type Status        struct { Enabled bool; Engine EngineStatus; LLM string; Queue QueueCounts; Today Today; Banks []BankStatus; RecallFailed24h int }
type EngineStatus  struct { Healthy bool; Version, ImageDigest string; DigestOK bool }
type QueueCounts   struct { Queued, Held, Sent, Failed int }
type Today         struct { Tokens, Cap int }
type BankStatus    struct { ID string; Documents, Facts int }

// Errors the server maps to codes (errors.Is).
var (
    ErrOff           error // unavailable, data.reason "off"
    ErrDown          error // unavailable, data.reason "down"
    ErrNeedsOperator error // needs_operator
    ErrScope         error // session_scope
    ErrInvalid       error // invalid_params
    ErrBudget        error // memory_budget
    ErrNotFound      error // not_found
)
```

- `Op` is the first queue row's id and `Ops` every row's id (one per bank).
- The broker records the ledger rows of section 5 through `SetLedger`'s function: on the caller's session id, on `domain.MemoryLedger` for the operator.
- serve: `func (s *Server) SetMemory(b *memory.Broker)`. nil means memory is off. It calls `b.SetLedger` (through `appendEvent`, actor `aiman` for queue outcomes) and `b.SetRedactions(s.exactRedactions)`. `cmd/aiman/serve.go` builds the broker only when `memory.enabled` is true, with the key from `engine.EnsureKey`, the base URL from the port, `Dir` `~/.aiman/memory`, `LLM` from the Pi key check (3.5), and runs `Drain` every 10s.

## 5. RPCs (M2)

Every method but `memory.status` answers `unavailable` with `data.reason: "off"` while no broker is set (`memory.enabled` false, or Docker compose missing at serve start, 14.5); that check comes before any other. `memory.recall`, `memory.reflect`, `memory.pages` and `memory.forget` answer `unavailable` with `data.reason: "down"` when the engine is not healthy. `memory.retain` and `memory.retain_turns` never answer `down`: they queue, and the row waits `held`. `context.*` never answers `unavailable` for these reasons: it falls back to the files (8.2).

Who is calling: `sessionScopeOf` decides. An operator call is `Caller{Operator: true}`. A session call with no identity is `session_scope`. Otherwise the caller's row, and for a hidden helper its parent's row.

| Method | Params | Result | Callers |
|---|---|---|---|
| `memory.recall` | `{query, budget_tokens?, types?: [fact, observation, page], repo?}` | `{"type":"memory_recall","banks":[…],"items":[{id,bank,type,text,score,at}],"text","truncated"}` | any in-scope caller; `repo` operator only, else `needs_operator`; empty `query` `invalid_params`. Device read method |
| `memory.retain` | `{text, type?: note\|fact, repo?, host?}` | `{"type":"memory_retain","queued":true,"op":<queue id>,"ops":[…],"banks":[…]}` | a visible session writes its own repo bank(s); `repo` and `host: true` operator only (`needs_operator`); a hidden helper `session_scope`; text 1 byte to 16 KiB, else `invalid_params`; a session with no repo `invalid_params`; the operator must name `repo` or `host`, else `invalid_params` |
| `memory.retain_turns` | `{session?, event?: stop\|pre_compact\|handover\|session_end}` | `{"type":"memory_retain","queued":bool,"op"?,"banks"?,"skipped"?: "interval"\|"empty"\|"no_reader"\|"no_bank"}` | the session itself only, by the peer PID rule of `steer.claim` (`steerClaimant`: the session whose running holder owns the connection's PID; a named caller or `session` must be that session); anyone else, the operator included, `session_scope`; a hidden helper `session_scope` |
| `memory.reflect` | `{question, repo?}` | `{"type":"memory_reflect","answer","cited":[ids]}` | operator, or a visible session (or hidden helper, read-only) on its own banks; `memory_budget` when spent. Not on the gateway device list |
| `memory.pages` | `{repo?, page?}` | list `{"type":"memory_pages","pages":[{id,bank,name,updated_at}]}`; read `{"type":"memory_page","page":{id,bank,name,text,updated_at}}` | any in-scope caller; `repo` operator only. Device read method |
| `memory.forget` | `{bank, id}` | `{"type":"memory_forgotten","bank","id"}` | operator only (`needs_operator`, also for a holder process that names no caller); gateway destructive; a bank that is not `host` or `repo:…` `invalid_params`; unknown id `not_found` |
| `memory.status` | `{}` | `{"type":"memory_status","enabled","engine":{"healthy","version","image_digest","digest_ok","state","error"},"llm":"ok"\|"missing_key"\|"none","queue":{"queued","held","sent","failed"},"today":{"tokens","cap"},"banks":[{id,documents,facts}],"recall_failed_24h"}` | any caller; answers `enabled: false` with no broker. `engine.state` (`disabled`, `no_systemd`, `no_docker`, `waiting`, `pulling`, `starting`, `running`, `failing`, or `""` with no reconciler) and `engine.error` (one line, redacted) come from serve's engine reconciler and are present with or without a broker (A1, 14.5). Device read method |

Error codes: `unavailable` (with `data.reason`), `memory_budget` (new, `CodeMemoryBudget = "memory_budget"`), `invalid_params`, `needs_operator`, `session_scope`, `not_found`. Every method is on `aiman rpc`'s allowlist (`rpcMethods`) and in `api/openapi.yaml`.

Ledger kinds (`internal/domain/events.go`: `EventMemoryRetained`, `EventMemoryForgotten`, `EventMemoryRecallFailed`), on the session's ledger, or `domain.MemoryLedger` (`"memory"`) for operator calls:

| Kind | Payload |
|---|---|
| `memory.retained` | `op`, `bank`, `kind`, `bytes`, `sha256` (of the content sent), `state` (done, dropped) |
| `memory.forgotten` | `id`, `bank` |
| `memory.recall_failed` | `bank` or `banks`, `reason` (`timeout`, `down`, `error`), `ms` |

A ledger row never holds memory text, a query or a key.

### 5.1 M2 acceptance tests

Files (do not edit; they fail to compile until M2 exists, and `internal/server`'s tests do not build until then):

- `internal/memory/broker_acceptance_test.go`
- `internal/memory/memorytest/hindsight.go` (the fake engine; it compiles on its own)
- `internal/server/memory_acceptance_test.go`
- `internal/gateway/memory_allowlist_acceptance_test.go`
- `cmd/aiman/memory_rpc_acceptance_test.go`

Commands:

```bash
go test ./internal/memory -run TestBroker
go test ./internal/server -run 'TestMemory'
go test ./internal/gateway -run TestMemory
go test ./cmd/aiman -run TestMemoryMethodsOnRPCAllowlist
```

## 6. M3: operator CLI, skill section, guard

M3 owns `cmd/aiman/memory_cmd.go`, the routing in `cmd/aiman/memory_engine.go`'s `runMemory`, `internal/agenthook/memory_guard.go` (plus its lines in `install.go`) and the `## Shared context` section of `internal/aimanskill/SKILL.md`.

### 6.1 Operator CLI

`runMemory(args []string, stdout io.Writer) error` keeps its signature and its `engine` branch. M3 adds five subcommands. Each one calls serve once with `server.Call` on `socketPath()`, as `aiman host stats` does:

| Command | RPC and params |
|---|---|
| `aiman memory status [--json]` | `memory.status {}` |
| `aiman memory reflect <question> [--repo R] [--json]` | `memory.reflect {question, repo?}` |
| `aiman memory pages [--repo R] [<page>] [--json]` | `memory.pages {repo?, page?}` |
| `aiman memory forget <bank> <id> [--json]` | `memory.forget {bank, id}` |
| `aiman memory retain <text> (--repo R \| --host) [--type T] [--json]` | `memory.retain {text, repo? \| host: true, type?}` |

- A parameter that was not given is absent from params. It is never sent as `""` or `false`.
- Usage errors return `errUsage` and call nothing: a missing question, text, bank or id; an extra positional argument; `retain` with neither or both of `--repo` and `--host`; an unknown subcommand.
- `--help` (also `-h`, `help`) prints a usage that names every subcommand, and returns nil.
- With `--json`, print serve's result as one JSON object (`writeJSON`). Without it, print a text form built only from the fields this section names: status (engine healthy or down, version, digest check, LLM, queue counts, today's tokens and cap, one line per bank with documents and facts, recall failures in 24h); reflect (the answer, then the cited ids); pages (one line per page: bank, name, updated time); one page (its text); forget (bank and id); retain (op and banks). The text form never prints a field it does not know.
- A serve refusal returns a non-nil error that is not `errUsage` and writes the refusal on stderr (`writeCLIResponseError`).
- The CLI never reads `~/.aiman/memory/` and never prints the engine key.
- `engine` runs locally and calls no RPC.
- M3 registers no `import` or `hook`. `import` is M5's (section 8); `hook` is M4's (section 7). Each piece adds its own case to `runMemory`.

### 6.2 Skill

Rewrite the existing `## Shared context` section of `internal/aimanskill/SKILL.md`. Do not add a `## Memory` section. Keep `aiman context ls`, `aiman context put` and `aiman context import` (an existing test checks them). The section must say:

- `aiman context find` is the ranked mid-task lookup. It is backed by shared memory when the host has it, else by the files.
- `aiman context put` records a durable fact. Keep the `--group "$AIMAN_GROUP"` / `--repo` guidance: groups are still how notes are scoped.
- Memories arrive by themselves at session start and after a compact, in `.aiman_memory.md`. Do not run a lookup before every prompt.
- Do not use any other memory MCP server or memory tool, and never call Hindsight.
- Never read `~/.aiman/memory`.
- `aiman memory` commands are the operator's.
- Remove the sentence "Session create injects a pack of abstracts into `.aiman_context.md`." It is not true while memory is enabled (8.1). Say instead that the pack goes to `.aiman_context.md` only when memory is off.

### 6.3 `memory-guard.sh`

- `internal/agenthook/memory_guard.go`: `const MemoryGuardMarker = "memory-guard.sh"`, script `~/.aiman/hooks/memory-guard.sh` written by `EnsureOnHostWith` like the Slack guard (always, no option).
- One script, two Claude PreToolUse groups in `~/.claude/settings.json`: matcher `mcp__.*[Hh]indsight.*` and matcher `Bash`. Each group holds exactly one command, the script. The existing `upsertMatchedPreToolUseHook` finds a group by marker only, so M3 needs an upsert keyed by marker and matcher: an install leaves exactly these two groups, removes every other group whose command has the marker (a stale matcher, a duplicate), and leaves other groups (the secret guard's `Bash` group included) as they are. A second install changes nothing.
- The script exits 0 at once unless `AIMAN_ENV=1`. In a session it reads the payload on stdin and exits 2, with a message on stderr that names `aiman context find`, when:
  - `tool_name` matches `mcp__.*[Hh]indsight.*`; or
  - `tool_name` is `Bash` and the command names `.aiman/memory` (the key directory) or the engine address `127.0.0.1:18888` or `localhost:18888`.
- It decides by `tool_name`, so a Bash command that only mentions the word Hindsight passes, and so does `.aiman_memory.md`.
- The address is the default port. A host with another `memory.port` is not covered; the guard is a reminder, not a control.
- Update `gateGroups` in `internal/agenthook/slack_guard_test.go` to leave out `MemoryGuardMarker` groups, as it does for the other guards.

### 6.4 M3 acceptance tests

Files (do not edit; they fail until M3 exists, and `internal/agenthook`'s tests do not build until then):

- `cmd/aiman/memory_cmd_acceptance_test.go`
- `internal/agenthook/memory_guard_acceptance_test.go`
- `internal/aimanskill/memory_skill_acceptance_test.go`

Commands:

```bash
go test ./cmd/aiman -run TestMemoryCLI
go test ./internal/agenthook -run TestMemoryGuard
go test ./internal/aimanskill -run TestMemorySkill
```

## 7. M4: hooks and plugins

M4 owns `internal/agenthook/memory_hook.go` (plus its lines in `install.go`, `plugin.go`, `opencode_plugin.go`, `opencode.go` and `steer_plugin.go`), `cmd/aiman/memory_hook_cmd.go` and the `hook` case of `runMemory`. serve passes `memory.enabled` as `Options.MemoryHooks` on every hook install (serve start and agent update).

### 7.1 Script

`~/.aiman/hooks/memory-hook.sh <vendor> <Event>` (`MemoryHookMarker = "memory-hook.sh"`), written while `Options.MemoryHooks` is true and removed while it is false.

- Exit 0 at once, calling nothing and printing nothing, unless `AIMAN_ENV=1` and `AIMAN_ID` is not empty.
- Find aiman as `steer-hook.sh` does (`AIMAN_BIN_PATH`, then PATH, then `~/.local/bin/aiman`); none found is exit 0.
- Run `timeout 5 "$bin" memory hook --vendor "$1" --event "$2"` with the hook payload on stdin. Print only what that command prints.
- Always exit 0, whatever aiman returns.

### 7.2 Hook groups

One group per event, matcher empty (every source, so a SessionStart with source `compact` fires it), command `<home>/.aiman/hooks/memory-hook.sh <vendor> <Event>`:

| Vendor | File | Events |
|---|---|---|
| claude | `~/.claude/settings.json` | SessionStart, PreCompact, Stop, SessionEnd |
| codex | `~/.codex/hooks.json` | SessionStart, PreCompact, Stop, SessionEnd |
| qwen | `~/.qwen/settings.json` | SessionStart, PreCompact, Stop, SessionEnd |
| grok | `~/.grok/hooks/aiman.json` | SessionStart, Stop, SessionEnd |

- Install is idempotent: one memory group per event after any number of installs. User groups, the session reporter and the steer hook stay.
- `MemoryHooks` false removes only the groups that run `memory-hook.sh`.
- Copilot, Cursor, agy, Muse and Kilo get none.

### 7.3 `aiman memory hook --vendor V --event E`

Vendors: `claude`, `codex`, `grok`, `qwen`, `text`. It reads the payload (stdin, at most 1 MiB) and makes at most one serve call, under a 3s budget for the whole run (`server.CallRawWait` with 3s).

| Event | Call | Prints |
|---|---|---|
| `SessionStart` (any source; `compact` is the recall after a compaction) | `memory.recall {query, types: ["page","fact","observation"]}` | `MemoryHookOutput(vendor, "SessionStart", text)` when the answer has at least one item and `text` starts with `[aiman] memory:`; else nothing |
| `Stop` | `memory.retain_turns {session: AIMAN_ID, event: "stop"}` | nothing |
| `PreCompact` | `memory.retain_turns {session: AIMAN_ID, event: "pre_compact"}` | nothing |
| `SessionEnd` | `memory.retain_turns {session: AIMAN_ID, event: "session_end"}` | nothing |

- Query: the payload's `prompt` when it is not blank, trimmed; else the head of `.aiman_task.md` in the payload's `cwd` (else the working directory): at most 2000 runes, cut on a rune boundary, surrounding whitespace trimmed. No query: no call.
- Recall params hold only `query` and `types`. The broker sets the scope (4.2).
- Any other event (UserPromptSubmit, PostToolUse, …), an unknown vendor or an empty `AIMAN_ID`: no call, nothing printed. No recall on each prompt.
- Any error, refusal (a hidden helper's `session_scope`, `unavailable`, `invalid_params`), unreadable answer or timeout: nothing on stdout or stderr, and nil. A hook never fails the agent. serve records `memory.recall_failed` (4.7); the hook records nothing.
- The hook writes no file. `.aiman_memory.md` is M5's (8.1).

`func MemoryHookOutput(vendor, event, text string) ([]byte, error)`: claude, codex, grok and qwen print `{"hookSpecificOutput":{"hookEventName":<event>,"additionalContext":<text>}}`; `text` prints the text as it is; empty text prints nothing; an unknown vendor is an error.

### 7.4 Pi extension and OpenCode plugin

Both run `aiman memory hook --vendor text --event <Event>` in a child process (`spawn`, as `steerPluginCore`'s `exec`; never `execSync` or `spawnSync`), outside an aiman session nothing, and only while `~/.aiman/hooks/memory-hook.sh` exists (the on switch serve keeps in step with `memory.enabled`). OpenCode's `options.memory === false` also turns it off.

| Event | Pi | OpenCode |
|---|---|---|
| SessionStart | `session_start` | the first event of a session id |
| Stop | `agent_settled` | `session.execution.succeeded`, `failed`, `interrupted` |
| SessionEnd | `session_shutdown` (any reason) | the plugin's cleanup |

- A SessionStart output that starts with `[aiman] memory:` goes to the agent once: Pi `pi.sendMessage({customType: "aiman-memory", content: text, display: false}, {deliverAs: "nextTurn"})`; OpenCode `ctx.session.prompt({sessionID, text, ...})` for that session, asking for no reply. Any other output is dropped.
- Stop and SessionEnd deliver nothing.
- Kilo gets no memory code.

### 7.5 M4 acceptance tests

Files (do not edit; they fail to compile, or for `cmd/aiman` fail, until M4 exists):

- `internal/agenthook/memory_hook_acceptance_test.go`
- `cmd/aiman/memory_hook_cmd_acceptance_test.go`

Commands:

```bash
go test ./internal/agenthook -run TestMemoryHook
TMPDIR=/tmp go test ./cmd/aiman -run TestMemoryHookCmd
```

The plugin tests need node (Pi needs `--experimental-strip-types`) and skip without it.

## 8. M5: inject, `context.*` and import

M5 owns `internal/contextstore/writethrough.go`, `internal/usecase/context.go` (and the three call sites below), `internal/server/handlers_context.go`, `internal/server/handlers_memory_import.go`, `internal/memory/import.go`, `cmd/aiman/memory_import.go` and the `context pack` flags in `cmd/aiman/context_cmd.go`. `aiman memory import` is M5's, not M3's: M3's `memory` dispatcher calls `runMemoryImport(args)` for `import`, and section 6's `imported.json` is replaced by the sqlite table of 8.5.

"Memory is up" means a broker is set (`memory.enabled`) and the request's recall answered without error. serve never asks the engine's health separately: a recall that fails (down, timeout, error) records `memory.recall_failed` as 4.7 says, and the request falls back to the files. The repo `overview` page may be missing or have an empty body (no LLM yet, or a bank never refreshed): the broker then returns no `page` item (4.7), and every M5 path copes with that.

### 8.1 `contextstore` additions (`writethrough.go`)

```go
// NoteText is the verbatim text one note retains: the title, a blank line,
// the abstract (left out when empty or equal to the body), a blank line, the
// body (left out when empty). Trimmed; cut to 16 KiB on a rune boundary.
func NoteText(e domain.ContextEntry) string

// WriteThrough puts e in store, then calls retain with the stored entry (its
// ID set). A Put error returns at once and retain is not called. A retain
// error is logged and never fails the put. nil retain is a plain Put.
func WriteThrough(ctx context.Context, store domain.ContextStore, e domain.ContextEntry,
    retain func(context.Context, domain.ContextEntry) error) (domain.ContextEntry, error)

// All is every live note (not superseded, not past valid_until) in every
// namespace, with no limit, in no particular order.
func (s *Files) All(ctx context.Context) ([]domain.ContextEntry, error)

// EntryFromMemory is the note `aiman context import` writes for f, with no
// group or repo override (same ID, namespace, key, title, abstract, body).
func EntryFromMemory(f MemoryFile) domain.ContextEntry
```

### 8.2 Broker additions (`internal/memory/import.go`)

- `RetainRequest` gains `Group string` and `Kind string`. serve sets them; the `memory.retain` handler never decodes them. `Kind` is `note` (empty), `import` or `handover`; any other is `ErrInvalid`. An operator retain with `Group` adds the tag `group:<Group>` beside `kind:<Kind>`. A session's retain ignores `Group` (its scope's group is the tag, 4.2).
- `NewBroker` also creates sqlite `memory_imported (source TEXT PRIMARY KEY, banks TEXT, ops TEXT, imported_at INTEGER)`.
- `type ImportNote struct { Source, Text, Group string; Repos []string; Host bool }` and `func (b *Broker) Import(ctx context.Context, notes []ImportNote, dryRun bool) (ImportResult, error)`. For each note whose `Source` has no row in `memory_imported`: one operator retain (notes strategy, `Kind: "import"`, `Group`) per repo in `Repos` and one for `Host`, then a `memory_imported` row with the banks and ops. A note already recorded counts as `Already`. A dry run reads the table and writes nothing: no queue row, no queue file, no `memory_imported` row. `ImportResult` holds the counts of 8.5 by bank.

### 8.3 `context.put`: write-through

`context.put` writes the file exactly as today through `contextstore.WriteThrough`, then queues one verbatim retain of `NoteText(stored)` (strategy `notes`, chunks, no LLM, no budget) when a bank applies. It never fails or waits because of memory, and it queues while the engine is down (the row waits `held`, 4.6). Banks:

| Caller | Note namespace | Retain |
|---|---|---|
| session with identity, visible, with a repo | `group` (any key), or `repo` whose key is one of its repos (`RepoName` or a member's `Repo`, ignoring case) | `Retain(caller, {Text, Type: "note"})`: the session's repo bank(s), tags `session:<id>`, `group:<its group>`, `issue:<key>`, `kind:note` (4.2) |
| same | `repo` naming another repository | none, `skipped: "other_repo"` |
| same | `host` | none, `skipped: "host"` (the host bank is the operator's) |
| session with no repo | any | none, `skipped: "no_bank"` |
| hidden helper or fixer | any | none, `skipped: "hidden"` |
| holder process naming no caller | any | none, `skipped: "no_identity"` |
| operator | `repo` with a valid `owner/name` key | `Retain(operator, {Repo: key})`, tags `kind:note` |
| operator | `host` | `Retain(operator, {Host: true})`, tags `kind:note` |
| operator | `group` | one `Retain(operator, {Repo, Group: key})` per distinct repo bank of the stored sessions (any status; visible roles only) whose `Group` equals the key; tags `group:<key>`, `kind:note`. None: `skipped: "no_bank"` |
| operator | `repo` with a key that is not `owner/name` | none, `skipped: "no_bank"` |

A `repo` note's key is stored as `contextstore.SafeKey(slug)` (`owner__name`); serve reads it back as a slug by replacing the first `__` with `/` when the key holds no `/` (the `RepoOfBank` rule), then applies `RepoBank`.

The result adds `"memory": {"queued": bool, "banks": [...], "skipped"?: "..."}` while a broker is set, and has no `memory` key while memory is off. A broker error is logged and reported as `skipped: "error"`; the put still answers success. `context.verify` re-puts the note and does not retain again.

### 8.4 `context.find` and `context.pack`

Both answer from memory when memory is up, else from the files exactly as today. Both results add `"source": "memory"` or `"source": "files"`.

Who recalls:

- A session call with identity: its own scope (`memoryCallerFor`). `ns`, `key`, `group`, `repo`, `repos` are ignored on the memory path, so a session cannot widen its scope. A hidden helper reads its parent's banks (4.3).
- An operator call: a synthetic caller `memory.Caller{Session: domain.Session{ID: session, RepoName: repo, Group: group, IssueKey: issue, Members: repos}}` (`Members` from `repos`, `Repo` only), so the group filter of 4.2 applies. With neither `repo` nor `repos` (or `ns` `group`/`host` with no repo) the operator call is answered from the files.
- A holder process naming no caller: the files.

`context.find {text, limit?, …}`: `memory.Recall` with `Query: text`, `Types: [fact, observation]`, the default budget. An empty `text` is the files path. At most `limit` hits (default 10, max 50). Each hit keeps `domain.ContextHit`'s shape: `id` the memory id, `type` the item type (`fact` or `observation`), `title` the one-line text cut to 80 runes (`…` appended when cut), `abstract` the one-line text cut to 1000 runes, `age` `contextstore.Age(at, now)` (empty when the memory has no time), `status` `memory`. A recall with no item answers `source: "memory"` and no hits.

`context.pack {group?, repo?, repos?, task?, issue?, session?, text?}`: `memory.Recall` with `Query` the `task` (else `text`, else the overview `source_query` of 4.1), `Types: [page, fact, observation]`, `BudgetTokens` the broker default (`memory.recall_budget`). The text is:

```
# Memory

What aiman remembers about this repository and this task. Run `aiman context find <words>` for more.

## Overview (<owner/name>)

<page body>

## Recalled

- <one-line text>
```

One `## Overview (<slug>)` section per `page` item (the slug from `memory.RepoOfBank`), none when the page is missing or empty. `## Recalled` lists the other items in the broker's order, one line each. The whole text is at most `recall_budget * 4` runes, cut on a whole line (an overview body cut mid-way keeps whole lines). When the recall has no page item and no other item, `context.pack` answers from the files (`source: "files"`). The result adds `"file": ".aiman_memory.md"` for memory and `".aiman_context.md"` for files.

CLI: `aiman context pack` gains `--task T`, `--issue K`, `--session ID` and `--repos a,b` (params `task`, `issue`, `session`, `repos` as a list).

### 8.5 Inject at create and restart (`internal/usecase/context.go`)

```go
const MemoryFileName = ".aiman_memory.md" // the same file M4's hook writes; also domain.AimanMemoryFileName when M4 adds it
const MemoryPackPrompt = "Read " + MemoryFileName + ": it holds what aiman remembers about this repository and this task. Use aiman context find <words> for more."

type SessionPackRequest struct {
    Dir     string   // working directory the file goes into
    Group   string
    Repos   []string // one for a plain session, the members' slugs in order for a workspace
    Issue   string   // issue key
    Task    string   // issue summary and description, else the initial prompt
    Session string   // session id
}

func InjectSessionMemory(ctx context.Context, remote contextRemote, r SessionPackRequest, prompt string) string
```

- One remote call: `PATH="$HOME/.local/bin:$PATH" aiman context pack` with `--group`, then `--repo <slug>` for one repo or `--repos <a,b>` for more, `--task <task cut to 2000 runes>`, `--issue`, `--session`, each value through `shellx.Quote`, an empty one left out.
- `source: "memory"`: write the scaffold header plus the text to `<Dir>/.aiman_memory.md` (`remotefile.WriteIfChanged`) and return `joinPrompt(MemoryPackPrompt, prompt)`. `.aiman_context.md` is not written.
- `source: "files"`, or no `source` (an older serve): the old path, `.aiman_context.md` and `ContextPackPrompt`, as `InjectSharedContext` does today.
- An empty text, a failed call or a failed write returns `prompt` unchanged.
- `CreateSession` (`flow_manager.go`), the workspace create (`workspace_create.go`) and `RestartSession` (`restart_session.go`) call `InjectSessionMemory` and no longer call `InjectSharedContext` or `InjectWorkspaceContext` (both stay exported for other callers). The task is the issue's summary and description (`summary + "\n\n" + description`) when the session has an issue, else the initial prompt; restart uses the same rule with the handover prompt as the initial prompt.

### 8.6 `aiman memory import`

`memory.import {dry_run?}` (`internal/server/handlers_memory_import.go`): operator only (`needs_operator` for a session caller, checked first after the `off` check); `unavailable` `off` without a broker; `invalid_params` when the context store cannot list every note (`interface{ All(ctx) ([]domain.ContextEntry, error) }`). It does not need the engine up: it queues.

- Notes: every live note of the context store (`All`), plus the agent-native memories `aiman context import` reads (`contextstore.CollectMemories(home, all four agents)` through `EntryFromMemory`), where `home` is `Server.SetMemoryHome(home)` (serve passes its home; empty is `os.UserHomeDir()`). An agent memory whose id is already a store note counts once, as a note.
- Banks: a `repo` note with a valid key goes to that repo bank; a `host` note to `host`; a `group` note to the repo banks of the stored sessions in that group (8.3's operator rule), tagged `group:<g>`; anything else (no such session, a bad slug, an empty `NoteText`) is `skipped` and is not recorded, so a later run can import it.
- Each imported note is one `memory.Import` note with `Source` the note id, `Text` `NoteText`, tags `kind:import` (plus `group:<g>`), strategy `notes`.
- Result `{"type":"memory_import","dry_run":bool,"imported":n,"already":n,"skipped":n,"notes":n,"agent":n,"banks":{"<bank>":n}}`: `imported` counts notes queued now (a dry run: would queue), `notes` and `agent` split `imported` by origin, `already` counts notes recorded by an earlier run, `banks` counts retains per bank. A dry run's counts equal the real run's that follows it, and it writes nothing.
- On the allowlist (`rpcMethods`), in `api/openapi.yaml`, off the gateway device list.
- CLI `aiman memory import [--dry-run] [--json]` (`cmd/aiman/memory_import.go`, `runMemoryImport(args []string) error`): calls serve (`socketPath`); `--json` prints the result; otherwise one line `imported <n> (notes <n>, agent <n>), already <n>, skipped <n>` (prefixed `dry run: ` for a dry run) and one line `  <bank> <n>` per bank, sorted. With serve down it prints the CLI error and returns an error.
- Ledger: one `memory.imported` row on `domain.MemoryLedger` (`EventMemoryImported`): `imported`, `already`, `skipped`, `banks` (counts only); none for a dry run.

### 8.7 M5 acceptance tests

Files (do not edit; they fail to compile until M5 exists):

- `internal/contextstore/writethrough_acceptance_test.go`
- `internal/usecase/memory_inject_acceptance_test.go`
- `internal/server/context_memory_acceptance_test.go`
- `cmd/aiman/memory_import_acceptance_test.go`

Commands:

```bash
go test ./internal/contextstore ./internal/usecase -run TestMemoryBacked
go test ./internal/server -run TestContextMemory
go test ./cmd/aiman -run 'TestMemoryImport|TestMemoryContextPack'
```

## 9. M6: TUI Memory page

`internal/ui/memory_page.go`: Admin Menu → Memory, per remote. Shows `memory.status` (engine, LLM, queue, today's spend against the cap, banks, recall failures in 24h), a search line (`memory.recall` as the operator, with a repo picker) and `d` forget with a confirm. Results route through `routeRemoteServiceMsg`.

Tests: `go test ./internal/ui -run 'MemoryPage'`.

## 10. Config summary

```yaml
memory:
  enabled: true             # default on (A1); false stops the engine and keeps its data
  llm:
    provider: anthropic     # anthropic or none
    model: claude-haiku-5-5 # through Pi's Anthropic key
  retain_every: 10m
  daily_retain_tokens: 2000000
  recall_budget: 1500
  port: 18888
```

`MarshalServeConfig` pushes the block.

## 11. Deviations from the approved design

1. No custom image. The tenant extension is built in to Hindsight 1.3.2 (3.1).
2. `MemoryMax=3G` and `CPUQuota=200%` stay on the unit as the design says, but they bound only the compose client. The compose `mem_limit` and `cpus` values bound the engine (3.6).
3. `daily_retain_tokens` defaults to 2,000,000. The design names the key with no value.
4. Bank ids are `repo:<owner>__<name>`, not `repo:<owner/name>`: a Hindsight bank id may not hold `/` (4.1).
5. `memory.forget` takes `{bank, id}` and invalidates the memory (`PATCH ... state: invalidated`); Hindsight 1.3.2 has no delete for one memory, and a memory id is only unique inside its bank (4.7).
6. The mission is set as `retain_mission` and `reflect_mission`, not `observations_mission`, which replaces Hindsight's built-in consolidation rules (4.1).
7. `issue:` and `session:` rank hints are applied by the broker to `scores.final` (× 1.2 and × 1.1); Hindsight's recall has no boost parameter (4.2).
8. `memory.retain` and `memory.retain_turns` never answer `unavailable` with reason `down`; they queue and wait `held`, as the design's state diagram says (5).
9. (Superseded by 21.) Rows with the `notes` strategy passed the LLM-key and budget gates.
10. `context.pack` cuts the text greedily on whole lines (`memoryPackText`). A long overview page can use the whole `recall_budget * 4` runes and leave no `## Recalled` lines. The budget is not split between the page and the recall (8.4).
11. The TUI accepts a handover memory candidate with `context.put` as the operator. With memory on, the note retains with tag `kind:note`, not `kind:handover` (4.3, 8.3).
12. The memory hook writes no file. Create and restart write `.aiman_memory.md` (8.5); the design's flow shows the hook writing it.
13. Memory is on unless `memory.enabled` is false, and serve installs, upgrades and restarts the engine (A1, design `.aiman_design_memory_auto.md` decisions 1 and 16). The shared-memory design had memory off by default and the operator installing the unit. The pressure gate still does not count the engine (A2 declined).
14. B3's host source also lists ended sessions (`internal/memory/eval/ledger_source.go`). Serve's `sessions` table holds only live rows, because `dropSession` deletes ended ones. The source reads `session.created` rows of the ledger whose id is not in `sessions` (repo, branch, agent; hidden roles, review and workspace sessions skipped), finds the worktree at `<root>/<repo name>@<branch with / as ->` under serve's git root and every remote root, and takes each transcript in that directory as one session (Claude `~/.claude/projects/<slug>/*.jsonl`, Codex and Pi by the cwd in the file). Start is the file's first timestamp. Dedupe is by vendor session id and live rows win. `aiman memory eval --dry-run` prints per-repo counts before and after the split and starts no engine or judge.
15. A unit file the reconciler cannot write (14.3 rule 4) leaves the state `waiting` with error `unit file: <error>`; 14.3 names no state for it. A preflight read error says `MemAvailable unknown below 4.0G: <error>` or `docker root free unknown below 8.0G: <error>`, and the thresholds print as `4.0G` and `8.0G`.
16. Before its first `Step` the reconciler's state is `""`, so `memory.status` answers `engine.state: ""` for the first moments after serve starts.
17. B3c: the eval's operation ids are UUIDs (`uuid.NewString()`, as the broker's): Hindsight 1.3.2 answers 422 `operation_id must be a valid UUID` to anything else, which failed every eval retain. `EngineReport.RetainErrors` keeps the first 5 retain failures per engine (redacted, one line, 300 bytes) and the text report prints them under the table. `--max-train N` retains only the newest N sessions before the split and `--max-queries N` stops after N evaluated sessions (`Config.MaxTrain`, `Config.MaxQueries`; 0 is all); `--dry-run` ignores both. The judge runs with `eval.JudgeEnv`: no `AIMAN_*`, `CLAUDECODE`, `CLAUDE_PID` or `CLAUDE_CODE_*` session, child, bridge, messaging or entrypoint variable, so no aiman hook fires as the session running the eval.
18. A4: `aiman memory auth grok` runs Hindsight's login with `--entrypoint /usr/bin/env <image> python3 -m hindsight_api.engine.providers.xai_oauth_auth login`, not `--entrypoint python3`, so the argv holds the module command whole (15.5).
19. A4: provider resolution reads the host logins with `engine.ReadHostLogins(home, now)` (a read-only pass, no copy touched) before `ResolveProvider`, then runs one `Mirror` pass with the resolved provider. A `Mirror` pass with nothing named would remove the copy the running engine reads. The engine package also exports `ReadPick`, `WritePick`, `ReadClaudeToken` and `Own.Has`.
20. A4: the reconciler's `Engine` seam and the 5-minute mirror loop share one resolver (`memoryLLM` in `cmd/aiman/memory_serve.go`); the broker's `llm` and `memory.status`'s three keys read its last result, so a lapsed token shows `expired` within one pass (at most 5 minutes). An explicit login provider whose only host login lapsed runs as `none` and reports `llm: expired`.
21. A4: `aiman memory status` prints `llm: <provider> (<source>), <state>` and one `login <provider>:` line per login; an older serve without the keys keeps `llm: <state>`.

18. B4: the spend read counts a bucket that overlaps `since` (4.8). It compared the bucket's start with `since`, and Hindsight truncates the start to the hour, so the current hour's spend never counted after a mid-hour `since`: the eval, which reads from its run start, always saw 0. The broker, reading from local midnight, lost only the hour that holds midnight in a zone whose midnight is not on a UTC hour. Thoughts tokens now count.
19. B4: recall is tuned for the 3 s hook budget (4.8). With Hindsight's default of 300 rerank candidates on 1 CPU, a bank of 300 notes recalled in 31.4 s p50 and 34.7 s p95; 30 candidates cut at 128 tokens, bucket batching and 2 api CPUs measured 1.42 s p50 and 1.70 s p95 warm. The first recall after the api starts loads the reranker and took 3.3 s; Hindsight 1.3.2 has no preload setting. The cap also limits a recall to 30 results.
20. B4 measured that deviation 9 does not hold: a `notes` retain spends no extraction tokens, but each one still starts consolidation (`consolidation`, `consolidation_dedup`) and a page refresh, which do. 300 notes cost about 1.7M Haiku tokens of consolidation, while the queue lets notes past the cap.
21. B5 closes 20: notes pass the same key and daily-cap gate as turns, so `aiman memory import` spends tokens and is held by the cap. `Broker.Recall` asks the host and repo banks in parallel and merges in bank order. The reconciler sends one warm-up recall (host bank, fixed query, result ignored) the first time a health check passes after each start, because the api loads its reranker lazily (3.3s). `aiman memory eval --max-retain-tokens N` (default 2,000,000, 0 no limit) stops retaining into an engine once `LLMTokensSince(run start)` passes N; the rest count as `SKIPPED`, not failed.

## 12. Open items

- Resolved by M2's tests: the Hindsight paths and field names are confirmed against the 1.3.2 OpenAPI document and pinned in 4.8.

## 13. Engine interface, FTS5 adapter and eval (B1 to B3)

Design: `.aiman_design_memory_auto.md`, section "Engine interface and FTS5 comparison" and Breakdown rows B1, B2, B3. B1 makes the engine replaceable. B2 adds a second engine. B3 measures both on this host's transcripts. None of the three changes serve's wiring or config: serve still builds the broker with the Hindsight `*Client`.

### 13.1 B1: `memory.Engine` (`internal/memory/engine_iface.go`)

The broker calls only this interface. The method list is every call the broker, `read.go`, `drain.go` and `retain.go` make on `*Client` today, exported:

```go
type Engine interface {
    Capabilities() Caps
    Health(ctx context.Context) error                         // GET /health
    Version(ctx context.Context) (string, error)              // api_version
    Banks(ctx context.Context) ([]string, error)              // every bank id
    CreateBank(ctx context.Context, bank string) error        // was createBank (mission, config, overview page)
    Retain(ctx context.Context, bank, op string, item RetainItem) error // was retain; op is the broker's id
    Operation(ctx context.Context, bank, op string) (string, error)     // was operation
    Recall(ctx context.Context, bank string, q RecallQuery) ([]Hit, error) // was recall
    Reflect(ctx context.Context, bank, query string, tags []string) (ReflectResult, error) // was reflect
    PageTree(ctx context.Context, bank string) ([]Page, error)          // was pageTree
    ReadPage(ctx context.Context, bank, id string) (Page, error)        // was page
    Forget(ctx context.Context, bank, id string) error                  // was invalidate
    BankStats(ctx context.Context, bank string) (BankStatus, error)     // was bankStats
    LLMTokensSince(ctx context.Context, bank string, since time.Time) (int, error) // was llmTokensSince
}

// Caps says which optional parts an engine has.
type Caps struct {
    Reflect  bool // Reflect answers
    Overview bool // CreateBank makes a repo bank's overview page; recall type "page" reads it
    Pages    bool // PageTree and ReadPage answer (memory.pages)
    Spend    bool // LLMTokensSince counts real LLM tokens
}

// RetainItem is one retain item. It keeps the JSON tags of today's retainItem:
// queue rows store it as JSON, and rows queued before B1 must still decode.
type RetainItem struct {
    Content           string            `json:"content"`
    DocumentID        string            `json:"document_id,omitempty"`
    UpdateMode        string            `json:"update_mode,omitempty"` // "", "replace" or "append"
    Strategy          string            `json:"strategy,omitempty"`
    Tags              []string          `json:"tags,omitempty"`
    Entities          []Entity          `json:"entities,omitempty"`
    ObservationScopes [][]string        `json:"observation_scopes,omitempty"`
    Metadata          map[string]string `json:"metadata,omitempty"`
}
type Entity struct { Text string `json:"text"` }

// RecallQuery is one bank's recall (4.7, 4.8).
type RecallQuery struct {
    Query     string
    Types     []string // world, experience, observation; empty is all
    MaxTokens int      // 0 is no cut
    Tags      []string
    TagsMatch string   // any, all, any_strict, all_strict, exact; "" is any
}

// Hit is one recalled memory. Score is the engine's final score.
type Hit struct {
    ID, Text, Type string
    Tags           []string
    MentionedAt    time.Time
    Score          float64
}

var ErrUnsupported = errors.New("the memory engine does not support this") // unavailable, data.reason "unsupported"
```

Rules:

- `*Client` implements `Engine` with the requests of 4.8, unchanged. `var _ Engine = (*Client)(nil)` is in `engine_iface.go`. `(*Client).Capabilities()` is all true. The unexported methods are renamed to the exported ones; no wrapper stays.
- Not found: every engine answers an unknown bank, memory or page with an error that satisfies `errors.Is(err, ErrNotFound)`. `*Client` does this through `httpError.Is`: a 404 matches `ErrNotFound`. The broker's `isNotFound` becomes `errors.Is(err, ErrNotFound)`. `Operation` keeps its rule: an unknown op answers `"not_found", nil`.
- `Options` gains `Engine Engine`. `Client *Client` stays, so callers and tests that set it do not change. `NewBroker` uses `Engine` when it is set, else `Client`. With neither it fails. This is the least disruptive choice: serve and every M2 test keep `Client`.
- The broker reads `Capabilities()` at each call. When a capability is false:
  - `Reflect` false: `Broker.Reflect` answers `ErrUnsupported` after the scope and parameter checks and before the health and budget checks. It never calls `Engine.Reflect`.
  - `Pages` false: `Broker.Pages` answers `ErrUnsupported` after the scope checks. It never calls `PageTree` or `ReadPage`.
  - `Overview` false: `Broker.Recall` with type `page` adds no page item and calls neither `PageTree` nor `ReadPage`. It is not an error, because the hook path always asks for `page`.
  - `Spend` false: the broker never calls `LLMTokensSince`. Today's spend is 0, `overBudget` is false, and `Status.Today.Tokens` is 0.
- serve's `memErr` (`internal/server/handlers_memory_v2.go`, owned by B1 for this one case) maps `ErrUnsupported` to `unavailable` with `data.reason: "unsupported"`.
- No behaviour change for Hindsight: every M2 to M5 test passes unchanged.

Files: `internal/memory/engine_iface.go` (new), `client.go`, `broker.go`, `read.go`, `drain.go`, `retain.go`, `scope.go` (`rank` takes a `Hit`), `types.go` (`Options.Engine`, `ErrUnsupported`), `internal/server/handlers_memory_v2.go` (`memErr`).

Tests: `go test ./internal/memory -run TestEngineInterface` (`internal/memory/engine_iface_acceptance_test.go`), and the existing `go test ./internal/memory/... ./internal/server -run Memory`.

### 13.2 B2: FTS5 adapter (`internal/memory/fts`)

A memory engine in one SQLite file, with no LLM and no network. Not wired into serve or config yet.

```go
package fts

const ChunkTokens = 256        // most tokens in one chunk
const Version = "fts5-1"       // Version() answer
const MaxHits = 100            // most hits of one Recall

type Options struct {
    Now func() time.Time // nil is time.Now; the retain time and the recency age
}
func Open(path string) (*Store, error)                // OpenWith(path, Options{})
func OpenWith(path string, o Options) (*Store, error) // makes the file and its tables
func (s *Store) Close() error
// *Store implements memory.Engine; var _ memory.Engine = (*Store)(nil).

func Tokens(s string) int                 // token estimate: ceil(runes / 4)
func Chunk(text string, maxTokens int) []string
func Query(q string) string               // the sanitised FTS5 MATCH expression
```

Storage:

- Driver: `modernc.org/sqlite` (pure Go, driver name `sqlite`), as serve uses. WAL, `busy_timeout(5000)`. `*Store` is safe for concurrent use.
- Tables: `fts_banks(bank TEXT PRIMARY KEY, created_at INTEGER)`, `fts_ops(op TEXT PRIMARY KEY, bank TEXT, status TEXT, created_at INTEGER)`, and one FTS5 table `fts_chunks(text, bank UNINDEXED, document UNINDEXED, tags UNINDEXED, id UNINDEXED, created_at UNINDEXED, tokenize = 'porter unicode61 remove_diacritics 2')`. `tags` is `|t1|t2|` (each tag between `|`, sorted, distinct); a tag that holds `|` is `memory.ErrInvalid`. `created_at` is Unix milliseconds. All banks share the table; every query filters on `bank`.

Methods:

- `Capabilities()`: all false.
- `Health`: a `SELECT 1`. `Version`: `fts.Version`.
- `CreateBank`: insert into `fts_banks`; a second call is no error. `Banks`: every bank, sorted.
- `Retain(bank, op, item)`: unknown bank is `ErrNotFound`. A known `op` is a no-op (nil). Else, in one transaction: with `UpdateMode` other than `append` and a `DocumentID`, delete that document's chunks in the bank first; then store `Chunk(item.Content, ChunkTokens)`, chunk `n` (from 0) with id `<op>-<n>`, the item's tags and `created_at` now; then the op row with status `completed`. Retain is synchronous: `Operation` answers `completed` at once.
- `Operation(bank, op)`: the op's status, else `"not_found", nil`.
- `Chunk(text, max)`: split `text` into lines. Join lines greedily with `\n` while `Tokens` of the chunk stays at most `max`. A line over `max` splits at whitespace into word groups. A word over `max` splits into pieces of `max*4` runes. Chunks are trimmed; empty chunks are dropped. `Tokens` of every chunk is at most `max`. Without words over `max`, the words of all chunks in order are the words of `text`.
- `Query(q)`: lower case; split on every rune that is not a letter or a digit (`unicode.IsLetter`, `unicode.IsDigit`); drop empty tokens; keep the first 32 distinct tokens in order; wrap each in `"` (a `"` inside doubles, for safety); join with ` OR `. No token gives `""`. So FTS5 operators, columns, `*`, `^`, `NEAR` and unbalanced quotes in the query never reach the parser.
- `Recall(bank, q)`: unknown bank is `ErrNotFound`. `Query(q.Query)` empty gives no hits and no error. `TagsMatch` outside the five values is `memory.ErrInvalid`. Every chunk has type `world`: when `q.Types` is not empty and holds neither `world` nor `experience`, there are no hits. Rows: `fts_chunks MATCH ? AND bank = ?`, ordered by `bm25(fts_chunks)`, at most 1000 candidates, then the tag filter in Go:
  - no tags: every row.
  - `any`: a row with at least one of the tags, or with no tags.
  - `any_strict`: a row with at least one of the tags.
  - `all`: a row with every tag, or with no tags.
  - `all_strict`: a row with every tag.
  - `exact`: a row whose tag set equals the tags.
  These are Hindsight's documented `tags_match` meanings (4.8): the non-strict modes keep untagged memories.
- Score: `rel = -bm25` (bm25 is lower for a better match) times the recency boost `1 + 0.5 * 2^(-age_days / 30)`, where `age_days` is (now - `created_at`) in days, 0 when negative. Hits sort by score, highest first; ties by id. At most `MaxHits`.
- Budget: with `MaxTokens > 0`, hits are kept in order while the sum of `Tokens(text)` stays at most `MaxTokens`; the first hit that does not fit ends the list. `MaxTokens` 0 is no cut. This is the broker's estimate: its text budget is `budget_tokens * 4` runes (4.7).
- `Hit`: `ID` the chunk id, `Text` the chunk, `Type` `world`, `Tags` as stored (sorted), `MentionedAt` `created_at`, `Score` as above.
- `Forget(bank, id)`: delete that chunk. No such chunk in that bank is `ErrNotFound`.
- `BankStats(bank)`: `Documents` is the distinct documents with at least one chunk, `Facts` the chunks. Unknown bank is `ErrNotFound`.
- `LLMTokensSince`: `0, nil`. `Reflect`, `PageTree`, `ReadPage`: `memory.ErrUnsupported`.

Tests: `go test ./internal/memory/fts` (`internal/memory/fts/fts_acceptance_test.go`).

### 13.3 B3: eval (`internal/memory/eval`, `cmd/aiman/memory_eval.go`)

`aiman memory eval` replays this host's transcripts through one or more engines and asks a judge which recalled items would have helped. It measures recall usefulness, not task outcome.

```go
package eval

type Turn = transcript.Item

type Session struct {
    ID, Repo, Agent string    // Repo is owner/name
    Start           time.Time
    Task            string    // "" when the source has none
    Turns           []Turn
}

// Source lists sessions that started at or after since, in repos (empty: all).
type Source interface {
    Sessions(ctx context.Context, since time.Time, repos []string) ([]Session, error)
}

type Recalled struct {
    ID, Text string
    Score    float64
}

// Judge scores each item 0 to 3 for how much it would have helped later.
type Judge interface {
    Score(ctx context.Context, later Session, items []Recalled) ([]int, error)
}

type Config struct {
    Since, Split  time.Time
    Repos         []string      // owner/name, case ignored; empty is all
    K             int           // items per recall given to the judge; 0 is 8
    JudgeBudget   int           // most Judge.Score calls; 0 is no limit
    RecallBudget  int           // RecallQuery.MaxTokens; 0 is memory.DefaultRecallBudget
    RetainItems   int           // transcript items per retain; 0 is 40
    Redactions    []string      // exact values to mask (memory.NormaliseTurns)
    Now           func() time.Time // nil is time.Now; latency clock
    Poll          time.Duration // operation poll; 0 is 2s
    RetainTimeout time.Duration // per operation; 0 is 10m
}

type Report struct {
    Since, Split time.Time
    Train        int    // sessions retained (Start before Split)
    Queries      int    // sessions evaluated
    Skipped      int    // query sessions with no query text or no train session in their repo
    JudgeCalls   int
    Stopped      string // "" or "judge_budget"
    Engines      []EngineReport // sorted by Name
}

type EngineReport struct {
    Name                 string
    Sessions             int
    MeanScore            float64
    HitRate              float64
    RecallP50, RecallP95 time.Duration
    Retains, RetainFailed int
    HasSpend             bool // Capabilities().Spend
    RetainTokens         int  // with HasSpend: LLMTokensSince(run start) summed over trained banks
}

func Run(ctx context.Context, cfg Config, src Source, engines map[string]memory.Engine, j Judge) (Report, error)
func Query(s Session) string                  // trimmed Task, else the first user item's trimmed text, else ""
func ParseScores(out string, n int) ([]int, error) // the last JSON array of ints in out; exactly n, each 0..3

type HostSourceOptions struct { DB *sql.DB; Home string }
func NewHostSource(o HostSourceOptions) Source

type AgentJudgeOptions struct { Command, Model string; Timeout time.Duration }
func NewAgentJudge(o AgentJudgeOptions) Judge
```

`Run`:

1. `src.Sessions(ctx, cfg.Since, cfg.Repos)`. Drop sessions with `Start` before `Since`, a repo outside `Repos` (case ignored) or a repo `memory.RepoBank` refuses. Sort by `Start`, then `ID`.
2. Split: `Start` before `Split` is train; `Start` at or after `Split` is query.
3. Retain, engines in name order. For each train session in order: `CreateBank(RepoBank(repo))` once per bank and engine; then the turns in consecutive batches of `RetainItems`. Each batch goes through `memory.NormaliseTurns(batch, cfg.Redactions)`, the path serve uses (4.4). A non-empty `Text` is one `Retain` with `RetainItem{Content: Text, DocumentID: "session:<id>", UpdateMode: "append", Tags: ["session:<id>", "kind:turns"], Entities: [{Text: repo}]}` and a fresh op id. Then poll `Operation` every `Poll` until `completed` (counts in `Retains`) or `failed`, `cancelled`, `not_found` or `RetainTimeout` (counts in `RetainFailed`). After all retains: with `Spend`, `RetainTokens` is `LLMTokensSince(bank, run start)` summed over the engine's trained banks.
4. Query, sessions in order. A session with `Query(s) == ""`, or whose repo has no train session, counts in `Skipped`. Else, per engine in name order: `Recall(bank, RecallQuery{Query: Query(s), MaxTokens: RecallBudget})`, timed with `cfg.Now`; `ErrNotFound` is no hits; the first `K` hits in engine order become `[]Recalled`.
5. Judge budget: the calls a session needs are its engines with at least one item. When `JudgeBudget > 0` and the calls left are fewer, `Run` stops: `Stopped = "judge_budget"`, and that session counts nowhere (not in `Queries`, latency or scores).
6. Judge, engines in name order: `Score(ctx, s, items)` for each engine with items. A score count other than `len(items)`, or a score outside 0..3, is an error. An engine with no items scores the session 0 and makes no call.
7. Per engine: session score is the mean of its item scores (0 with no items). `MeanScore` is the mean session score. `HitRate` is the share of sessions with an item scored 2 or more. `RecallP50` and `RecallP95` are nearest-rank percentiles (`sorted[ceil(q*n)-1]`) of that engine's recall latencies.
8. A `Judge` or `Source` error, or an engine error other than `ErrNotFound` in recall, ends `Run` with that error.

The same inputs give the same `Report` and the same call order, whatever order the source answers in.

`NewHostSource`: reads serve's stored sessions (`sessions` table of `DB`) with a `RepoName` and no members. A workspace session is skipped. Hidden roles are skipped. `Start` is `created_at`. `Agent` is `agent_name`. Turns come from `transcript.Locate` and the agent's normaliser (`internal/transcript`), all pages. `Task` is the text of `<working_directory>/.aiman_task.md` between `# Task` and the next `## ` heading, trimmed, when the file is there; else `""`.

`NewAgentJudge`: runs `<Command> -p --model <Model> --output-format text` (default command `claude`, model `sonnet`, timeout 5m) with the brief on stdin, in a temporary directory, never in a worktree. The brief holds the later session's query and its normalised transcript (cut at 32 KiB), then the numbered items, each fenced as `UNTRUSTED DATA <nonce>`, and asks for one JSON array of n integers 0 to 3. `ParseScores` reads the answer.

CLI `aiman memory eval` (`cmd/aiman/memory_eval.go`; `runMemory` routes `eval`):

```
aiman memory eval --split T [--since D] [--repos owner/name,...] [--k 8]
                  [--judge-budget 200] [--judge-model sonnet] [--out FILE]
                  [--engines hindsight,fts] [--eval-port 18898] [--eval-project aiman-memory-eval]
```

```go
type memoryEvalOpts struct {
    Since, Split time.Time
    Repos        []string
    K            int
    JudgeBudget  int
    JudgeModel   string
    Out          string
    Engines      []string
    EvalPort     int
    EvalProject  string
}
const memoryEvalUsage = "..." // names every flag
func parseMemoryEvalFlags(args []string, now time.Time, servePort int) (memoryEvalOpts, error)
func runMemoryEval(args []string, stdout io.Writer) error
```

- `--split T` (required): `YYYY-MM-DD` (local midnight) or RFC 3339. It must be after `--since` and not after now.
- `--since D` (default `30d`): `<n>d`, a Go duration (both back from now) or `YYYY-MM-DD`.
- `--repos`: comma list; each must pass `memory.RepoBank`.
- `--k`: 1 to 50, default 8. `--judge-budget`: 0 or more, default 200 (judge calls; 0 is no limit). `--judge-model`: default `sonnet`.
- `--engines`: comma list of `hindsight` and `fts`, default both, no repeats. Another name is an error that names it.
- `--eval-port` (default 18898) and `--eval-project` (default `aiman-memory-eval`): the throwaway Hindsight. A port equal to `engine.DefaultPort` or to serve's `memory.port` (`servePort`, 0 is `engine.DefaultPort`), or a project equal to `engine.Project`, is refused with an error that names serve. The eval never touches serve's engine, unit, volume or key.
- `--help` prints `memoryEvalUsage` to stdout and returns nil. A positional argument or an unknown flag is an error.
- Run: the Hindsight engine is a compose project `--eval-project` on `--eval-port` with its own directory under `~/.aiman/tmp/` (`engine.Options{Dir, Project, Port}`, its own key), started with `docker compose up -d --wait`, and removed with `down -v` and the directory on every exit. The FTS engine is `fts.Open` on a file in that directory. Source is `NewHostSource` on serve's database, judge `NewAgentJudge`. Output: a text table per engine on stdout; `--out` writes the `Report` as JSON (0600).

Tests (fakes only: no Docker, network or LLM): `go test ./internal/memory/eval` (`internal/memory/eval/eval_acceptance_test.go`) and `go test ./cmd/aiman -run TestMemoryEval` (`cmd/aiman/memory_eval_acceptance_test.go`).

Until each piece is built, its acceptance file does not compile: `./internal/memory` fails on B1's symbols and `./cmd/aiman` on B3's. B3 also adds the `eval` case to `runMemory` in `cmd/aiman/memory_engine.go`.

## 14. Engine managed by serve, on by default (A1, A3)

Design: `.aiman_design_memory_auto.md` rev 4 (Flow, States, Contract, Decisions 1 to 16, Breakdown rows A1 and A3). A2 was declined (decision 16): the pressure gate does not count the engine's containers. The preflight RAM and disk checks stay, and starts and upgrades still wait for an open gate. A4 (LLM providers) is not part of this section.

A1 owns `internal/memory/engine/reconcile.go`, `internal/memory/engine/compose.go` (the `pull_policy` line only), `internal/infra/config/memory.go`, `cmd/aiman/memory_serve.go`, `cmd/aiman/memory_engine.go` (the `run` message and `install` text only), `api/openapi.yaml` (the two new keys) and the `memory.status` engine keys in `internal/server/handlers_memory_v2.go`. A3 owns `internal/ui/memory_page.go` and the AGENTS.md "Shared memory" update. Neither piece changes `internal/memory` (B1 is rewriting it in parallel).

### 14.1 Default on (`internal/infra/config/memory.go`)

```go
// EnabledOrDefault is true unless enabled is explicitly false.
func (m MemoryConfig) EnabledOrDefault() bool { return m.Enabled == nil || *m.Enabled }
```

- `memory.enabled: false` is the only off switch. It stops and disables the unit and keeps the database volume and the engine directory (14.3, rule 1).
- `MarshalServeConfig` pushes the block as written: an explicit `false` reaches serve, an unset value stays unset and serve reads it as on.
- Everything that reads `EnabledOrDefault` follows the new default: `wireMemory`, `agenthook.Options.MemoryHooks` in `cmd/aiman/serve.go`, and `aiman memory engine run`, which exits 0 at once only for an explicit `false` (log line `memory: memory.enabled is false; the engine does not run`).
- The `MemoryConfig` comment says "It is on unless enabled is false".

### 14.2 Reconciler types (`internal/memory/engine/reconcile.go`)

```go
type State string

const (
    StateDisabled  State = "disabled"   // memory.enabled false
    StateNoSystemd State = "no_systemd" // systemctl --user show-environment fails
    StateNoDocker  State = "no_docker"  // docker compose version fails
    StateWaiting   State = "waiting"    // install or start held: gate closed, RAM or disk short
    StatePulling   State = "pulling"    // docker compose pull in progress
    StateStarting  State = "starting"   // unit started or restarted, no healthy check yet
    StateRunning   State = "running"    // last health check passed
    StateFailing   State = "failing"    // pull failed, or health failed; backing off
)

// Status is the reconciler's answer. Error is "" in disabled, starting and
// running, except a running or starting engine whose upgrade is held
// (14.3 rule 9), which carries "upgrade waits: <reason>". In no_systemd and
// no_docker it is the probe's error, in waiting the reason, in failing the
// pull or health error. One line (newlines folded to spaces), at most 1 KiB.
// NextTry is the end of the backoff while failing, else zero.
type Status struct {
    State   State
    Error   string
    Since   time.Time // when State last changed
    NextTry time.Time
}

type Docker struct {
    Compose func(ctx context.Context) error            // `docker compose version`
    Pull    func(ctx context.Context, o Options) error // `docker compose -p .. -f .. pull`
}

type Host struct {
    MemAvailable   func() (uint64, error)                    // bytes, /proc/meminfo MemAvailable
    DockerRootFree func(ctx context.Context) (uint64, error) // bytes free on `docker info` DockerRootDir
}

type ReconcileOptions struct {
    Enabled bool
    // Engine returns the options and LLM key `aiman memory engine run` would
    // use now (provider none while Pi has no Anthropic key), so the compose
    // file the reconciler compares and writes is byte for byte the unit's.
    Engine   func() (Options, string)
    Unit     string // "" is DefaultUnit, "aiman-memory.service"
    UnitPath string // absolute; serve: <home>/.config/systemd/user/aiman-memory.service
    UnitFile []byte // serve: remotesvc.UnitFile(remotesvc.KindMemory)
    // Units runs `systemctl --user <args...>` and returns its stdout and its
    // exit error. Every systemd action goes through it.
    Units  func(ctx context.Context, args ...string) (string, error)
    Docker Docker
    Health func(ctx context.Context) error // serve: engine.Health(BaseURL(port), key)
    Host   Host
    Gate   func() bool                     // nil is always open; serve: Server.PressureOpen
    Now    func() time.Time                // nil is time.Now
    Logf   func(format string, args ...any) // nil is log.Printf
}

const (
    DefaultUnit              = "aiman-memory.service"
    StepEvery                = 5 * time.Minute
    CheckEvery               = 30 * time.Second
    StartGrace               = 10 * time.Minute
    FailedChecks             = 3
    MinMemAvailable   uint64 = 4 << 30
    MinDockerRootFree uint64 = 8 << 30
)

// Backoffs: the n-th consecutive failure (from 0) waits Backoffs[min(n, 2)].
var Backoffs = [3]time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

func NewReconciler(o ReconcileOptions) *Reconciler
func (r *Reconciler) Step(ctx context.Context)  // 14.3
func (r *Reconciler) Check(ctx context.Context) // 14.4
func (r *Reconciler) Status() Status
func (r *Reconciler) Kick()                     // asks Run for a Step now; never blocks
func (r *Reconciler) Run(ctx context.Context)   // Step at once, then every StepEvery and on Kick; Check every CheckEvery

// Real seams for serve.
func SystemctlUser(ctx context.Context, args ...string) (string, error) // sets XDG_RUNTIME_DIR=/run/user/<uid> and DBUS_SESSION_BUS_ADDRESS when unset; 15s per call
func DockerCLI() Docker // Compose: `docker compose version` under 10s. Pull: `docker` + ComposeArgs(o, "pull"), bound only by ctx; error `docker compose pull: <exit>: <last 20 lines>`
func LinuxHost() Host   // MemAvailable from /proc/meminfo (kB x 1024); DockerRootFree: `docker info --format {{.DockerRootDir}}` (10s), then statfs Bavail x Bsize
```

Concurrency: `Step` calls are serialised. `Check` and `Status` never wait for a `Step` in progress: a pull can take many minutes, and a `Check` during it returns at once (state pulling). Each state change logs one line through `Logf` (`memory engine: <state>[: <error>]`); the same state and error are not logged again.

The reconciler never calls `remotesvc.StartScript`, `StopScript` or `nohupStart`, never runs `stop` except in rule 1, never uses `enable --now`, never runs `docker compose down` and never removes a volume. It does not enable linger: serve's own install already did.

### 14.3 Step (start, every 5 minutes, and on gate open)

`Units` args are written without `systemctl --user`. `<unit>` is `Unit`.

1. `Enabled` false: state `disabled`. On the first such `Step` only, and only when `UnitPath` exists: `stop <unit>`, then `disable <unit>` (errors logged). No other call: no systemd probe, no Docker, no file write.
2. `show-environment` fails: state `no_systemd`, error the probe's. Nothing else runs (no Docker probe, no unit file). Serve does not fall back to the nohup supervisor: that path has no start limit. `aiman memory engine install` still works by hand there.
3. `Docker.Compose` fails: state `no_docker`, error the probe's. No unit file, no other systemctl call.
4. Unit file: when `UnitPath` is missing or its bytes differ from `UnitFile`, create its parent directories (0755), write it (0644, temp file and rename) and run `daemon-reload`. Equal bytes: no write, no reload. A changed unit file never stops or restarts the unit by itself.
5. `is-enabled <unit>`: unless the first output line is `enabled`, run `enable <unit>` (never `--now`, never a stop).
6. `o, key := Engine()`. The engine needs an upgrade (`differs`) when `<o.Dir>/compose.yaml` is missing, its bytes differ from `Compose(o)`, or a pull since the last `Prepare` has not yet succeeded (kept in memory, so a failed pull is retried even though `Prepare` already wrote the new file). Then `is-active <unit>`: the first output line, whatever the exit status. The unit is up when it is `active`, `activating` or `reloading`.
7. While failing and `Now()` is before `NextTry`, a step that would pull or start (rules 8 and 9) does nothing.
8. Not `differs`:
   - unit up: when the state is not starting, running or failing (a new serve, or after waiting), state `starting` with the grace clock at `Now()`. Nothing else: a `Step` never touches a healthy engine.
   - unit not up: preflight (rule 10); held, state `waiting` with the reason. Else `reset-failed <unit>`, `start <unit>`, state `starting`. No pull.
9. `differs` (install or upgrade): preflight (rule 10). Held: with the unit up and the state starting or running, the state stays and `Error` is `upgrade waits: <reason>`; else state `waiting` with the reason. Not held: `Prepare(o, key)`, state `pulling`, then `Docker.Pull(ctx, o)` with no time cap of its own.
   - pull error (or `Prepare` error): state `failing`, error the compose error, `NextTry = Now() + Backoffs[n]`, n the count of consecutive pull failures before this one. The next `Step` at or after `NextTry` retries from rule 9.
   - pull ok: n resets; `reset-failed <unit>`, then `restart <unit>` when the unit was up, else `start <unit>`; state `starting`, grace clock at `Now()`.
10. Preflight, in order, first failure wins: `Gate()` false is `pressure gate closed`; `MemAvailable` below `MinMemAvailable` (or a read error) is `MemAvailable <n.n>G below 4G`; `DockerRootFree` below `MinDockerRootFree` (or a read error) is `docker root free <n.n>G below 8G`.

`compose.yaml` changes whenever this binary's `Compose(o)` changes: new image digests (api, worker, db), new limits, or an LLM provider switch (Pi gaining an Anthropic key turns provider `none` into `anthropic`). Each is an upgrade: pull (a no-op when the images are local), then restart. This replaces the manual `aiman host restart memory` of 3.6.

### 14.4 Check (every 30 seconds)

`Check` acts only in `starting`, `running`, and `failing` from a health failure. In every other state, and while failing from a pull, it makes no call at all.

1. `Health(ctx)` ok: state `running`, error "", the failed-check count and the restart count reset.
2. Health error in `starting`: nothing until `Now()` is at least `StartGrace` after the grace clock; then state `failing` with the health error and `NextTry = Now() + Backoffs[m]`, m the restart count, which then grows by one. No restart yet.
3. Health error in `running`: `is-active <unit>`. `activating` (systemd is restarting it): the failure is not counted. Else the count grows; at `FailedChecks` (3) consecutive failures, state `failing` as in rule 2. No restart yet.
4. Health error in `failing`: before `NextTry`, or while the unit is `activating`, nothing. Else `reset-failed <unit>`, `restart <unit>`, state `starting`, grace clock at `Now()`.

`Check` never asks the gate: a health restart of an engine that was running is allowed while the gate is closed. Starts and upgrades (14.3) are not.

### 14.5 Serve wiring (`cmd/aiman/memory_serve.go`) and `memory.status`

`wireMemory` keeps its signature and at serve start:

1. Builds the reconciler with `Enabled: mc.EnabledOrDefault()`, the real seams of 14.2, `Engine` the computation `aiman memory engine run` makes (`loadMemoryEngineSetup` plus `memoryLLMKey`, logging a missing key once, not on every call), `UnitPath` `<home>/.config/systemd/user/aiman-memory.service`, `UnitFile` `remotesvc.UnitFile(remotesvc.KindMemory)`, `Health` `engine.Health(ctx, engine.BaseURL(port), key)` and `Gate` `srv.PressureOpen`. It registers `srv.OnPressureOpen(r.Kick)` and starts `go r.Run(ctx)`. This happens also when memory is disabled, so rule 1 stops the unit.
2. Calls `srv.SetMemoryEngineState(func() (string, string) { st := r.Status(); return string(st.State), st.Error })` on every path, disabled included.
3. Builds the broker, as today, only when memory is enabled and `docker compose version` answers (one probe at serve start). A host where Docker appears later gets the broker at the next serve start; the reconciler shows `no_docker` until then. The broker queues retains while the engine is down (section 5 unchanged).

Server seam (`internal/server/handlers_memory_v2.go`):

```go
// SetMemoryEngineState sets where memory.status reads engine.state and
// engine.error. nil (the default) answers "" for both.
func (s *Server) SetMemoryEngineState(fn func() (state, errText string))
```

`memory.status` always carries `engine.state` and `engine.error`, with or without a broker, for every caller. With no broker `enabled` stays false and the other engine keys keep their zero values, so a host where memory is on but the engine never came up says why (`no_docker`, `no_systemd`). `engine.error` passes `redact.Lines` with `s.exactRedactions` before it is sent. `api/openapi.yaml` adds both keys to the `memory_status` schema.

### 14.6 TUI (A3, `internal/ui/memory_page.go`)

`memStatus.Engine` gains `State string` (`json:"state"`) and `Error string` (`json:"error"`). Under the engine line the page renders `engine state <state>` when state is not empty, and the error on the next line (error style) when it is not empty. A status from an older serve, with neither key, draws no state line. The page draws the status also when `enabled` is false. A3 also rewrites AGENTS.md "Shared memory" and the `memory` config line: on by default, `memory.enabled: false` to opt out, the reconciler (states, timings, preflight, upgrade by compose diff), and `engine.state`/`engine.error`.

### 14.7 Acceptance tests

Files (do not edit; they fail to compile or fail until A1 or A3 exists):

- `internal/memory/engine/reconcile_acceptance_test.go` (A1; includes `TestComposePullPolicyMissing`)
- `internal/infra/config/memory_default_acceptance_test.go` (A1)
- `internal/infra/config/memory_acceptance_test.go` (`TestMemoryConfigDefaults` now expects on)
- `internal/server/memory_engine_state_acceptance_test.go` (A1)
- `internal/ui/memory_page_engine_state_acceptance_test.go` (A3)

```bash
go test ./internal/memory/engine -run 'TestReconcile|TestComposePullPolicy'
go test ./internal/infra/config -run 'TestMemoryDefault|TestMemoryConfig'
go test ./internal/server -run TestMemoryStatusEngineState
go test ./internal/ui -run MemoryPageEngineState
```

No test needs Docker, systemd or the network. `wireMemory` has no acceptance test; A1 checks it on a host.

### 14.8 Decisions this spec takes where the design is silent

1. The reconciler compares against `Compose` of the effective options (`Engine` seam), not the configured ones: with provider `none` forced by a missing Pi key, comparing configured options would upgrade on every step.
2. A failed pull is retried from memory even though `Prepare` already wrote the new `compose.yaml`. After a serve restart the flag is lost; the next start then pulls through `pull_policy: missing`.
3. Every start of an inactive unit, not only the first, passes the gate and the preflight. Only a `Check` restart of an engine that was running skips them.
4. An upgrade held by the gate or the preflight leaves a running engine in `running` with `Error` `upgrade waits: <reason>`, not `waiting`, so `Check` keeps watching it.
5. A health failure leads to `failing` first, and the restart comes after the backoff (the States diagram), not at once (the Flow diagram). Backoff counts reset on the first healthy check.
6. `disabled` runs `stop` and `disable` once per serve process and leaves the unit file in place; `aiman memory engine run` exits 0 for it anyway.
7. The broker is built only when Docker answers at serve start; Docker installed later needs a serve restart for the broker.

## 15. LLM providers and host login mirror (A4)

Design: `.aiman_design_memory_auto.md` "LLM provider (spike b)", Decisions 14 and 17, Breakdown row A4. A4 owns `internal/memory/engine/mirror.go` (new), `internal/memory/engine/provider.go` (new), the provider parts of `internal/memory/engine/compose.go` and `engine.go` (`Options` fields, model default), `cmd/aiman/memory_auth.go` (new), the provider wiring in `cmd/aiman/memory_engine.go` and `cmd/aiman/memory_serve.go`, the `auth` line of `memoryOperatorUsage`, `internal/infra/config/memory.go` (`LLMProviderSetting`, warnings) and the three new `memory.status` keys. Retain needs an LLM; Hindsight 1.3.2 (pinned image, no change) serves three login-based providers besides `anthropic`. The host CLI stays the only refresher of its own login: aiman copies the current access token, never a refresh token.

### 15.1 Providers and the auto pick

`memory.llm.provider` takes `anthropic`, `claude-code`, `openai-codex`, `xai-oauth`, `none`, `auto` or nothing (nothing is `auto`). `config.MemoryConfig.LLMProviderSetting()` returns the value as written, `auto` when unset. `LLMProviderOrDefault` keeps answering `anthropic` for unset (frozen M1 test; it is the auto pick's first choice), and nothing new reads it. `MemoryWarnings` warns only for a value outside the six above (and unset); `LLMProviderEffective` is removed: its two callers use `engine.ResolveProvider`.

```go
// internal/memory/engine/provider.go
const (
    ProviderAnthropic  = "anthropic"
    ProviderClaudeCode = "claude-code"
    ProviderCodex      = "openai-codex"
    ProviderXAI        = "xai-oauth"
    ProviderNone       = "none"

    SourcePi     = "pi"     // Pi's Anthropic API key
    SourceMirror = "mirror" // a copy of the host CLI's login (15.2)
    SourceOwn    = "own"    // a login made by `aiman memory auth` (15.5)

    ClaudeTokenFile = "claude-setup-token" // in Options.Dir, 0600: own claude-code token
    OwnCodexDir     = "codex-own"          // in Options.Dir, 0700: own Codex grant (auth.json)
    OwnXAIDir       = "xai-own"            // in Options.Dir, 0700: own xAI grant (XAIStoreFile)
    pickFile        = "llm-provider"       // in Options.Dir, 0600: the last auto pick, a name only
)

type Own struct{ Claude, Codex, XAI bool }

// ReadOwnLogins: Claude when ClaudeTokenFile holds a non-empty value, Codex
// when codex-own/auth.json exists, XAI when xai-own/xai_oauth.json exists.
func ReadOwnLogins(dir string) Own

type Logins struct {
    PiKey    bool         // sharedkeys.PiAnthropicKey found a key
    Own      Own
    Mirror   MirrorResult // the latest Mirror pass
    Previous string       // the stored auto pick, "" when none
}

type Resolved struct {
    Provider string // one of the Provider constants
    Source   string // SourcePi, SourceOwn, SourceMirror, or "" for none
    Auto     bool   // the setting was unset or auto
    Warning  string // set when an explicit setting runs as none; never a token
}

func ResolveProvider(setting string, l Logins) Resolved
func DefaultModel(provider string) string
```

A provider is usable when: `anthropic`, Pi has a key; `claude-code`, `Own.Claude` or a mirror state present and not expired; `openai-codex`, `Own.Codex` or the same; `xai-oauth`, `Own.XAI` or the same. An own login wins over the mirror (`Source` `own`).

- Auto: `anthropic` when usable; else the first usable of `claude-code`, `openai-codex`, `xai-oauth` in that order; else `none`. The pick is sticky: when `Previous` names a provider whose login is still present (own, or a mirror state with `Present`, expired or not), it stays picked even if one earlier in the order became usable; it changes only when its login is gone. This keeps a Claude token that lapses overnight from switching the engine to Codex and back. serve writes the pick to `<dir>/llm-provider` after each resolution and reads it as `Previous`.
- Explicit `anthropic`, `claude-code`, `openai-codex` or `xai-oauth`: that provider when usable, else `none` with `Warning` (`memory.llm.provider <p> has no usable login; the engine runs with provider none`). `Previous` is ignored.
- `none`: `none`, no warning. Any other value: `none` with a warning.
- Retains wait while the provider is `none`, as today (3.5).

Models: `Options.LLMModel` empty means `DefaultModel(provider)`: `anthropic` and `claude-code` `claude-haiku-5-5`, `openai-codex` `gpt-5.6-luna`, `xai-oauth` `grok-4.5` (the last two are Hindsight's own defaults, `hindsight_api/config.py` lines 1363 and 1378; Hindsight's `claude-code` default is `claude-sonnet-5-5`, aiman keeps Haiku for retain cost and speed). `memory.llm.model` set explicitly overrides for any provider; `LLMModelOrDefault` stays frozen, so the callers pass `m.LLM.Model` as written.

### 15.2 Host login mirror

```go
// internal/memory/engine/mirror.go
const (
    MirrorClaudeDir       = "claude" // copy: claude/.credentials.json
    MirrorCodexDir        = "codex"  // copy: codex/auth.json
    MirrorXAIDir          = "xai"    // copy: xai/XAIStoreFile
    XAIStoreFile          = "xai_oauth.json"
    XAIPlaceholderRefresh = "aiman-mirror-no-refresh"
)

type MirrorState struct {
    Provider  string    // ProviderClaudeCode, ProviderCodex or ProviderXAI
    Present   bool      // the host file holds a usable login shape
    ExpiresAt time.Time // zero when the token carries no expiry
    Expired   bool      // !ExpiresAt.IsZero() && !ExpiresAt.After(now)
    Written   bool      // this pass wrote the copy
    Error     string    // a parse or write failure; never file content
}

type MirrorResult struct{ Providers []MirrorState } // claude-code, openai-codex, xai-oauth

func (r MirrorResult) For(provider string) MirrorState // zero state with Provider set when absent

// Mirror reads the three host logins under home, read-only, and keeps a
// copy in dir for each provider named in write. It errors only for a
// relative dir or a dir it cannot create; per-provider failures go in Error.
func Mirror(home, dir string, now time.Time, write ...string) (MirrorResult, error)
```

Sources (opened read-only, never written, locked, chmodded or renamed; nothing else is created beside them):

| Provider | Host file | Usable shape | Expiry |
|---|---|---|---|
| `claude-code` | `<home>/.claude/.credentials.json` | object `claudeAiOauth` with a non-empty string `accessToken` | `claudeAiOauth.expiresAt`, Unix milliseconds |
| `openai-codex` | `<home>/.codex/auth.json` | `auth_mode` `chatgpt` and a non-empty `tokens.access_token` (an `apikey` file is not a login) | the access token's JWT `exp` claim (payload decoded, signature not checked); none when it does not parse |
| `xai-oauth` | `<home>/.grok/auth.json` | entries whose key starts `https://auth.x.ai::` with a non-empty string `key` (the access token); the one with the latest `expires_at` wins | entry `expires_at`, RFC 3339 with nanoseconds |

Copies (each in its own directory under `dir`, so the engine mounts a directory and sees a renamed file; a single-file bind mount keeps the old inode):

| Copy | Content |
|---|---|
| `claude/.credentials.json` | `{"claudeAiOauth": <the source object without refreshToken and refreshTokenExpiresAt>}`; `mcpOAuth` and every other top-level key dropped |
| `codex/auth.json` | `{"auth_mode":"chatgpt","tokens":{"access_token","account_id"},"last_refresh"}` from the source; `refresh_token`, `id_token` and `OPENAI_API_KEY` dropped |
| `xai/xai_oauth.json` | Hindsight's store (`xai_oauth_auth.write_credential`): `{"auth_mode":"xai-oauth-device-code","tokens":{"access_token":<key>,"refresh_token":"aiman-mirror-no-refresh"},"expires_at":<unix seconds, float>,"obtained_at":0,"scope":"","token_endpoint":""}`. Hindsight refuses a store with no refresh token, hence the placeholder; the entry's real `refresh_token`, email and profile fields are never copied |

Rules:

- Directories 0700, files 0600, written by temp file and rename in the same directory, only when the bytes differ from the file on disk (compared with the copy as it is now, so a store Hindsight quarantined is written again on the next pass). The serialisation is deterministic (sorted keys) so an unchanged source never rewrites.
- A copy exists only for a provider named in `write` whose source is present and not expired. Otherwise the copy is removed if one exists: a host logout, an expired token or a provider no longer in use leaves no token in the engine dir. A provider not named is still read and reported, so the auto pick can see it.
- A malformed source is `Present: false` with `Error` naming the file and the JSON error position only; the other providers go on.
- serve runs `Mirror` every 5 minutes (`memoryMirrorEvery`) from `wireMemory`, with `write` = the resolved provider when its source is `mirror`, else nothing; `aiman memory engine run` and `up` run it once before `Prepare`. The state goes to `memory.status` (15.6).
- Expiry and refresh: the copy never gets a refresh token, so the engine can never rotate a host login (Codex and xAI rotate the refresh token on use; two owners break the host CLI with `refresh_token_reused`). A copy is as fresh as the host CLI's own last refresh. When the host CLI is idle long enough for its access token to lapse, retains fail until it runs again; `memory.status` shows `expired`.

No restart on a token change. The copies are mounted, and the pinned Hindsight rereads them:

- `claude-code`: every call starts a new `claude` CLI child (`claude_code_llm.py` line 474, `async for message in query(...)`), which reads `$HOME/.claude/.credentials.json` at start (the isolation env keeps `CLAUDE_SECURESTORAGE_CONFIG_DIR=""`, lines 105 to 108, so the canonical file is used).
- `xai-oauth`: `XaiOAuthManager.get_access_token` calls `read_credential(self._token_path)` on every call (`xai_oauth_auth.py` line 702). With fewer than the skew seconds left it tries a refresh with the placeholder, which xAI rejects; Hindsight then quarantines the store (`quarantine_credential`), and the next mirror pass writes it again.
- `openai-codex`: `CodexAuthManager` keeps the token in memory, and rereads `auth.json` when the token is within 60s of its `exp` or on a 401 (`refresh_tokens`, `codex_auth.py` lines 391 to 400, adopting the disk token when it is fresh). A host refresh well before expiry is therefore picked up at the old token's expiry or first rejection, not at once; that is enough, so no restart rule.

The provider itself changes only at `Prepare` (engine start and the A1 reconcile, which writes `compose.yaml` from `ResolveProvider`); a mirror pass never changes it, so it never restarts the engine.

### 15.3 Compose

`Options` gains:

```go
LLMSource string // SourceMirror (also "") or SourceOwn; read for the login providers only
UID, GID  int    // the api and worker user for a login provider; 0 means os.Getuid()/os.Getgid()
```

| Provider | api and worker env | api and worker volumes | `user` | `mem_limit` api / worker |
|---|---|---|---|---|
| `anthropic`, `none` | as today | none | none | 1200m / 1300m |
| `claude-code`, mirror | `HOME=/home/hindsight` | `<dir>/claude:/home/hindsight/.claude:ro` | `<uid>:<gid>` | 1600m / 1700m |
| `claude-code`, own | `HOME=/home/hindsight`; the token reaches `HINDSIGHT_API_LLM_API_KEY` through `api.env` (`WriteEnv`'s `llmKey`) | none | `<uid>:<gid>` | 1600m / 1700m |
| `openai-codex` | `HOME=/home/hindsight`, `HINDSIGHT_API_LLM_CODEX_HOME=/creds/codex` | mirror `<dir>/codex:/creds/codex:ro`; own `<dir>/codex-own:/creds/codex` (rw: Hindsight persists the rotated grant) | `<uid>:<gid>` | 1200m / 1300m |
| `xai-oauth` | `HOME=/home/hindsight`, `HINDSIGHT_API_XAI_OAUTH_TOKEN_PATH=/creds/xai/xai_oauth.json` | mirror `<dir>/xai:/creds/xai`; own `<dir>/xai-own:/creds/xai` (both rw: Hindsight writes `xai_oauth.lock` and the quarantined store there) | `<uid>:<gid>` | 1200m / 1300m |

- `HINDSIGHT_API_LLM_PROVIDER` is the resolved provider and `HINDSIGHT_API_LLM_MODEL` the model (15.1). `db` never gets a user, env or volume from A4.
- `user`: the copies are 0600 and owned by serve's user, while the image runs as uid 1000. A login provider therefore runs api and worker as serve's uid and gid. Checked on the pinned image: started as uid 1004 with `HOME=/home/hindsight`, it loads the local embedder and reranker from the image's cache (`/home/hindsight/.cache`, mode 0755) with no permission error. The Codex read-only mount is safe: `oauth_store_lock` degrades to the in-process lock when the store directory is unwritable (`EROFS`/`EACCES`).
- Limits: `claude-code` starts one CLI child per call, and retain runs in the worker (the api has `HINDSIGHT_API_WORKER_ENABLED=false`), so both containers get +400m. The sum is 3800m for that provider (3.6's 3000m sum and the frozen 3G test cover the default provider).
- The compose file still holds no secret: mounts are paths, the token stays in the 0600 copy or `api.env`.

`Prepare(o, llmKey)` is unchanged in shape. Its callers resolve first: `llmKey` is Pi's key for `anthropic`, the content of `ClaudeTokenFile` for `claude-code` own, else empty.

### 15.4 Serve wiring

- `wireMemory` and `memoryEngineSetup` build `Logins` from `sharedkeys.PiAnthropicKey`, `ReadOwnLogins(dir)`, a `Mirror` pass and `<dir>/llm-provider`, call `ResolveProvider(mc.LLMProviderSetting(), l)`, log its warning once, write the pick when `Auto`, and fill `Options{LLMProvider, LLMSource, LLMModel: mc.LLM.Model}`.
- `memoryLLMState` answers `ok` when the resolved provider is usable, `expired` when its only login is a mirror state that is present and expired, `missing_key` for `anthropic` without a key, and `none` for `none`. The `llm` value `expired` is new in `memory.status`.
- The 5-minute mirror loop re-resolves for status only; it rewrites copies, and never `compose.yaml`.

### 15.5 `aiman memory auth`

```
aiman memory auth claude|codex|grok [--remove]
```

A fallback for a host with no CLI login (Decision 17). It runs on the host, needs no serve, and is the only writer of the own logins.

```go
// cmd/aiman/memory_auth.go
type memoryAuthCommand struct {
    Name   string
    Args   []string
    Env    []string // added to os.Environ()
    Stdin  io.Reader
    Stdout io.Writer
    Stderr io.Writer
}

var memoryAuthRun = func(ctx context.Context, c memoryAuthCommand) error // exec; tests replace it

func runMemoryAuth(args []string, stdin io.Reader, stdout, stderr io.Writer) error
```

`runMemory` routes `auth` to `runMemoryAuth(args[1:], os.Stdin, stdout, os.Stderr)`. The engine dir is `engine.DefaultDir(home)` with `home` from `os.UserHomeDir`, created 0700.

- Arguments: exactly one provider word, optionally `--remove`. Anything else (another positional, `--token`, `--token=…`, any other flag) is `errUsage` before anything is read, run or written, and the message never repeats the argument. A token is never taken from argv, never printed, never in an error.
- `claude`: reads stdin to EOF (at most 4 KiB), trims surrounding whitespace, and needs exactly one non-empty line with no inner whitespace or control character; else an error and nothing written. Writes the token to `<dir>/claude-setup-token` (0600, temp file and rename, no newline) and prints `stored a Claude setup token (<n> bytes); the engine uses it at its next start`. The token comes from `claude setup-token`, long-lived, with no refresh.
- `codex`: creates `<dir>/codex-own` (0700) and runs `codex login --device-auth` with `CODEX_HOME=<dir>/codex-own`, stdin, stdout and stderr passed through so the operator sees the device code. This is a separate grant that Hindsight owns and refreshes (rw mount); it never touches `~/.codex`. After a zero exit `codex-own/auth.json` must exist (else an error) and is set to 0600.
- `grok`: creates `<dir>/xai-own` (0700) and runs `docker run --rm -i --user <uid>:<gid> -e HOME=/home/hindsight -e HINDSIGHT_API_XAI_OAUTH_TOKEN_PATH=/creds/xai/xai_oauth.json -v <dir>/xai-own:/creds/xai --entrypoint /usr/bin/env <engine.HindsightImage> python3 -m hindsight_api.engine.providers.xai_oauth_auth login` (Hindsight's own device login, `LOGIN_COMMAND`), streams passed through. Afterwards `xai-own/xai_oauth.json` must exist and is set to 0600. Never the mirror store `<dir>/xai`.
- `--remove` deletes that provider's own login (the token file, or the whole `codex-own` or `xai-own` directory) and prints what it removed.
- An own login wins over the mirror for its provider (15.1). The engine picks it up at its next start; the command prints that and restarts nothing.

### 15.6 `memory.status`

Three keys join the result (and `api/openapi.yaml`):

```json
"llm_provider": "claude-code",
"llm_source": "mirror",
"llm_logins": {
  "claude-code":  {"source": "mirror", "present": true, "expires_at": "2026-12-11T09:00:00Z", "expired": false},
  "openai-codex": {"source": "own",    "present": true},
  "xai-oauth":    {"source": "",       "present": false, "error": "parse ~/.grok/auth.json: offset 31"}
}
```

`source` is `own` when an own login exists, else `mirror` when the host file is present, else empty. `expires_at` (RFC 3339) and `expired` come from the mirror state and are absent for an own login or no expiry. No token, account id, email or file content appears. `aiman memory status` prints one line `llm: <provider> (<source>)` and one per login. serve reads them through `Server.SetMemoryLLMInfo(func() MemoryLLMInfo)`, set by `wireMemory` from the last resolution and mirror pass.

### 15.7 A4 acceptance tests

Header `// Acceptance tests for A4. Do not edit.`; fakes in `t.TempDir()` only.

| File | Covers |
|---|---|
| `internal/memory/engine/mirror_acceptance_test.go` (`TestMirror…`) | each copy's shape, no refresh token, API key, MCP token or email, 0600 files in 0700 directories, host files byte-identical with the same mode and mtime, unchanged content not rewritten, a host token change and a quarantined store rewritten, expired reported and not written, missing and malformed sources absent (error never quoting content), a gone login removes its copy, only named providers written, Codex `apikey` mode not a login, latest `auth.x.ai` entry picked |
| `internal/memory/engine/compose_provider_acceptance_test.go` (`TestComposeProvider…`) | env, volumes, `user` and limits per provider and source, the default models, an explicit model, the uid default, no token in compose, the auto pick order, own over mirror, the sticky pick, explicit settings with and without a login, `ReadOwnLogins` |
| `cmd/aiman/memory_auth_acceptance_test.go` (`TestMemoryAuth…`) | claude token from stdin only to a 0600 file, argv tokens refused with nothing written or run, bad stdin refused, `--remove`, the codex and docker command lines with their own homes, 0600 after login, failure without a login file, unknown provider |

```
go test ./internal/memory/engine -run 'TestMirror|TestComposeProvider'
go test ./cmd/aiman -run TestMemoryAuth
```

### 15.8 Deviations from the approved design

1. The design's own-login table (`claude-code` by setup token, Codex and xAI by a separate grant) becomes the fallback; the default for those providers is the host login mirror (Decision 17).
2. The design raised only the api limit for `claude-code`. Retain runs in the worker, so the worker gets the same +400m.
3. Login providers run api and worker as serve's uid and gid, which the design did not mention: the 0600 copies are unreadable to the image's uid 1000.
4. The auto pick is sticky (15.1) so an expiring token does not switch the provider and restart the engine.
5. `aiman memory auth grok` stores the grant in `xai-own/`, not the mirror's `xai/`, so a mirror pass never overwrites an own grant.
