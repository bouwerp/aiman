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

Each command is one `registerJira` name in `cmd/aiman/jira_<name>_cmd.go` (`attach` takes the subcommand `get`). Reads have a nil `write`; every write command's `write` returns true for any args, so `jira.writes: off` refuses it before `run` and before any request.

### Common rules

- Output is one JSON value on stdout (`jiraWrite`). Errors are `{"error":{"code","message"}}` on stderr (rule 4).
- No auth file: `jira_unconfigured`, no request. 401: `jira_unauthorized`. Any other non-2xx or transport failure: `jira_api`, the message carrying Jira's `errorMessages` and `errors`.
- A missing or malformed flag, a missing argument, or two sources where one is allowed is `jira_params` before any request.
- `KEY` must match `^[A-Za-z][A-Za-z0-9_]*-[0-9]+$` or be all digits; anything else (a `/`, `?`, space, `..`, empty) is `jira_params` before any request. `--to` and `--parent` follow the same rule.
- `issue` alone defaults `KEY` to `$AIMAN_ISSUE`; with neither, `jira_params` naming `AIMAN_ISSUE`.
- `--raw` on a read sets `Client.Raw` and prints each Jira response body compacted to one line, one per line, instead of the shaped answer. `--raw` on a write is `jira_params` naming `--raw`, no request.
- Markdown inputs (`--file F`, `--text T`, `--comment T`, `--comment-file F`) go through `MarkdownToADF`. `--file -` reads stdin. A file that cannot be read is `jira_params`. `--adf F` sends the file's JSON as it is; it must be an object with `"type":"doc"`, else `jira_params`.
- `--field k=v` sends the string `v`; `--field k:=JSON` sends the JSON value (`customfield_10016:=5` is the number 5). No `=` is `jira_params`.
- ADF read back is markdown through the `adf.go` reader (exported for J2). Times and dates are Jira's strings, unchanged.
- An issue URL is `<site>/browse/<KEY>` from the auth file's site, also for a scoped token.

### Reads

