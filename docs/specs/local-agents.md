# local-agents: Qwen Code and OpenCode 2 as session agents

Design: https://aiman.fyi/a/q7mw2v2wr4mzwkkgz2ha/ (rev 6, approved 2026-11-30). This file is the contract the pieces build to. The design page explains why.

Acceptance tests are committed with this file. Every acceptance test carries the build tag of its piece (`acceptance_p1` … `acceptance_p6`), so one piece's tests never break another piece's build or the CI gate. Run them with `-tags acceptance_pN`. The coordinator removes the tags once every piece has landed. A piece is done when its commands pass. Do not edit an acceptance test; escalate when one is wrong.

## 1. Registry (P1)

| Item | Contract |
|---|---|
| `agent.knownAgents` | Adds `{Name: "Qwen Code", Command: "qwen", Description: "Qwen Code CLI (@qwen-code/qwen-code)"}` and `{Name: "OpenCode", Command: "opencode", Description: "OpenCode 2 CLI (@opencode/cli)"}`. `FindKnown` finds each by name or command. |
| OpenCode version | `Scanner.ScanAgents` keeps `opencode` only when `opencode --version` (run like `commandExists`, any of its shells) prints a version whose major is 2 or more. `agent.OpenCodeMajor(out string) int` parses `opencode v2.4.3`, `2.4.3` or `v1.17.16`; 0 when it cannot. A v1 is not returned by `ScanAgents`. |
| `agent.LaunchCatalogFor` | `qwen` and `opencode` get catalogs with no efforts; both take `--model`. |
| `agent.Family` | New `FamilyQwen = "qwen"` and model prefix `qwen` (case-insensitive). No binary entry for `qwen` or `opencode`: the family comes from the model. `Family("qwen", "gpt-5")` is `openai`; `Family("opencode", "aiman-p4/Qwen3.6-35B")` is `qwen`. `isFamily` accepts `qwen`. |
| `agent.GuardFor` | `opencode`: `Env{"AIMAN_OPENCODE_NO_UPDATE": "1"}`. `canonicalBase` maps `opencode-launch.sh` to `opencode`, as it does for `deepcode-launch.sh`. `qwen`: empty (its guard is a settings key, see §3). |
| `agenthook.WithResume` | `opencode`, or a command whose first token ends in `opencode-launch.sh` → `<first token> --session <id> <rest>`. `qwen` keeps the default `--resume <id>`. Dispatch matches exact basenames. New constant `agenthook.OpenCodeLauncher = "\"$HOME/.aiman/hooks/opencode-launch.sh\""`, used by P3. |
| Identity fit | `nativePathVendor`: a path containing `/.qwen/` is `qwen`. `nativeCommandVendor`: basename `qwen` is `qwen`; `opencode` and `opencode-launch.sh` are `opencode`. |
| `agenthook.Report.Vendor` | New field. `ExtractReport` fills it from the payload key `vendor`. `NativeVendorFitsCommand(command, vendor string) bool`: true when vendor is empty, else the command's vendor must equal it. Stored sidecars keep `vendor`. Callers that check `NativeIdentityFitsCommand` also check this. |
| `agentupdate` catalog | `qwen`: `Package "@qwen-code/qwen-code"`, latest from npm, update `npm install -g @qwen-code/qwen-code@latest`. `opencode`: `Package "@opencode/cli"`, latest from npm, update `npm install -g @opencode/cli@latest`, `GuardEnv{"AIMAN_OPENCODE_NO_UPDATE": "1"}`. |

## 2. Local models (P6)

### Config

```go
// internal/infra/config/local_models.go
type LocalModel struct {
    Name      string            `yaml:"name"`
    BaseURL   string            `yaml:"base_url"`
    APIKeyEnv string            `yaml:"api_key_env,omitempty"`
    Lean      *bool             `yaml:"lean,omitempty"`   // nil = true
    Models    []LocalModelEntry `yaml:"models,omitempty"` // empty = discover
}
type LocalModelEntry struct {
    ID      string `yaml:"id"`
    Name    string `yaml:"name,omitempty"`
    Context int    `yaml:"context,omitempty"`
    Output  int    `yaml:"output,omitempty"`
}
func (m LocalModel) LeanOn() bool
func (m LocalModel) ProviderKey() string // "aiman-" + Name
```

