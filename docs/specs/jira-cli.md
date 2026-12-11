# jira-cli: one Jira integration for every agent

**Revision:** 1 · **Size:** project · **Status:** approved · **Design:** `.aiman_design_jira.md` (approved)

This spec turns the approved design into a contract. Pieces: J1 (client, auth file, migration, markdown to ADF, `auth` commands), J2 (every other command), J3 (guard, skill, config push, callers). J1 has its acceptance tests; J2 and J3 get theirs when they start.

## Operator answers

| Question | Answer |
|---|---|
| Q1: Jira only, or Confluence too? | Jira only. The guard refuses every Atlassian MCP tool that is not clearly a Confluence tool. |
| Q2: what happens to the token in the host config? | The host migrates it into `jira-auth.json` as kind `classic` and removes it from the YAML. `auth check` warns until a scoped token replaces it. |

## Rules for every piece

1. `aiman jira` is a plain CLI. It does not call `aiman serve`.
2. The token never goes on argv, into stdout, into stderr, into an error, into a log or into the ledger.
3. Each machine has its own token in `~/.aiman/jira-auth.json`. Nothing pushes the file.
4. Every command prints JSON on stdout. A failure prints `{"error":{"code":"<code>","message":"<text>"}}` on stderr and exits non-zero (`errUsage`).
5. Error codes: `jira_unconfigured`, `jira_unauthorized`, `jira_writes_off`, `jira_params`, `jira_token_argv`, `jira_api`.
6. Writes take markdown and send ADF. Reads print markdown (J2).

## Auth file (J1)

Path: `AuthPath(aimanDir)`. `AIMAN_JIRA_AUTH_FILE` overrides it. Otherwise it is `<aimanDir>/jira-auth.json`.

```json
{
  "kind": "scoped",
  "site": "https://example.atlassian.net",
  "email": "dev@example.com",
  "cloud_id": "3f1c0e1a-…",
  "token": "<secret>",
  "expires_at": "2027-03-01T00:00:00Z",
  "checked_at": "2026-12-11T09:00:00Z"
}
```

| Field | Rule |
|---|---|
| `kind` | `scoped` or `classic` (`KindScoped`, `KindClassic`). Anything else is refused. |
| `site` | `NormalizeSite` form: scheme and host, no path, no trailing slash. |
| `email` | Required. |
| `cloud_id` | Required for `scoped`. Empty for `classic`. |
| `token` | Required. No whitespace. |
| `expires_at` | Optional. Midnight UTC of the date given to `--expires`. Omitted when zero. |
| `checked_at` | Time of the last successful `GET /rest/api/3/myself`. Omitted when zero. |

`LoadAuth(path)` reads the file. A missing file gives an error for which `errors.Is(err, os.ErrNotExist)` is true. A bad file gives an error that does not hold the file's bytes.

`StoreAuth(path, a)`:

1. Validates the fields above. A validation error never holds the token.
2. Creates the parent directory with mode 0700 when it does not exist.
3. Writes a temporary file in that directory with mode 0600, then renames it over `path`. A reader never sees half a file.

`NormalizeSite(raw)`:

- A bare host (`example.atlassian.net`) gets `https://`.
- An `https://` URL keeps its scheme and host.
- An `http://` URL is allowed only for a loopback host (`127.0.0.1`, `::1`, `localhost`). Tests use it.
- A trailing slash is removed. A path other than `/`, a query or a fragment is refused. An empty value is refused.

## Host migration (J1)

`MigrateFromConfig(home string, cfg Config) (migrated bool, err error)`. `Config` is the existing `jira.Config`; the caller fills `URL`, `Email` and `APIToken` from the host's `integrations.jira`.

