# shared-memory: spec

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
- Memory and CPU limits (the real bound, see 3.6): `api` `mem_limit: 1200m`, `cpus: "1.0"`; `worker` `mem_limit: 1300m`, `cpus: "1.0"`; `db` `mem_limit: 500m`, `cpus: "0.5"`. The sum is 3000 MiB, under 3G.
- Every literal `$` in a value is written as `$$` (`sandbox.EscapeInterpolation` or the same rule).
- The file never holds the key, the database password, the LLM key or a `DATABASE_URL`.

`api.env` holds `HINDSIGHT_API_TENANT_API_KEY=<key>`, `HINDSIGHT_API_DATABASE_URL=postgresql://hindsight:<password>@db:5432/hindsight` and, when llmKey is not empty, `HINDSIGHT_API_LLM_API_KEY=<llmKey>`. `db.env` holds `POSTGRES_PASSWORD=<password>`. Values are base64url, so no quoting is needed.

### 3.4 Key directory

- `~/.aiman/memory/` is mode 0700. `api-key`, `db-password`, `api.env`, `db.env` and `compose.yaml` are mode 0600.
- Never print the key. Never pass it on argv, in a log line, in an error, in the compose file or in a ledger row.
- M3's `memory-guard.sh` refuses Bash commands that name `.aiman/memory` in a session (see 9.3). M1 only fixes the path.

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

The serve update script does not restart the engine. The engine binary is `docker`, not aiman; a new aiman release with new digests asks the operator to run `aiman host restart memory`. `memory.status` (M2) reports a digest mismatch.

`memory.enabled` false (the default) means serve never installs or starts the unit. `aiman memory engine install` (M1, operator, on the host) runs `StartScript(KindMemory)` after a check that `docker compose version` answers. M3 adds the operator commands around it.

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

func (m MemoryConfig) EnabledOrDefault() bool            // unset is false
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

- Gate: the engine answers `GET /health` with 200. For a row whose strategy is not `notes` (it spends LLM tokens) also: `LLM()` is `ok`, and today's spend is below the cap. Notes need neither.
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
| LLM spend | `GET /v1/default/banks/{id}/llm-requests/stats?call_type=llm&period=1d` | | `buckets[].time`, `buckets[].tokens.total` |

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

Every method but `memory.status` answers `unavailable` with `data.reason: "off"` while no broker is set (`memory.enabled` false or the engine not configured); that check comes before any other. `memory.recall`, `memory.reflect`, `memory.pages` and `memory.forget` answer `unavailable` with `data.reason: "down"` when the engine is not healthy. `memory.retain` and `memory.retain_turns` never answer `down`: they queue, and the row waits `held`. `context.*` never answers `unavailable` for these reasons: it falls back to the files (8.2).

Who is calling: `sessionScopeOf` decides. An operator call is `Caller{Operator: true}`. A session call with no identity is `session_scope`. Otherwise the caller's row, and for a hidden helper its parent's row.