- `Remote.LocalModels []LocalModel` (`yaml:"local_models,omitempty"`) on the laptop.
- `Config.LocalModels` and `ServeConfig.LocalModels` (`[]LocalModel`, `yaml:"local_models,omitempty"`): what `MarshalServeConfig` writes and what serve reads back with `Load`.
- `Config.LocalModelsFor(host string) []LocalModel` returns the first remote's block for that host, in config order. `MarshalServeConfig(host)` writes it as top-level `local_models`.
- A valid `Name` matches `^[a-z0-9][a-z0-9-]{0,30}$`. `BaseURL` must be http or https. `config.ValidateLocalModels(in []LocalModel) (kept []LocalModel, errs []error)` returns one error per bad entry and drops it.

### Package `internal/localmodels`

```go
type Options struct {
    Home     string
    Discover func(ctx context.Context, m config.LocalModel) ([]config.LocalModelEntry, error) // nil = HTTP discovery
    Log      func(format string, args ...any)
}
type Result struct {
    Pi, OpenCode []string        // provider keys written
    Qwen         []QwenEntry      // entries to place in ~/.qwen/settings.json (P2 writes them)
    Conflicts    []string         // human lines, also logged
    Unavailable  []string         // block names whose discovery failed with no last good list
}
type QwenEntry struct {
    ID, Name, BaseURL, EnvKey, Description string // Description = "aiman:" + block name
    ContextWindow int
}
func Apply(ctx context.Context, blocks []config.LocalModel, opts Options) (Result, error)
func Discover(ctx context.Context, m config.LocalModel) ([]config.LocalModelEntry, error)
func QwenSettings(entries []QwenEntry, settings map[string]any, ledger *Ledger) (changed bool, conflicts []string)
func LoadLedger(home string) (*Ledger, error)
func (l *Ledger) Save(home string) error
```

| Rule | Contract |
|---|---|
| Pi | `~/.pi/agent/models.json`, key `providers["aiman-<name>"]` = `{baseUrl, api: "openai-completions", apiKey, compat: {supportsDeveloperRole: false, supportsReasoningEffort: false}, models: [{id, name, contextWindow, maxTokens}]}`. `apiKey` is `"!printenv <VAR>"` with `api_key_env`, else `"none"`. Other keys are never written or deleted. A missing file is created only when `~/.pi` exists. |
| OpenCode | `~/.aiman/opencode/providers.json` = `{"providers": {"aiman-<name>": {"package": "@opencode/ai/providers/openai-compatible", "settings": {"baseURL", "apiKey"}, "models": {"<id>": {"name", "limit": {"context", "output"}}}}}, "lean": ["aiman-<name>", …]}`. `apiKey` is `"{env:<VAR>}"` with `api_key_env`, else `"none"`. Mode 0600. |
| Qwen entries | One `QwenEntry` per model. `EnvKey` is `api_key_env`, else `AIMAN_LOCAL_KEY`. An id that two blocks share is dropped from both and reported in `Conflicts`. |
| `QwenSettings` | Edits `settings["modelProviders"]["openai"]`, an array. An entry whose `description` starts with `aiman:` is owned only when the ledger has its id and the sha256 of its canonical JSON (keys sorted, no whitespace, array order kept, unknown fields kept) equals the ledger hash. Owned entries are replaced or removed to match `entries`. A non-owned entry with the same id wins: the aiman entry is skipped and a conflict is returned. A changed owned entry (drift) is kept and reported. The caller writes the file, then calls `Ledger.Save`. |
| Ledger | `~/.aiman/local-models.json`, mode 0600: `{"qwen": {"<id>": "<sha256>"}, "discovered": {"<block>": [LocalModelEntry…]}}`. |
| Writes | Every file is written to a temp file in the same directory, the original is re-read, and the rename happens only when the original is unchanged since the read; else retry once, then give up with an error. |
| Absent block | `Apply(ctx, nil, …)` removes `aiman-*` providers from Pi and the OpenCode file, and returns no Qwen entries (so `QwenSettings` removes owned ones). |
| Discovery | When `Models` is empty: `GET <base_url>/models` (`data[].id`), and `GET <base_url without a trailing /v1>/props` for `default_generation_settings.n_ctx`. `n_ctx` is used only when the server lists exactly one model. 5 s per request. With `api_key_env`, the request sends `Authorization: Bearer <value of the variable in serve's env>`. No context: 32768. No output: 8192. |
| Discovery failure | An error or an empty list uses `ledger.discovered[<block>]`. With none, the block is in `Unavailable` and nothing for it is written or removed. A failure never deletes. |
| Serve | `cmd/aiman/serve.go` calls `Apply` in a goroutine after `Load` succeeds (never after a load error), and after a Pi, Qwen or OpenCode update. While a block is unavailable it retries after 1, 5, then every 15 minutes. After each change it calls `agent.ModelCache` invalidation for pi, qwen and opencode. |