1. When `cfg.APIToken` is empty, it does nothing and returns `false, nil`.
2. When the auth file (`AuthPath(<home>/.aiman)`) exists, it does nothing and returns `false, nil`. It does not touch the YAML.
3. Otherwise it stores `{kind: classic, site: NormalizeSite(cfg.URL), email: cfg.Email, token: cfg.APIToken}`.
4. Only after that store succeeds, it removes the key `integrations.jira.api_token` from `<home>/.aiman/config.yaml`. It edits the YAML node tree, so every other key stays. It writes through a temporary file and a rename and keeps mode 0600. It returns `true, nil`.
5. When step 4 fails, the auth file stays and the error is returned. The token stays in the YAML until J3's push (without `api_token`) replaces the host config.

J3 calls it at the start of `aiman serve` and `aiman-trigger`. Errors never hold the token.

## Client (J1)

```go
var APIGateway = "https://api.atlassian.com" // tests replace it

type Client struct {
    Auth  Auth
    HTTP  *http.Client                                     // nil: 30s timeout
    Sleep func(ctx context.Context, d time.Duration) error // nil: a timer that honours ctx
    Raw   func(body []byte)                                // J2's --raw: each response body
}
func NewClient(a Auth) (*Client, error)
func (a Auth) BaseURL() string
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error
func (c *Client) Myself(ctx context.Context) (User, error)
func (c *Client) Search(ctx context.Context, opts SearchOptions) (SearchResult, error)
```

- Base URL: `scoped` is `APIGateway + "/ex/jira/" + cloud_id`. `classic` is `site`.
- Every request has `Authorization: Basic base64(email:token)` and `Accept: application/json`. A body is JSON with `Content-Type: application/json`.
- `path` starts with `/rest/`. It may hold a query string.
- `Do` decodes a 2xx body into `out` when `out` is not nil. It reads at most 8 MiB.
- 429: the client waits for `Retry-After` and sends the same request again, with the same body. A missing or unreadable header waits 5s. A wait is at most 60s. There are at most 2 retries (3 requests). After that the error is an `*APIError` with status 429.
- 401: the error is `ErrUnauthorized`. Its text is exactly `jira_unauthorized: token past its expiry date, revoked (unused) or missing a scope; run aiman jira auth set`.
- Other non-2xx: `*APIError{Status, Messages}`. `Messages` comes from Jira's `errorMessages` and `errors` values. The client removes the token from every error text.
- `User` is `{accountId, displayName, emailAddress}` from `GET /rest/api/3/myself`.

### Search

```go
const MaxSearchPages = 20
type SearchOptions struct {
    JQL           string
    Fields        []string // empty: summary, status, issuetype, assignee, updated
    Limit         int      // 0: 50
    NextPageToken string   // continue an earlier search
}
type SearchResult struct {
    Issues        []json.RawMessage `json:"issues"`
    NextPageToken string            `json:"next_page_token,omitempty"`
    Pages         int               `json:"pages"`
}
```

`Search` sends `POST /rest/api/3/search/jql` with `{"jql", "fields", "maxResults", "nextPageToken"}`. `nextPageToken` is left out when empty. `maxResults` is the issues still wanted, at most 100. It follows `nextPageToken` until it has `Limit` issues, the answer has no token, or it has sent `MaxSearchPages` requests. `NextPageToken` in the result is the last token Jira sent when the search stopped early, else empty. `Issues` holds at most `Limit` issues.

### Cloud id

`DiscoverCloudID(ctx, hc *http.Client, site string) (string, error)` sends `GET <site>/_edge/tenant_info` with no credentials and returns its `cloudId`. An empty id or a non-2xx answer is an error. `auth set` then needs `--cloud-id`.

## Markdown to ADF (J1)

`MarkdownToADF(md string) (json.RawMessage, error)` returns `{"type":"doc","version":1,"content":[…]}`. Empty or blank input gives `"content":[]`. Input that is not valid UTF-8, or is over 1 MiB, is an error.

### Blocks

