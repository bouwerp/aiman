# local-models-ux: host-owned local models, detection and management

Design: https://aiman.fyi/a/trq6oerypu4db24toizq/ (rev 3, approved 2026-11-30). This file is the contract the pieces build to; the design page explains why.

Each piece's acceptance tests carry the build tag `lmux_qN`, run with `-tags lmux_qN`. Do not edit them; escalate when one is wrong. The coordinator removes the tags once every piece has landed.

## 1. Host store (Q1) — `internal/infra/config/local_models_host.go`

```go
const LocalModelsFile = "local-models.yaml" // ~/.aiman/local-models.yaml, mode 0600

type HostEndpoint struct {
    ID        string            `yaml:"id"`         // stable; provider key "aiman-"+ID
    Name      string            `yaml:"name"`       // display, renamable
    BaseURL   string            `yaml:"base_url"`   // canonical
    Kind      string            `yaml:"kind"`       // llamacpp | ollama | lmstudio | vllm | openai
    Source    string            `yaml:"source"`     // detected | manual | imported
    Enabled   bool              `yaml:"enabled"`
    Lean      bool              `yaml:"lean"`
    KeyRef    string            `yaml:"key_ref,omitempty"`
    Models    []LocalModelEntry `yaml:"models,omitempty"`   // operator override
    Observed  []LocalModelEntry `yaml:"observed,omitempty"` // last good discovery
    Reachable bool              `yaml:"reachable"`
}
type HostLocalModels struct {
    Rev        int            `yaml:"rev"`
    Endpoints  []HostEndpoint `yaml:"endpoints"`
    Suppressed []string       `yaml:"suppressed,omitempty"` // canonical URLs
    Imported   []string       `yaml:"imported,omitempty"`   // canonical URLs imported from a pushed block
}
func HostLocalModelsPath(home string) string
func LoadHostLocalModels(home string) (HostLocalModels, error) // missing file: zero value, no error
func SaveHostLocalModels(home string, h HostLocalModels) error  // temp file + rename, 0600
func CanonicalBaseURL(raw string) (string, error)
func ValidKeyRef(s string) bool // ^[A-Z_][A-Z0-9_]{0,63}$
func (e HostEndpoint) LocalModel() LocalModel // Name = ID (provider key aiman-<ID>), Models = Models else Observed, Lean, APIKeyEnv = KeyRef
```

`CanonicalBaseURL`: scheme `http` or `https` only; lower-case scheme and host; keep the port; drop a trailing `/`; refuse userinfo, a query or a fragment (`ErrInvalidURL`). `http://LOCALHOST:8080/v1/` → `http://localhost:8080/v1`. An `ID` is `^[a-z0-9][a-z0-9-]{0,30}$`, made from the kind (or the URL host for a manual add), `-2`, `-3` on a clash, and never changes.

## 2. Reconciler (Q1) — `internal/localmodels/reconcile.go`, `detect.go`