## 3. Qwen adapter (P2)

| Item | Contract |
|---|---|
| Hooks | `agenthook.EnsureOnHostWith` with `~/.qwen` present upserts in `~/.qwen/settings.json`: `SessionStart`, `SessionEnd`, `Notification` (matcher `idle_prompt`), `Stop`, `UserPromptSubmit`, `PreCompact`, each `{"type": "command", "command": <reporter>}` in Claude's group shape. |
| Options | `agenthook.Options` gains `UpdateMode string` (`off`, `notify`, `auto`; empty is auto) and `QwenModels []localmodels.QwenEntry` plus `QwenLedger *localmodels.Ledger`. |
| Update guard | Mode not `off`: set `general.enableAutoUpdate` to `false` only when the key is absent, and create `~/.aiman/hooks/qwen-update.owned`. Mode `off`: when that file exists and the value is still `false`, delete the key and the file. A user value is never changed. |
| One transaction | Hooks, the guard and `localmodels.QwenSettings` change one parsed document, written once by the atomic write in §2. |
| Auth type | When the transaction writes at least one aiman model entry and `security.auth.selectedType` is absent, set it to `openai` (Qwen will not start without it). An existing value is never changed. |
| Launch | `PrepareSession` for `qwen` (exact basename): `qwen --approval-mode yolo`, then `--model` from launch defaults. No session id flag. `CreatePTYSession` adds `AIMAN_LOCAL_KEY=none` for a command whose basename is `qwen`, unless the env already sets it. `InteractiveLaunch` keeps `--approval-mode yolo` on revive. |
| Ready | `composerReadyRe` matches `Type your message`. Fixture `internal/usecase/testdata/bootdialogs/qwen_ready.txt`. |
| Skills | `aimanskill` user dirs add `.qwen`; project dirs add `.qwen`. |
| Models | `agent.ModelOptions`/picker for `qwen` lists `modelProviders.*[].id` from `~/.qwen/settings.json` (`agent.ParseQwenSettingsModels(json string) []ModelOption`). |

## 4. OpenCode adapter (P3)