| Markdown | ADF |
|---|---|
| Lines with no blank line between them | one `paragraph`. A single line break is a soft break and becomes one space. Leading and trailing spaces of each line are removed. |
| `# ` to `###### ` | `heading` with `attrs.level` 1-6. Trailing ` #…` is removed. Seven `#` or `#` with no space is paragraph text. A heading is one line and ends the paragraph before it. |
| `- `, `* `, `+ ` | `bulletList` of `listItem`. The three markers can mix in one list. |
| `1. ` or `1) ` | `orderedList`. `.` and `)` can mix in one list. `attrs.order` is set only when the first number is not 1. At one indent, a change between a bullet marker and a number starts a new list. |
| item text | the item's first block is a `paragraph`. |
| nested item | a marker indented 2 or more spaces past the parent's marker starts a nested list inside the parent `listItem`, after its paragraph. A tab is 4 spaces. A nested list can be the other kind. |
| non-marker line indented under an item | continues that item's paragraph. |
| blank line | does not end a list when the next non-blank line is a marker at the same indent or deeper. |
| ```` ```lang ```` … ```` ``` ```` or `~~~` | `codeBlock`. `attrs.language` only when a language is given. One `text` node holds the lines joined by `\n`, with no last newline, no marks and no inline parsing. An empty block has no `content`. An unclosed fence runs to the end. |
| `> ` lines | `blockquote`. The text after `>` (one space removed) is parsed as blocks. `>` alone is a blank line inside the quote. |
| `---`, `***` or `___` alone on a line | `rule`. There are no setext headings. |
| tables, raw HTML | paragraph text, unchanged. |

### Inline