```go
var DetectPorts = []int{8080, 11434, 1234, 8000}
type Probe func(ctx context.Context, baseURL, keyRef string) (kind string, models []config.LocalModelEntry, err error)
func HTTPProbe(ctx context.Context, baseURL, keyRef string) (string, []config.LocalModelEntry, error)

type ReconcilerOptions struct {
    Home     string
    Probe    Probe                                                           // nil: HTTPProbe
    Apply    func(ctx context.Context, blocks []config.LocalModel) (Result, error) // nil: Apply with Options{Home}
    Ports    []int                                                           // nil: DetectPorts
    Every    time.Duration                                                   // detection period; 0: 10 minutes
    OnChange func(State)                                                     // after every committed change
    OnFound  func(config.HostEndpoint)                                       // a new candidate
}
type Applied struct {
    OK        bool      `json:"ok"`
    Error     string    `json:"error,omitempty"`
    At        time.Time `json:"at"`
    Conflicts []string  `json:"conflicts,omitempty"`
}
type EndpointState struct {
    config.HostEndpoint
    Provider string  `json:"provider"` // "aiman-"+ID
    Applied  Applied `json:"applied"`
}
type State struct{ Rev int; Endpoints []EndpointState }
type AddRequest struct{ BaseURL, Name, KeyRef string; Lean *bool }
type SetRequest struct{ ID string; Enabled, Lean *bool; Name, KeyRef *string; Models *[]config.LocalModelEntry }

var ErrInvalid, ErrNotFound, ErrUnreachable error

func NewReconciler(opts ReconcilerOptions) *Reconciler
func (r *Reconciler) Run(ctx context.Context)            // detect now, then every Every; applies enabled endpoints after each change; retries a failed apply on the next tick
func (r *Reconciler) List() State
func (r *Reconciler) Detect(ctx context.Context) (State, error)
func (r *Reconciler) Add(ctx context.Context, req AddRequest) (EndpointState, error)
func (r *Reconciler) Set(ctx context.Context, req SetRequest) (EndpointState, error)
func (r *Reconciler) Remove(ctx context.Context, id string) error
func (r *Reconciler) Import(ctx context.Context, blocks []config.LocalModel) error
func (r *Reconciler) LastResult() (Result, bool)          // for the Qwen install, as localModelsHolder.Last did
```

| Rule | Contract |
|---|---|
| One owner | Every method serialises on one goroutine or lock that owns the file, the apply and the state. A probe started before a `Set` merges against the current revision: it can change only `Observed`, `Reachable` and `Kind`. |
| Detect | Probes `http://127.0.0.1:<port>/v1` for each port with `keyRef` empty. An answer at a URL not in the file and not suppressed adds a candidate: `Source: detected`, `Enabled: false`, `Lean: true`, `Reachable: true`, `ID` from the kind. `OnFound` runs once for it. A known URL gets `Observed`, `Reachable: true`, `Kind`. No answer: `Reachable: false`, nothing else changes. A probe never deletes, enables or changes `Name`, `Enabled`, `Lean`, `KeyRef`, `Models`. An empty model list keeps the last `Observed`. |
| Add | Canonical URL (`ErrInvalid` otherwise), `KeyRef` valid or empty (`ErrInvalid`), a credentialed URL whose host is not loopback must be https (`ErrInvalid`). An existing URL is `ErrInvalid` naming its id. Probes it (`ErrUnreachable` with the cause). Adds `Source: manual`, `Enabled: true`, `Lean` default true, removes the URL from `Suppressed`. |
| Set | Unknown id: `ErrNotFound`. Changes only the given fields. `Name` is display only; the provider key stays `aiman-<ID>`. |
| Remove | Unknown id: `ErrNotFound`. A `detected` endpoint's URL is added to `Suppressed`. |
| Apply | After each change, the enabled endpoints (as `LocalModel`) go to `Apply`. Success: every endpoint's `Applied{OK: true, At}` with conflicts. Failure: `Applied{OK: false, Error}` on every enabled endpoint; the file change stays, the providers keep their last good state, and the next tick retries. Disabled endpoints are not passed, so `Apply` removes their providers. |
| Import | For each pushed block whose canonical URL is not in `Imported`: add it (`Source: imported`, `Enabled: true`, `ID` from the block name, `Lean`, `KeyRef` from `APIKeyEnv`, `Models`) unless the URL is already an endpoint, then record the URL in `Imported`. A recorded URL is never imported again, even after a remove. |
| Events | `OnChange(State)` after every committed change. |

`HTTPProbe`: no proxy, no redirects (an authenticated probe with `keyRef` never follows one), 1 s timeout per request, 1 MiB per answer. `GET <base>/models` (`data[].id`); kind from `<base without /v1>/props` (llamacpp, also `n_ctx` when one model), `/api/tags` (ollama), `/api/v1/models` (lmstudio), `/health` 200 with `owned_by: vllm` (vllm), else `openai`.

## 3. Serve wiring and RPCs (Q1) — `internal/server/handlers_local_models.go`