| Item | Contract |
|---|---|
| Launcher | `~/.aiman/hooks/opencode-launch.sh` (mode 0700), written by `EnsureOnHostWith` always (like the Deep Code launcher). `agenthook.OpenCodeCommand(cmd string) string` replaces a leading `opencode` with `OpenCodeLauncher` and keeps the rest; a command already naming the launcher is returned unchanged. `InteractiveLaunch` and `PrepareSession` apply it. |
| Launcher flags | `--model <provider/id>`, `--session <id>`, `--prompt <text>`; anything else passes through. It execs `opencode --standalone --auto [--session <id>] [--prompt <text>]`. |
| Launcher env | Before exec: runs `aiman agents sync-keys --agent opencode` (errors ignored, output dropped). Builds `OPENCODE_CONFIG_CONTENT` as JSON: `model` (from `--model`), `plugins: [{"package": "$HOME/.aiman/opencode/aiman", "options": {"lean": <providers.json lean>}}]`, `providers` (from `providers.json`), and `update: "disable"` when `AIMAN_OPENCODE_NO_UPDATE=1`. An inherited `OPENCODE_CONFIG_CONTENT` is merged under it (aiman's keys win, `plugins` and `providers` are merged). The JSON is built by `aiman agents opencode-config --model <m>` (hidden), which prints `agenthook.OpenCodeConfig(home, model, inherited string, noUpdate bool) (string, error)` to stdout (inherited from `OPENCODE_CONFIG_CONTENT`, noUpdate from `AIMAN_OPENCODE_NO_UPDATE=1`); the launcher reads it into the variable. |
| Plugin | `~/.aiman/opencode/aiman/server.ts`, a default export `{id: "aiman", setup(ctx, options?)}` with no imports beyond `node:child_process`. Reports go to `aiman session report-agent-session --from-stdin` with `{source: "lifecycle", vendor: "opencode", seq, session_id, state?, ended?, message?}`, only when `AIMAN_ENV=1` and `AIMAN_ID` is set. Events: `session.created` and the first event per session → identity; `session.execution.started` → `working`; `session.execution.succeeded`, `failed`, `interrupted` → `idle`; `permission.asked` → `waiting_input` with the permission's title; `permission.replied` → `working`; `session.deleted` → ended. Cleanup (the function `setup` returns) → ended for the last session. |
| Ready | `composerReadyRe` matches `Ask anything`. Fixture `opencode_ready.txt`. |
| v1 | `agentupdate.StatusNeedsV2 = "needs v2"`; `agentupdate.BelowMinMajor(agent, version string) bool` is true for `opencode` below 2 (false for other agents and for an unparseable version). `Status` reports `needs v2` for such an agent. `m` (move prefix) installs `@opencode/cli`. |
| Shared keys | `aiman agents sync-keys --agent opencode` (`cmd/aiman/agents_sync_keys.go`, `internal/sharedkeys`). `sharedkeys.Sync(ctx, home string, run Runner) (Summary, error)`; `type Runner interface { Run(ctx context.Context, stdin string, argv ...string) (string, error) }` returns combined output. A failed import is an error (never holding the key or the command output) and is not recorded. No Pi auth file is not an error. Reads `~/.pi/agent/auth.json` `anthropic` (only `type: api_key`). Ledger `~/.aiman/shared-keys.json` `{"opencode": {"anthropic": {"id": "aiman-pi-anthropic", "sha256": "<hex>"}}}`, mode 0600. Equal hash: nothing runs. Changed: `opencode auth logout anthropic aiman-pi-anthropic --standalone` when the ledger has one, then `opencode auth import --standalone` with the credential JSON on stdin. The key is never on argv, in `Summary`, in an error or in a log. `Summary{Imported, Unchanged, Skipped int}`. |

## 5. Qwen transcript and usage (P4)

Fixture: `internal/transcript/testdata/qwen_session.jsonl` (also under `internal/usage/testdata/`), a real Qwen Code 0.29.1 session with one shell tool call.

- `transcript.Locate(home, "qwen", id, path, cwd)`: `~/.qwen/projects/<ClaudeSlug(cwd)>/chats/<id>.jsonl`; kind `qwen`. A stored path is used when it is a file inside `~/.qwen/projects/`.
- `transcript.NewQwen() Normaliser`: kind `qwen`, `PositionOffset`. Line `type`: `user` (a `text` part is a `user` item), `assistant` (a `text` part with `thought: true` is a `thinking` item, else an `assistant` item; a `functionCall {id, name, args}` part is a `tool_call` item, input the JSON of `args`), `tool_result` (a `functionResponse {id, name, response}` part sets the result of the tool call with the same id, text from `response.output` else the JSON of `response`; `toolCallResult.status` sets the status), `system` (ignored). Item ids come from the line `uuid` plus the part index.
- `server.NewTranscriptSource` gains `qwen` with root `~/.qwen/projects`.
- `usage.KindQwen = "qwen"`; `KindForPath` returns it for a `.jsonl` under `/.qwen/projects/` with `/chats/` in the path. `usage.ParseQwen(r io.Reader) ([]domain.UsageRecord, int64, error)`: one record per `assistant` line with `usageMetadata`; `Input = promptTokenCount − cachedContentTokenCount`, `Output = candidatesTokenCount + thoughtsTokenCount`, `CacheRead = cachedContentTokenCount`; `Model` from the line's `model`; `ID` from `uuid`; `At` from `timestamp`. The tracker scans `qwen` paths. Unpriced models cost 0.

## 6. Lean prompt (P5)

`setup(ctx, options)` registers, for each provider id in `options.lean`, `ctx.session.hook("context", fn, {providerID: id})`. `fn(event)` deletes `event.tools.execute`, `event.tools.websearch` and `event.tools.webfetch`, and in every `event.system` part of `type: "text"` removes each `<skill>…</skill>` inside `<available_skills>` whose `<name>` is not `aiman` or `aiman-harness`. It also removes the Code Mode section (from a line `# Code Mode` to the next line starting `# `, `<available_skills>` or `<env>`), because it tells the model to call `execute`. Other text is unchanged. With an empty or missing `options.lean`, no `context` hook is registered. OpenCode scopes the hook to the provider, so a cloud model is never changed.

Test: `internal/agenthook/testdata/opencode_lean_test.mjs`, run by `TestP5LeanNode`.