| Markdown | ADF |
|---|---|
| `**x**`, `__x__` | mark `strong` |
| `*x*`, `_x_` | mark `em`. `_` inside a word is text (`snake_case_name`). |
| `~~x~~` | mark `strike` |
| `` `x` `` | mark `code`. No parsing inside. |
| `[text](url)` | mark `link` with `attrs.href`. Only `http`, `https` and `mailto` URLs. Any other URL leaves the whole span as text. The link text may hold marks. |
| `<https://…>` | link whose text is the URL. A bare URL stays text. |
| `\` before ASCII punctuation | the punctuation as text. |
| `\` or two or more spaces at the end of a line that another line of the same paragraph follows | `hardBreak`. At the end of the paragraph they are removed. |
| `@[ID]` | `mention` with `attrs.id`. ID is `[A-Za-z0-9:_-]+`. |
| `@[ID\|Name]` | `mention` with `attrs.id` and `attrs.text` `@Name`. |

- `@[` starts a mention only at the start of the text or after a character that is not a letter or digit. `me@[x]` is text.
- Text splits into `text` nodes where the marks change. Next nodes with the same marks merge. There are no empty text nodes.
- Marks on a node are in a fixed order: `strong`, `em`, `strike`, `code`, `link`. A node with no marks has no `marks` key.
- Mentions take an account id because ADF needs one. `aiman jira user QUERY` (J2) finds it.

## Commands (J1: registry and `auth`)

`cmd/aiman/jira_cmd.go` holds the registry. `main.go` adds `case "jira": runJira(context.Background(), rest[1:], os.Stdin, os.Stdout, os.Stderr)`.

```go
type jiraCommand struct {
    run   func(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error
    write func(args []string) bool // nil: a read
    usage string
}
var jiraCommands = map[string]jiraCommand{}
func registerJira(name string, cmd jiraCommand) // panics on a second registration
func runJira(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error
```

`runJira`, in this order:

1. No args or an unknown command: usage on stderr, `errUsage`.
2. Any arg `--token`, `--api-token`, `--secret`, or one of those with `=value`: `jira_token_argv` with the text `pass the token on stdin: aiman jira auth set`. Nothing runs.
3. `--help` or `-h`: the command's usage on stdout.
4. A write (`write(args)` true) while `jira.writes` is `off` or `false` (any case) in `~/.aiman/config.yaml`: `jira_writes_off`. The command's `run` is not called. A missing or unreadable config is on.
5. The command's `run`.

Config: `Config.Jira JiraCLIConfig` with YAML key `jira` on the host `Config`, beside `slack`, not under `integrations`. `JiraCLIConfig{Writes string}` has `WritesOn() bool` like `SlackConfig`.

### `aiman jira auth`

| Command | Behaviour |
|---|---|
| `auth set --site S --email E [--cloud-id ID] [--expires YYYY-MM-DD] [--classic]` | Reads the token from the first line of stdin (a prompt on stderr when stdin is a terminal). Empty: `jira_params`. Normalizes the site. Without `--classic` and `--cloud-id` it calls `DiscoverCloudID`; a failure is `jira_params` naming `--cloud-id`. Calls `GET /rest/api/3/myself` with the new values. 401: `jira_unauthorized`, nothing saved. Then stores the file with `checked_at` now. Prints `{ok, kind, site, email, cloud_id, account_id, display_name, expires_at}`. |
| `auth set --remote NAME …` | Runs on the laptop. Finds NAME with `config.FindRemote`; a miss is `jira_params` before any ssh. Reads the token from the laptop's stdin; empty is `jira_params` before any ssh. Runs one `ssh -o BatchMode=yes -o ForwardAgent=no <user@host> '$HOME/.local/bin/aiman jira auth set --site … --email … [--cloud-id …] [--expires …] [--classic]'`, every value quoted with `shellx.Quote`, the token plus a newline on ssh's stdin. ssh's stdout is copied unchanged; its stderr is relayed. Exit 255 is `jira_api` naming the target; another non-zero exit is `errUsage`. The token is stored on the host only. |
| `auth status` | Reads the file. No network. Prints `{kind, site, email, cloud_id, expires_at, checked_at, path}`. A missing file is `jira_unconfigured`. |
| `auth check` | Calls `/myself`, then rewrites the file with `checked_at` now. Prints `{ok, kind, site, email, cloud_id, account_id, display_name, expires_at, days_left, warnings}`. `warnings` (always an array) holds `classic token: full user rights on the site; replace it with a scoped token (aiman jira auth set)` for kind `classic`, and `token expires on <date> (<n> days); create a new one and run aiman jira auth set` when `expires_at` is 14 days away or less. 401 is `jira_unauthorized`. |

`--expires` takes `YYYY-MM-DD`. A bad value or a past date is `jira_params`. The auth file stores midnight UTC of that date.

## Commands (J2)

Every command answers JSON. `--raw` prints Jira's response bodies, one per line, for reads only; on a write it is `jira_params`. `KEY` defaults to `$AIMAN_ISSUE` where the table says so.

| Command | Kind | Behaviour |
|---|---|---|
| `search '<JQL>' [--fields a,b] [--limit N] [--next T]` | read | `Client.Search`; prints issues (key, summary, status, type, assignee, updated) and `next_page_token` |
| `issue [KEY] [--comments] [--raw]` | read | markdown of summary, description, status, type, assignee, parent, subtasks, issue links and remote links; `--comments` adds comments |
| `mine` | read | `assignee = currentUser() AND statusCategory != Done ORDER BY updated DESC` |
| `comments KEY` | read | newest last, body as markdown |
| `transitions KEY` | read | names, ids and target status |
| `fields [--project P]` | read | field ids, names and types; custom fields marked |
| `projects` | read | keys and names |
| `types --project P` | read | issue types from createmeta |
| `user QUERY` | read | account ids, names; never an email the API hides |
| `attach get KEY [--name N] --out DIR` | read | downloads attachments into DIR; never overwrites a file |
| `links KEY` | read | issue links and remote links |
| `create --project P --type T --summary S [--file F] [--parent K] [--field k=v]` | write | description from markdown |
| `edit KEY [--summary S] [--file F \| --adf F] [--field k=v] [--labels +a,-b]` | write | sends only the fields named; `--file` replaces the description and loses ADF-only nodes (tables, media, panels, mentions); `--adf` sends raw ADF JSON |
| `comment KEY (--file F \| --text T \| --adf F)` | write | markdown to ADF |
| `transition KEY <name\|id> [--comment-file F]` | write | name matches the transition or its target status, ignoring case |
| `assign KEY <account\|me\|none>` | write | |
| `link KEY --to K --type T` | write | |
| `worklog KEY --time 1h30m [--comment T]` | write | |

## Guard, skill, config and callers (J3)

- `jira-guard.sh` (Claude PreToolUse, marker `jira-guard.sh`), exits 2 with a pointer to `aiman jira` when `AIMAN_ENV=1`, else exits 0. Two groups, one script:
  - matcher `mcp__.*([Aa]tlassian|[Jj]ira).*`: refuses every tool whose name does not hold `confluence` or `Cql` (any case). So Rovo `search`, `fetch` and `getAccessibleAtlassianResources` are refused. Tests pin real Rovo tool names.
  - matcher `Bash`: refuses a command that runs `acli jira`.
- The guard covers Claude only. For other agents the skill and the task-file line are the control.
- `secret-guard.sh` also matches `.aiman/jira-auth.json`.
- `skills.JiraFirstLine`, the skill's `## Jira` section and its description: use `aiman jira` for all Jira; send a failure to the operator.
- `AIMAN_ISSUE`: `SessionRuntimeEnv` sets it from the session's issue key.
- `MarshalServeConfig` leaves out `integrations.jira.api_token` for a host whose serve probe prints `JIRA_AUTH=ok` (a valid auth file). URL, statuses and fields are still pushed.
- `aiman serve` and `aiman-trigger` call `MigrateFromConfig` at start. Serve's create flow, `aiman-trigger` and the laptop TUI picker read their own machine's `jira-auth.json` through `NewClient`. The picker keeps its own status JQL.
- The setup wizard runs `aiman jira auth set` instead of saving `api_token` in the YAML.

## Decisions

| # | Decision |
|---|---|
| 1 | A scoped personal API token, not 3LO. No client secret, no refresh race. Scopes limit agents. |
| 2 | A plain CLI on the host, no serve RPC, as `aiman slack`. |
| 3 | One token per machine in `~/.aiman/jira-auth.json`. It is never pushed. |
| 4 | Markdown in, ADF out. Reads print markdown. |
| 5 | The host migration copies the token into the auth file before the push stops sending it. |
| 6 | The guard refuses every Atlassian MCP tool that is not clearly Confluence, plus `acli jira`. Tests use real Rovo names. |
| 7 | Edits send only named fields. `--file` replaces and loses ADF-only nodes. `--adf` sends raw ADF. |
| 8 | Store `expires_at` and warn 14 days before it. The 401 text names expiry, revoke and scope. No rate-limit claim. |
| 9 | `AIMAN_ISSUE`; `types`, `attach get`, `links`; parent, subtasks and links on `issue`. The picker keeps its JQL. |
| 10 | The secret guard adds only `jira-auth.json`. `jira.writes` is on host `Config`. The setup wizard uses `auth set`. |
| 11 | `tenant_info` first, `--cloud-id` when it fails. |
| 12 | This spec comes before J1. |
| 13 | The guard is Claude only; the skill line covers other agents. |
| 14 | Q1: Jira only. Q2: migrate the host token as `classic` and warn until a scoped token replaces it. |

Rejected: 3LO OAuth (a secret on the host, 90-day refresh rotation). Keeping `api_token` in the pushed config (any agent on any host reads it).

## Acceptance tests

| Piece | Files | Command |
|---|---|---|
| J1 | `internal/infra/jira/auth_acceptance_test.go`, `client_acceptance_test.go`, `mdadf_acceptance_test.go`, `cmd/aiman/jira_auth_acceptance_test.go` | `go test ./internal/infra/jira -run 'TestAuth\|TestMarkdownADF\|TestRetryAfter\|TestSearchJQL\|TestMigrate'` and `go test ./cmd/aiman -run TestJiraAuth` |
| J2 | to come | `go test ./cmd/aiman -run 'TestJira'` |
| J3 | to come | `go test ./internal/agenthook ./internal/aimanskill ./internal/infra/config -run 'Jira'` |