`Server.SetLocalModels(lm LocalModels)` with `type LocalModels interface{ List() localmodels.State; Detect(ctx) (localmodels.State, error); Add(ctx, localmodels.AddRequest) (localmodels.EndpointState, error); Set(ctx, localmodels.SetRequest) (localmodels.EndpointState, error); Remove(ctx, string) error }`. None set: every method answers `unavailable`.

| Method | Params | Result | Refusals |
|---|---|---|---|
| `local_models.list` | `{}` | `{"type":"local_models","rev":n,"endpoints":[EndpointState…]}` | — |
| `local_models.detect` | `{}` | same | session caller `needs_operator` |
| `local_models.add` | `{base_url, name?, key_ref?, lean?}` | `{"type":"local_model","endpoint":EndpointState}` | session `needs_operator`; `ErrInvalid` → `invalid_params`; `ErrUnreachable` → `unreachable` |
| `local_models.set` | `{id, enabled?, lean?, name?, key_ref?, models?}` | same | session `needs_operator`; `ErrNotFound` → `not_found`; `ErrInvalid` → `invalid_params` |
| `local_models.remove` | `{id}` | `{"type":"local_models_removed","id"}` | session `needs_operator`; `not_found` |

The session check runs before params are read. `OnChange` publishes the hub event `local_models` `{rev}`. `OnFound` emits notification `local_model_found` (NeedsYou true, empty session id, detail `found <kind> at <url>; enable it with aiman local-models enable <id>`), which the phone sink pushes (`pushKinds` in `internal/gateway/notify.go`), opening the Host tab, so the operator can enable it from the phone.

`cmd/aiman/serve.go`: build the reconciler from home, call `Import(cfg.LocalModels)` when the config loaded, run it, pass `LastResult().Qwen` to the Qwen install where `localModelsHolder.Last()` was used, and remove `localModelsHolder`. `remotes[].local_models` stays in config for one release (still pushed); `AGENTS.md` notes it is read once.

## 4. CLI (Q2) — `cmd/aiman/local_models_cmd.go`

`aiman local-models [list] [--json]`, `detect`, `add <url> [--name N] [--key-env VAR] [--no-lean]`, `enable <id>`, `disable <id>`, `lean on|off <id>`, `rename <id> <name>`, `remove <id>`; `--remote NAME` runs the call on that remote over the RPC stream (`usecase.ServeRPC`). A pure parser `localModelsArgs(args []string) (method string, params map[string]any, remote string, ok bool)`. `list` prints `ID  NAME  KIND  URL  ENABLED  LEAN  REACHABLE  MODELS  APPLIED`. An `unknown method` answer prints `the host's aiman is too old for local models; update it (aiman host update)`.

## 5. TUI (Q3) — `internal/ui/local_models.go`

Agent API page key `l` opens "Local models on <host>". Pure helpers tested on their own: `localModelRow(e localmodels.EndpointState) string` (contains id, kind, URL, `on`/`off`, `lean`/`full`, `down` when unreachable, `error: …` when the apply failed, and `candidate` for a detected endpoint not enabled) and `localModelsKey(key string, e localmodels.EndpointState) (method string, params map[string]any, confirm string)` for `space` (enable/disable; enabling a detected endpoint returns a confirm text that contains `trusts the service`), `L` (lean toggle), `x` (remove, confirm), `d` (detect). `a` opens a URL form. Messages route in `routeRemoteServiceMsg`; the hub event `local_models` rereads the page.

## 6. Gateway and OpenAPI (Q4)

`local_models.list` in `deviceReadMethods`; `local_models.detect`, `add`, `set`, `remove` in `deviceDestructiveMethods`. `deviceLocalModelsParamsOK(method string, params json.RawMessage) bool` is false for `local_models.add` or `local_models.set` with a `key_ref` key; the gateway answers 403 `forbidden` with `data.reason: "key_ref is host-only"`. `api/openapi.yaml` lists the five methods, the event `local_models` and the notification kind.