| Method | Params | Result | Callers |
|---|---|---|---|
| `memory.recall` | `{query, budget_tokens?, types?: [fact, observation, page], repo?}` | `{"type":"memory_recall","banks":[…],"items":[{id,bank,type,text,score,at}],"text","truncated"}` | any in-scope caller; `repo` operator only, else `needs_operator`; empty `query` `invalid_params`. Device read method |
| `memory.retain` | `{text, type?: note\|fact, repo?, host?}` | `{"type":"memory_retain","queued":true,"op":<queue id>,"ops":[…],"banks":[…]}` | a visible session writes its own repo bank(s); `repo` and `host: true` operator only (`needs_operator`); a hidden helper `session_scope`; text 1 byte to 16 KiB, else `invalid_params`; a session with no repo `invalid_params`; the operator must name `repo` or `host`, else `invalid_params` |
| `memory.retain_turns` | `{session?, event?: stop\|pre_compact\|handover\|session_end}` | `{"type":"memory_retain","queued":bool,"op"?,"banks"?,"skipped"?: "interval"\|"empty"\|"no_reader"\|"no_bank"}` | the session itself only, by the peer PID rule of `steer.claim` (`steerClaimant`: the session whose running holder owns the connection's PID; a named caller or `session` must be that session); anyone else, the operator included, `session_scope`; a hidden helper `session_scope` |
| `memory.reflect` | `{question, repo?}` | `{"type":"memory_reflect","answer","cited":[ids]}` | operator, or a visible session (or hidden helper, read-only) on its own banks; `memory_budget` when spent. Not on the gateway device list |
| `memory.pages` | `{repo?, page?}` | list `{"type":"memory_pages","pages":[{id,bank,name,updated_at}]}`; read `{"type":"memory_page","page":{id,bank,name,text,updated_at}}` | any in-scope caller; `repo` operator only. Device read method |
| `memory.forget` | `{bank, id}` | `{"type":"memory_forgotten","bank","id"}` | operator only (`needs_operator`, also for a holder process that names no caller); gateway destructive; a bank that is not `host` or `repo:…` `invalid_params`; unknown id `not_found` |
| `memory.status` | `{}` | `{"type":"memory_status","enabled","engine":{"healthy","version","image_digest","digest_ok"},"llm":"ok"\|"missing_key"\|"none","queue":{"queued","held","sent","failed"},"today":{"tokens","cap"},"banks":[{id,documents,facts}],"recall_failed_24h"}` | any caller; answers `enabled: false` with no broker. Device read method |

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

- `aiman memory status [--json]`, `reflect <question> [--repo R]`, `pages [--repo R] [<page>]`, `forget <id>`, `import [--dry-run]`, plus the M1 `engine` subcommands. All call serve; only `engine` runs locally.
- `import` moves every contextstore note into its repo bank (or `host` for notes with no repo) through `memory.retain` as the operator, and the agent-native memories `contextstore` already collects. It records which notes it moved in `~/.aiman/memory/imported.json` and skips them on a second run.
- Skill: one section `## Memory` in `internal/aimanskill/SKILL.md`: use `aiman context find` mid-task, `aiman context put` for a durable fact; never call Hindsight; recall arrives by itself at start and after compact.
- `memory-guard.sh` (`internal/agenthook/memory_guard.go`, marker `memory-guard.sh`): a Claude PreToolUse group that, when `AIMAN_ENV=1`, exits 2 for a tool name matching `mcp__.*[Hh]indsight.*` and for a Bash command containing `.aiman/memory`. It is a reminder, not a control.

Tests: `go test ./cmd/aiman ./internal/agenthook -run 'Memory'`.

## 7. M4: hooks and plugins

- `~/.aiman/hooks/memory-hook.sh <vendor> <event>` (`internal/agenthook/memory_hook.go`). Installed for Claude, Codex, Grok and Qwen. The Pi extension and the OpenCode plugin get the same behaviour in `steer_plugin.go` additions.
- The script exits 0 at once unless `AIMAN_ENV=1` and `AIMAN_ID` is set. serve refuses retain from a hidden role (4.3); the script ignores the refusal.
- SessionStart and the first prompt after PreCompact: `timeout 3 aiman memory recall --hook <vendor>`; prints the vendor's `additionalContext` shape (as `SteerHookOutput`) and writes `.aiman_memory.md`. Any failure prints nothing and records `memory.recall_failed` (serve side).
- Stop, PreCompact and SessionEnd: `aiman memory retain-turns` in the background with stdout and stderr closed. It never blocks the agent.
- No recall on each prompt.

Tests: `go test ./internal/agenthook -run 'MemoryHook'`.

## 8. M5: inject and `context.*`

### 8.1 Inject

Session create and restart write `.aiman_memory.md` in the working directory: the repo bank's `overview` page, then `memory.recall` on the task text (issue summary and description, else the initial prompt), within `memory.recall_budget`. It replaces the 8-abstract pack in `.aiman_context.md` while memory is enabled and healthy; otherwise the old pack is written as today.

### 8.2 `context.*`

- `context.put` writes the file as today (`internal/contextstore`), then enqueues a verbatim retain (`notes` strategy, chunks mode, tag `kind:note`) through `internal/contextstore/writethrough.go`.
- `context.find` and `context.pack` answer from Hindsight (`memory.recall` with the caller's scope) when memory is enabled and healthy, else from the files. The answer shape does not change.

Tests: `go test ./internal/usecase ./internal/contextstore -run 'Memory'`.

## 9. M6: TUI Memory page

`internal/ui/memory_page.go`: Admin Menu → Memory, per remote. Shows `memory.status` (engine, LLM, queue, today's spend against the cap, banks, recall failures in 24h), a search line (`memory.recall` as the operator, with a repo picker) and `d` forget with a confirm. Results route through `routeRemoteServiceMsg`.

Tests: `go test ./internal/ui -run 'MemoryPage'`.

## 10. Config summary

```yaml
memory:
  enabled: false            # default off; turn on once memory.status is healthy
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
9. Rows with the `notes` strategy pass the LLM-key and budget gates, since chunks mode spends no LLM token (4.6).

## 12. Open items

- Resolved by M2's tests: the Hindsight paths and field names are confirmed against the 1.3.2 OpenAPI document and pinned in 4.8.