| Command | Requests | Output |
|---|---|---|
| `search '<JQL>' [--fields a,b] [--limit N] [--next T]` | `Client.Search`: `jql`, `maxResults` from `--limit`, `nextPageToken` from `--next`; `--fields` adds its names to the default five | `{"issues":[{key, summary, status, type, assignee, updated[, fields]}], "next_page_token"?}`. `status` and `type` are names, `assignee` the display name (`""` when unassigned). `fields` (Jira's values of the `--fields` names) only with `--fields`. `next_page_token` only when the search stopped early. No JQL: `jira_params`. |
| `issue [KEY] [--comments]` | `GET /rest/api/3/issue/KEY`, `GET /rest/api/3/issue/KEY/remotelink`; with `--comments` the comment pages below | `{key, url, summary, status, type, assignee, description, parent: {key, summary}\|null, subtasks: [{key, summary, status}], links: [link], remote_links: [{title, url}], comments?: [comment], markdown}`. `description` is the description as markdown. `markdown` is the whole issue as one markdown document (heading with key and summary, the fields, description, parent, subtasks, links, remote links, comments). `comments` only with `--comments`. |
| `mine` | `Client.Search` with `assignee = currentUser() AND statusCategory != Done ORDER BY updated DESC` | as `search` |
| `comments KEY` | `GET /rest/api/3/issue/KEY/comment?orderBy=created&startAt=<n>&maxResults=100`, following `startAt` until `total` | `{key, comments: [{id, author, created, updated, body}]}`, oldest first; `author` the display name, `body` markdown |
| `transitions KEY` | `GET /rest/api/3/issue/KEY/transitions` | `{key, transitions: [{id, name, to}]}`, `to` the target status name |
| `fields` | `GET /rest/api/3/field` | `{fields: [{id, name, type, custom}]}`, `type` from `schema.type` (`""` when none) |
| `fields --project P` | `GET /rest/api/3/issue/createmeta/P/issuetypes`, then `…/issuetypes/<id>` per type (the page's `fields` array, or `results` where a site answers that); pages follow `startAt` until `total` | `{project, fields: [{id, name, type, custom, types}]}`, each field once, `types` the issue type names that have it in createmeta order, `custom` true for a `customfield_` id or a `schema.custom` |
| `projects` | `GET /rest/api/3/project/search?startAt=<n>&maxResults=50`, following pages until `isLast` | `{projects: [{id, key, name}]}` |
| `types --project P` | `GET /rest/api/3/issue/createmeta/P/issuetypes` | `{project, types: [{id, name, subtask}]}`. No `--project`: `jira_params`. |
| `user QUERY` | `GET /rest/api/3/user/search?query=<QUERY, URL-encoded>` | `{users: [{account_id, name, active, email?}]}`; `email` only when Jira sent one |
| `links KEY` | the issue and remotelink requests of `issue` | `{key, links: [link], remote_links: [{title, url}]}` |
| `attach get KEY [--name N] --out DIR` | `GET /rest/api/3/issue/KEY?fields=attachment`, then `GET /rest/api/3/attachment/content/<id>` on the API base per file | below |

`link` is `{type, relation, key, summary, status}`: `type` the link type name, `relation` the type's `outward` text when the other issue is `outwardIssue` and its `inward` text when it is `inwardIssue`, read from this issue's side, in Jira's order.

`attach get`:

- `--out` is required; DIR is created 0700 when missing. `--name N` keeps only the attachment whose filename is exactly N; no such name is `jira_params` listing the names, and nothing is downloaded.
- The attachment's `content` URL from Jira is never fetched (it is on the site, not the API base, and credentials never go to a URL Jira sent).
- An attachment is refused, not requested and listed in `refused` with a `reason`, when its filename is empty, `.` or `..`, holds `/`, `\`, NUL or another control character, or starts with `/`; when its `size` is over 100 MiB; or when `DIR/<filename>` exists (never overwritten; the file is created with `O_EXCL` and mode 0600, so a symlink is never followed). A download that passes 100 MiB stops, and its partial file is removed and refused.
- Output `{key, dir, files: [{id, name, path, size}], refused: [{id, name, reason}]}`. Refusals do not make the command fail.

### Writes

| Command | Request | Output |
|---|---|---|
| `create --project P --type T --summary S [--file F \| --adf F] [--parent K] [--field k=v]…` | `POST /rest/api/3/issue` `{"fields": {project: {key: P}, issuetype: {name: T} (or {id: T} when T is all digits), summary, description?, parent?: {key: K}, <k>: <v>…}}`; `description` only with `--file` or `--adf` | `{key, id, url}` |
| `edit KEY [--summary S] [--file F \| --adf F] [--field k=v]… [--labels +a,-b]` | `PUT /rest/api/3/issue/KEY` alone: no read first. `fields` holds only the named fields (`--file`/`--adf` set `description`); `--labels` sends `update: {labels: [{add: a}, {remove: b}]}` in the given order, and `update` is left out without it; `fields` is left out when only labels change | `{ok, key, fields}`, `fields` the names sent in `fields`, sorted |
| `comment KEY (--file F \| --text T \| --adf F)` | `POST /rest/api/3/issue/KEY/comment` `{"body": ADF}` | `{ok, key, id, url}`, `url` `<site>/browse/KEY?focusedCommentId=<id>` |
| `transition KEY <name\|id> [--comment-file F]` | `GET …/KEY/transitions`, then `POST …/KEY/transitions` `{"transition": {"id"}}` plus `update: {comment: [{add: {body: ADF}}]}` with `--comment-file` | `{ok, key, transition: {id, name, to}}` |
| `assign KEY <accountId\|me\|none>` | `PUT /rest/api/3/issue/KEY/assignee` `{"accountId": …}`; `me` reads `/myself` first; `none` sends `null` | `{ok, key, account_id}` (`null` for none) |
| `link KEY --to K --type T` | `POST /rest/api/3/issueLink` `{type: {name: T}, inwardIssue: {key}, outwardIssue: {key}}` so that Jira shows "KEY <T's outward text> K" (`link A --to B --type Blocks`: A blocks B). The implementation confirms the side against a live site once, since Jira's naming of the two sides is easy to invert; the tests pin only that both keys are sent. | `{ok, key, to, type}` |
| `worklog KEY --time D [--comment T]` | `POST /rest/api/3/issue/KEY/worklog` `{timeSpent, comment?: ADF}` | `{ok, key, id, time_spent}` |

- `transition` matches, in order: an all-digit argument equal to a transition id; transition names equal to it ignoring case; target status names equal to it ignoring case. The first step with matches decides: one match is used, more than one is `jira_params` listing those, none at any step is `jira_params` listing every transition as `name (id) → status`. Nothing is posted then.
- `--time` is units `w`, `d`, `h`, `m` in that order, each at most once, positive integers, no spaces (`1h30m`, `45m`, `1d4h`). It is sent as Jira's own format with a space between units (`1h 30m`), so the site's day and week lengths apply. Anything else (`90`, `0m`, `1.5h`, `30m1h`, `1h1h`) is `jira_params`.

## Guard, skill, config and callers (J3)

### Guard hook

`agenthook.JiraGuardMarker` is `jira-guard.sh`. `EnsureOnHost` writes `~/.aiman/hooks/jira-guard.sh` and, when `~/.claude` exists, adds two Claude PreToolUse groups that run that one script:

| Matcher | Refuses |
|---|---|
| `mcp__.*([Aa]tlassian\|[Jj]ira).*` (`agenthook.JiraGuardMCPMatcher`) | every tool whose `tool_name` does not hold `confluence` or `cql` in any case |
| `Bash` | a command that runs `acli jira`: `acli`, one or more spaces, `jira`, where `acli` is at the start or after a character that is not a letter, digit, `_` or `-` |

- The script reads the hook payload on stdin. It decides on `tool_name` for an MCP tool and on `tool_input.command` for Bash. The JSON may have spaces after `:`. It never decides on other input fields: a Jira tool whose input holds `cql` is still refused.
- `AIMAN_ENV` is not `1`: exit 0, no output.
- A refusal exits 2. Stderr holds `use aiman jira`, `the aiman skill's Jira section` and `tell the operator`. Stdout is empty.
- Anything else exits 0 with no output.
- A second install changes nothing. An existing group with the marker and an old matcher gets the right matcher; there are never more than two groups with the marker. Other groups stay.
- Real tool names the tests pin. Refused: `mcp__plugin_atlassian_atlassian__getJiraIssue`, `…__search`, `…__fetch`, `…__getAccessibleAtlassianResources`, `…__atlassianUserInfo`, `…__searchJiraIssuesUsingJql`, `mcp__claude_ai_Atlassian__createJiraIssue`, `mcp__claude_ai_Atlassian_MCP__authenticate`, `mcp__jira__jira_get_issue`. Allowed: `…__searchConfluenceUsingCql`, `…__getConfluencePage`, `mcp__claude_ai_Atlassian__createConfluencePage`.
- The guard covers Claude only. For other agents the skill and the task-file line are the control.

`secret-guard.sh` also refuses (exit 2) a Bash command whose payload holds `.aiman/jira-auth.json`, inside a session only. Its stderr for that path names `aiman jira`.

### Skill and task file

- `skills.JiraFirstLine` is one list item, `- **Jira.** …\n`, holding `` `aiman jira` ``, `the aiman skill's Jira section`, `Do not use any other Jira integration`, `acli` and `tell the operator`. `writeTaskFile` writes it in `## Guardrails`, after `SlackFirstLine`.
- SKILL.md frontmatter `description` holds `only through aiman jira, never another Jira integration`.
- SKILL.md `## Jira` holds `Do not use any other Jira integration`, `even when your tools list one`, `acli`, `stop and tell the operator`, `jira_writes_off`, `$AIMAN_ISSUE`, `aiman jira issue`, `aiman jira search`, `aiman jira comment`, `aiman jira transition` and `aiman jira auth`. It never says to read `jira-auth.json`.

### `AIMAN_ISSUE`

`usecase.SessionRuntimeEnv` sets `AIMAN_ISSUE` to the session's `IssueKey` with spaces trimmed. An empty or blank key leaves the variable out.

### Probe and config push

- `jira.AuthState(path string) string` reads the auth file at `path` without the network: `ok` (valid `scoped`), `classic` (valid `classic`), `missing` (no file) or `invalid` (anything else).
- `aiman jira auth state` prints `AuthState(AuthPath(~/.aiman))` and a newline on stdout and exits 0. It honours `AIMAN_JIRA_AUTH_FILE`.
- The serve probe (`remotesvc.ProbeScript(KindServe)`, not the trigger's) prints `JIRA_AUTH=<word>` from `"$HOME/.local/bin/aiman" jira auth state` before `---LOGS---`. An old binary prints nothing after `=`.
- `ParseProbe` sets `domain.Daemon.JiraAuth` to `ok`, `classic`, `missing` or `invalid`, else `""`. A line after `---LOGS---` does not count. `Daemon.JiraAuthOnHost()` is true for `ok` and `classic`.
- `config.ServeConfigOptions{JiraAuthOnHost bool}`; `(*Config).MarshalServeConfigWith(host, opts)`. With `JiraAuthOnHost` the YAML has no `integrations.jira.api_token` key and no token text; `url`, `email`, `transition_status`, `issue_statuses` and `acceptance_criteria_field` are still pushed. Without it the token is pushed as before. `MarshalServeConfig(host)` is `MarshalServeConfigWith(host, ServeConfigOptions{})`. Neither changes the receiver.
- The TUI's serve-config push passes `JiraAuthOnHost` from that host's last serve probe. No probe is false.

### Callers

- `jira.ProviderFromHome(home string, cfg Config) (*Provider, error)`:
  - auth file at `AuthPath(<home>/.aiman)` valid: requests go to `Auth.BaseURL()` with Basic `email:token` from the file. `cfg.URL`, `cfg.Email` and `cfg.APIToken` are not used. `cfg.IssueStatuses` and `cfg.AcceptanceCriteriaField` still apply. The error is nil.
  - no file: the provider uses `cfg` as `NewProvider` does. The error is nil.
  - a file that does not load: the provider uses `cfg` and the error is not nil. No error text holds a token.
- `aiman serve` and `aiman-trigger` call `MigrateFromConfig` once at start (a failure is logged, never fatal), then build their provider with `ProviderFromHome`. The laptop TUI picker (`searchJira`) uses `ProviderFromHome` on the laptop's home. The picker keeps its own status JQL.
- The setup wizard has no API token input and never writes `APIToken`; a value already in the config stays. Its screen tells the operator to run `aiman jira auth set` (and `--remote NAME` for a host).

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

## Deviations from the approved design

1. The push drops `api_token` when the probe says `ok` or `classic` (`Daemon.JiraAuthOnHost`). The design names `ok` only.
2. The setup wizard does not run `aiman jira auth set`. It has no token input and tells the operator to run it.
3. `JiraConfig.APIToken` is `omitempty`, so a config with an empty token has no `api_token` key.
4. `link KEY --to K` sends KEY as `outwardIssue` and K as `inwardIssue`. No check against a live site has run yet.
5. `upsertGuardGroups` is a general helper in `internal/agenthook/jira_guard.go`. The memory guard keeps its own `upsertMemoryGuardHooks`.
6. `aiman jira auth state` and `jira.ProviderFromHome` are added; the design's command table does not list them.

## Acceptance tests

| Piece | Files | Command |
|---|---|---|
| J1 | `internal/infra/jira/auth_acceptance_test.go`, `client_acceptance_test.go`, `mdadf_acceptance_test.go`, `cmd/aiman/jira_auth_acceptance_test.go` | `go test ./internal/infra/jira -run 'TestAuth\|TestMarkdownADF\|TestRetryAfter\|TestSearchJQL\|TestMigrate'` and `go test ./cmd/aiman -run TestJiraAuth` |
| J2 | `cmd/aiman/jira_j2_acceptance_test.go` | `go test ./cmd/aiman -run TestJiraCmd` |
| J3 | `internal/agenthook/jira_guard_acceptance_test.go`, `internal/aimanskill/jira_skill_acceptance_test.go`, `internal/infra/skills/jira_acceptance_test.go`, `internal/usecase/jira_env_acceptance_test.go`, `internal/infra/config/jira_push_acceptance_test.go`, `internal/infra/remotesvc/jira_probe_acceptance_test.go`, `internal/infra/jira/provider_home_acceptance_test.go`, `internal/ui/setup_jira_acceptance_test.go`, `cmd/aiman/jira_auth_state_acceptance_test.go` | `go test ./internal/agenthook -run TestJiraGuard`, `go test ./internal/aimanskill -run TestJiraSkill`, `go test ./internal/infra/config ./internal/infra/remotesvc ./internal/infra/jira ./internal/usecase ./internal/infra/skills ./internal/ui -run Jira`, `go test ./cmd/aiman -run TestProbeJiraAuthState` |
