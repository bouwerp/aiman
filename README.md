<img src="assets/icon.png" alt="" width="96">

# Aiman

**Aiman** is a high-performance terminal UI (TUI) orchestrator built in Go. It manages the lifecycle of remote, agent-assisted coding sessions, turning a JIRA ticket into a ready-to-code environment in seconds.

## 🚀 What It Does

Aiman automates the entire development workflow:

1. **Choose Where It Runs** — A configured remote server from your registry
2. **Select a JIRA Issue** — Your issues in the statuses you actually work in
3. **Generate Branch Name** — Auto-creates git-compatible branch names
4. **Pick a Repository** — Browse your GitHub repos
5. **Scan Agents** — Detect available agents on the remote
6. **Review Summary** — Confirm settings before creation; the working directory is the repo root unless you pick a sub-folder there (monorepo-friendly)
7. **Create Session** — Worktree + terminal (the built-in PTY runtime) + agent launch + mutagen sync + AWS credentials

Or use **Ad-hoc Sessions** to skip the JIRA/branch/repo steps entirely.

## ✨ Features

### Core Workflow
- **JIRA Integration**: Real-time search with VSCode-style filtering
- **Smart Branch Names**: Auto-sanitizes issue titles for git compatibility
- **Repo & Directory Picker**: Choose a repo; optionally pick a subdirectory on the summary
- **Multi-Agent Support**: Scans the remote and offers whichever of these it finds — Claude Code, Antigravity CLI (`agy`), Grok Build CLI, Codex CLI, Kilo Code (`kilo`), GitHub Copilot CLI, Cursor (`cursor-agent`), Pi ([pi.dev](https://pi.dev)), Muse Code (`muse`), Deep Code (`deepcode`), Ageni
- **Ad-hoc Sessions**: Create quick sessions without a JIRA issue, branch, or repo
- **Quick start (`N`)**: Default remote, agent picker only, generated `q1`/`q2`/… in group `quick`
- **Names and groups**: Every session has a unique display `name` and a `group`; the sidebar is a tree of groups, not a flat list
- **Session Management**: Track active sessions with live pane previews
- **Creation runs on the remote**: The wizard hands the whole create to the remote's `aiman serve`, which does the worktree, agent launch and prompt itself. Close aiman the moment you confirm — even mid-create — and it still completes. See [Remote-side session creation](#remote-side-session-creation)
- **Agent defaults**: Menu → Agent defaults sets per-agent launch model and thinking/reasoning effort (e.g. Claude `sonnet` + `medium`, Grok `4.6` + `medium`)
- **Resume / restart (`s`)**: Save a handoff, then resume with the last-known agent automatically — no picker, no re-asking — including a worktree revived after its agent exited or the host rebooted. Falls back to the agent picker only when the agent can't be determined. Use `S` to deliberately switch agents instead
- **Agent-exited detection**: A pane that fell back to a bare shell (crashed or never-started agent) shows as a distinct `⚠ agent exited` state instead of blending in with idle
- **Revive Worktree** (Menu → Revive Worktree): finds worktrees under a remote's repo root that aiman has never tracked before (hand-created, or from before this existed) and lists each with the agent(s) that plausibly worked there, detected from git commit trailers — not project files, which are often committed and shared across every worktree of a repo. Zero candidates opens the full agent picker, one revives immediately, two or more show a short pick-list instead of guessing
- **AWS profile allowlist**: Menu → AWS Credentials toggles which local `~/.aws` profiles aiman uses; delete removes the remote profile and the config entry so it does not come back
- **Agent API (`aiman serve`)**: One JSON server per remote; start it from the TUI (Tab → **agent API** → `i`) so in-pane agents can list, create, prompt, and wait on sibling sessions
- **Remotes update themselves**: The probe already reports each remote's version, so a serve running behind the client is updated automatically — almost every runtime fix lives in serve rather than the TUI, and a remote left behind loses them while still looking healthy. Set `features.auto_update_remotes: false` to opt out
- **Shared context**: Durable markdown notes per host (`aiman context ls|find|get|put|pack|stats`); session create injects abstracts into `.aiman_context.md`, archive writes a note back. Menu → Shared context shows store size, lookups, and pack usage
- **Mobile TUI (`aiman phone`)**: Termius over Tailscale. Uses the host `tailscale` CLI; the phone still needs the Tailscale app connected first
- **Phone gateway (`aiman-gateway`)**: HTTP/WebSocket proxy in front of `aiman serve`'s unix socket, reached over Tailscale (Funnel opt-in). Separate binary so tsnet stays out of `aiman`
- **Agent skill**: `aiman --skill` prints a Markdown skill gated on `AIMAN_ENV=1`

### AI Intelligence
- **Session activity detection**: Reports whether an agent is working, waiting on background agents, blocked on a question, or idle — no model required. Built on signals the runtime knows rather than the screen alone: how long the session has been silent (the PTY holder's own record) and whether the agent's terminal title is still moving, which is where agents advertise what they are doing. The rendered pane is the fallback evidence, not the primary
- **Pushed, not polled**: The dashboard holds a `session.events` stream open, so it hears the moment a session's output or title changes instead of asking every half second
- **Brief AI Summary**: Short summary shown in the session list sidebar (per active session)
- **Long AI Summary**: Detailed summary with action items generated at archive time
- **Session Archive**: Compress, AI-summarise, and persist a session snapshot in one step
- **Snapshot Browser**: Browse, search, and preview archived sessions — shows full AI summary and session content head/tail
- **Pane Debug Dump**: In the archive preview, press `d` to write raw and cleaned pane content to `/tmp/` for inspection

### Remote Development
- **SSH Multiplexing**: High-performance connections with ControlMaster
- **Mutagen Sync**: Real-time file sync between local and remote, excluding dependency and build directories by default so a new session starts syncing in seconds rather than minutes
- **Built-in terminal runtime**: Sessions run in `aiman serve`'s own PTY runtime. They survive a serve restart or update; see [Terminal runtime](#terminal-runtime). Coming from tmux? See [Upgrading from tmux](#upgrading-from-tmux)

### AWS Credential Delegation
- **Shared AWS credential sync**: Automatically syncs your local `~/.aws` configuration to the remote
- **STS token push**: Fresh temporary credentials are pushed to the remote when requested
- **Per-session overrides**: At session creation, override the AWS profile and region independently per session (e.g. `dev`/`us-east-1` in one session, `prod`/`eu-west-1` in another)
- **Time to expiry**: The credentials manager shows how long each remote profile has left, counting down live
- **Refresh anything, any time**: `shift+R` re-mints and pushes every delegated profile regardless of its current status, from the credentials screen or straight from the dashboard
- **Expiry warning banner**: The dashboard warns when a selected delegated credential is within 15 minutes of expiry (red once expired). Unchecked local profiles are not polled or shown

### User Experience
- **Interactive TUI**: Built with Bubble Tea for a modern terminal UI
- **Real-time Previews**: Live pane capture in the dashboard, for either backend, in colour
- **Previews fit the panel**: The previewed session is resized to the preview panel so the agent repaints its own UI at that width, instead of most of the screen sitting off to the right. See [Fitting the preview](#fitting-the-preview)
- **VS Code Integration**: Open synced directories directly in VS Code (`v` key)
- **Health Checks**: Built-in "Doctor" validates all integrations on startup
- **Fuzzy Search**: Find issues, repos, and sessions quickly
- **Filter by Remote**: Show only sessions from a specific remote server (`f` key)
- **Self-update**: `aiman update` downloads and installs the latest release in-place; `aiman downgrade` rolls back to the previous (or a given) release

### Configuration
- **YAML-based Config**: Simple `~/.aiman/config.yaml` configuration
- **SQLite Persistence**: Session state, history, and snapshot tracking
- **Secure Token Storage**: JIRA API tokens stored in config (use `op` or similar for production)

## 🛠 Installation

### Quick Install (recommended)

The installer downloads the correct pre-built binary for your platform, installs it to `~/.local/bin`, and ensures that directory is on your `PATH`. No `sudo` required.

```bash
curl -sSL https://raw.githubusercontent.com/bouwerp/aiman/main/install.sh | bash
```

**Options:**

```bash
# Install to a custom directory
curl -sSL https://raw.githubusercontent.com/bouwerp/aiman/main/install.sh | bash -s -- --prefix ~/bin

# Install system-wide (requires sudo)
curl -sSL https://raw.githubusercontent.com/bouwerp/aiman/main/install.sh | bash -s -- --system
```

If no pre-built binary is available for your platform, the installer falls back to building from source (requires Go 1.26+).

**Supported Platforms:**
- macOS (Intel & Apple Silicon)
- Linux (amd64 & arm64)
- Windows (amd64)

### Self-Update

Once installed, keep aiman up to date with:

```bash
aiman update
```

This downloads the latest release binary and replaces the running binary in-place.

### Downgrade / recover a broken install

If the current binary still starts:

```bash
aiman downgrade          # previous stable release
aiman downgrade v0.9.1   # pin a specific tag
```

To capture a debug dump while reproducing a bug:

```bash
aiman --debug
aiman --debug=/tmp/aiman.debug session list
```

The default file is `~/.aiman/debug.log`. The TUI also keeps traces in `/tmp/aiman-debug.log` when `--debug` is not set.

If it will not start, reinstall a known-good tag with the installer (the flag must be on the `bash` side of the pipe):

```bash
curl -sSL https://raw.githubusercontent.com/bouwerp/aiman/main/install.sh | bash -s -- --version <tag>
```

The installer verifies the download against the release's `checksums.txt`, so a release published without one cannot be installed.

### Manual Build

```bash
git clone git@github.com:bouwerp/aiman.git
cd aiman
go build -o aiman ./cmd/aiman
mv aiman ~/.local/bin/
```

## 📋 Prerequisites

### Required
- **GitHub CLI (`gh`)**: Authenticated with `gh auth login`
- **SSH**: Key-based authentication configured for remote servers
- **JIRA API Token**: Generate at [id.atlassian.com](https://id.atlassian.com/manage-profile/security/api-tokens)

### Optional
- **Go 1.26+**: Only needed if building from source (not required for pre-built binaries)
- **mutagen**: For local/remote file syncing
- **code** (VS Code CLI): For IDE integration
- **AWS CLI**: Required for AWS credential delegation (`aws sts`)

## 🎮 Usage

### Initial Setup

Run the initialization wizard to configure JIRA and remote servers:

```bash
aiman init
```

This will guide you through:
- JIRA URL, Email, and API Token
- Remote server configuration (scan `known_hosts` or manual entry)
- Testing SSH connectivity

Configuration is stored in `~/.aiman/config.yaml`.

### Main Dashboard

Launch the TUI:

```bash
aiman
```

**Keyboard Shortcuts:**

| Key | Action |
|-----|--------|
| `n` | **New Session** — Start the full JIRA-driven workflow wizard |
| `N` | **Quick session** — Default remote, pick an agent, generated name in group `quick` |
| `e` | **Rename** — Session name, or the group if a group header is selected |
| `g` | **Group** — Assign the session to a group, ungrouped, or a new group |
| `enter` / `space` | **Collapse/expand** the selected group |
| `m` | **Admin Menu** — Remotes, **Agent API**, JIRA, snapshots |
| `↑/↓` | Navigate sessions |
| `Enter` | Select item |
| `ESC` / `q` | Quit (asks to confirm). Inside a screen or an active list filter, cancels instead |
| `a` | **Attach** to the session's terminal (detach with `ctrl+q`) |
| `s` | **Resume / restart** — auto-detects the last agent and resumes it, no picker |
| `S` | **Switch agent** — always shows the agent picker |
| `c` | **Change** directory scope for the session |
| `t` | **Tunnels** — Manage per-session local↔remote port forwards |
| `p` | **Copy local path** to clipboard |
| `v` | **Open in VS Code** (local synced directory) |
| `y` | **Copy session output** (visible pane area) to clipboard |
| `Y` | **Copy session output** (full preview) to clipboard |
| `G` / `End` | Jump preview pane to latest output |
| `i` | **Classify Session** — Report whether the agent is working, blocked, or idle (rules + local model, side by side) |
| `I` | **AI Insight** — Generate a brief AI summary of the session |
| `r` | **Refresh** session status |
| `R` | **Refresh AWS credentials** — re-mint and push every delegated profile, whatever its remaining lifetime |
| `f` | **Filter** session list by remote (only active with more than one remote configured) |
| `d` | **Trigger details** for an autonomous session |
| `tab` | Switch between the **sessions** list and the **agent API / daemons** tab |
| `T` | **Take over** an autonomous session (convert it to interactive) |
| `Ctrl+M` | Toggle mouse reporting — off lets the terminal do native text selection |
| `[` / `]`, `shift+↑/↓`, `PgUp` / `PgDn` | Scroll the preview panel |
| `←` / `→` | Pan the preview sideways when part of the screen is still off to the right; the header shows `←/→ pan (N of M cols)` |
| `Ctrl+R` / `Ctrl+S` | Aliases for `s` (resume) and `a` (attach) |
| `Ctrl+A` | **Archive Session** — AI-summarise and snapshot the session |
| `Ctrl+Y` | **Recreate Mutagen Sync** for the selected session |
| `Ctrl+K` | **Terminate Session** (with git safety checks) |
| `` ` `` | Toggle debug console |
| `Ctrl+C` | Quit |

### Creating a New Session

1. Press `n` on the dashboard
2. **Choose Where It Runs**: A numbered remote server from your registry.
3. **Choose How to Start**: From a JIRA issue, a new branch, an existing branch, ad-hoc, or
   an autonomous trigger
4. **Select JIRA Issue**: Type to filter your issues in real-time. The list holds issues
   assigned to you in the statuses configured under `integrations.jira.issue_statuses`
   (default: Groomed, Analysis In Progress, Research, Discovery, Dev Ready, In Development,
   Dev Review). Searches are scoped the same way, so a ticket sitting in To Do, Later, or a
   Done state will not appear here.
5. **Confirm Branch Name**: Edit the auto-generated git-compatible branch name
   - Invalid characters are blocked; spaces automatically become dashes
6. **Select Repository**: Pick from your GitHub repos
7. **Agent Selection**: Choose your AI coding assistant (Claude Code, Antigravity CLI, Copilot, Kilo Code, Cursor, Muse Code, Deep Code)
8. **Summary**: Review selected issue/branch/repo/agent before creation. Enter in the prompt creates the session at the repo root
   - **Directory** is optional: tab to it and press enter to pick a repo subdirectory, then you return to the summary
   - If AWS credential delegation is configured for the remote, editable **Profile** and **Region** fields appear — pre-filled with remote defaults, overridable per session (Tab cycles between fields)

#### Worktree bootstrap and code graph

A fresh worktree has no `.env.local`, no `node_modules` and no build cache. The `repos:`
config block, keyed by `owner/name`, prepares it during create:

```yaml
repos:
  owner/name:
    copy: [.env.local]          # copied from the main checkout
    symlink: [node_modules]     # linked to the main checkout's copy
    setup: "make deps"          # runs in the background in the worktree
```

- Paths are relative to the repo root. Absolute paths and `..` are rejected when the
  config is validated.
- A path missing in the main checkout is skipped. A path that already exists in the
  worktree is never overwritten.
- Each symlink is added to the repo's `info/exclude`, because a `node_modules/` ignore
  pattern does not match a symlink.
- `setup` runs detached, so a slow `npm ci` holds neither the create nor the agent
  launch. Its log is `aiman-setup.log` in the worktree's git dir, and the initial prompt
  tells the agent to check it before building or running tests.
- Bootstrap runs only for a worktree the create made (new or existing branch). Attaching,
  reusing a workspace, ad-hoc, no-repo and prepared reviewer worktrees are skipped. A
  bootstrap failure is reported as a progress line and does not fail the create.
- It runs inside `CreateSession`, so laptop creates and serve's `session.create` both
  apply it. The Agent API settings sync copies `repos:` to the remote.

When `graphify` is on the remote's PATH, aiman starts `nice graphify update .` in the
worktree after the agent launches. It runs detached, logs to `aiman-graphify.log` in the
worktree's git dir, and `/graphify-out/` is added to `info/exclude` when the repo does
not already ignore it. A JIRA session's `.aiman_task.md` gains one line pointing the
agent at `graphify query`. Without graphify nothing runs.

#### Session quality kit

A repository session can carry its domain checklists and a definition of done. The
`repos:` block also supplies the kit:

```yaml
repos:
  owner/name:
    done_when: ["`make ci` green", "tests added", "PR open"]
    requires: [gh, make, "mcp:atlassian"]
    agent_overrides:
      claude: {model: opus, effort: high}
roles:
  verifier: {agent: codex, model: "", effort: high}
  handover: {agent: "", model: "", effort: ""}   # handover child; empty model = cheap model
handover:
  child: true                   # default on; false keeps the mechanical handover only
  timeout: 10m                  # limit for one child run
verify:
  test_command: "make test"     # the review passes only when this exits 0
  before_pr: true               # block gh pr create until a review passes
  reproduce: true               # prove a bug reproduces on the base first
integrations:
  jira:
    acceptance_criteria_field: customfield_10035
```

Checklists live in `~/.aiman/checklists/*.md` (user) or `<worktree>/.aiman/checklists/*.md`
(repo). Each file may start with YAML frontmatter whose `applies_to` is a string or list
of globs; files without it apply to every repository session. A slash-free glob such as
`*.go` matches at any depth, and a repo checklist shadows a user checklist with the same
name. The laptop pushes user checklists to the remote; deletions are not propagated.

The Done-when conditions come from the JIRA acceptance criteria first, then the repo
defaults, de-duplicated. They are fixed in `.aiman_task.md` for the session's life. The
last to-do is `Done-when met`; only a passing `aiman verify` with evidence ticks it, and a
review that finds a condition unmet reopens it. A child session also writes
`.aiman_report.md` before its PR, and its parent item closes only when that report has
`## Evidence` citing a file or a test command and a `## Surprises` section.

`requires` entries are checked when the wizard reaches the summary; missing tools show a
warning but do not block create. Launch model/effort precedence is `agent_defaults` <
`repos.<slug>.agent_overrides` < picked tier entry < `roles.verifier`. The reviewer comes
from `roles.verifier.agent`, then `verify.agents`, then the smart tier; an entry that names
a different model reviews even when its binary matches the worker's, so an all-Pi setup
still gets an independent reviewer. The `V verify` hint appears for a non-reviewer session
with commits ahead of its base; `verify.test_command` supplies the evidence a passing
review needs.

#### Local CI gate

A repository lists the checks its CI runs in `.aiman/ci-local.yaml`, read from the
commit being checked; `repos.<slug>.ci.local` in the operator's config replaces it.

```yaml
# .aiman/ci-local.yaml
setup: bun install --frozen-lockfile    # runs first in the snapshot
commands:
  - name: lint
    run: bun run lint
  - name: api
    run: bunx vitest run
    dir: api                            # relative to the repo root
    timeout: 20m                        # default 45m
```

```yaml
# ~/.aiman/config.yaml
repos:
  owner/name:
    ci:
      drafts_skip_ci: true   # the repo's workflows skip draft PRs; a draft is free
      local:                 # overrides .aiman/ci-local.yaml
        - {name: lint, run: npm run lint}
coordinator:
  child_prs: false           # default: children land with aiman land, not a PR
```

`aiman ci local [--wait]` needs a clean tree and runs the list against `HEAD` in a
detached snapshot worktree on the host (only the `repos.<slug>.copy` files are copied, no
symlinks), with `bash -lc` at the agent's nice level, stopping at the first failure. At
most 2 runs go at once per host. `aiman ci status` prints the record for `HEAD` and the
last 60 lines of a failed command's log. Records live in
`~/.aiman/ci-local/<session>/<sha>.json`; a session keeps the newest 5 plus `HEAD`'s.
`ci.gate` answers whether a push, PR create or ready may go out: a push to a branch with
an open PR that runs CI needs a passing record for `HEAD`, and so does a PR create in a
repo that does not skip drafts.

Every handover (archive, forget, restart, agent switch, pre-compact) first writes a
mechanical `.aiman_handover.md`. With `handover.child` on, serve then starts a hidden
child agent in `~/.aiman/handovers/<run-id>/` that reads the transcript, rewrites the
handover, and proposes memory candidates. The child agent is the first installed of
`roles.handover.agent`, the worker tier (`agents.preferred`, with each entry's model),
then the worker's own agent. With no role model and no entry model it runs a cheap model:
`haiku` for Claude, `gpt-6-luna` for Codex, `gpt-5-mini` for Copilot,
`gemini-3.7-flash-low` for agy. The child runs
prompt-free and is only told not to edit, commit or push. A failed, incomplete or
timed-out child (`handover.timeout`, default 10m) leaves the mechanical handover in place.
A pre-compact pointer waits until the child finishes, and a restart or agent switch gets a
note to re-read the rewritten file.

Coordinators start child sessions with `aiman session create --for <todo-id>`; the server
picks a model tier when `--agent` is omitted, and launches the first installed entry of
that tier with its model and effort. `--tier worker` (the default for a child) suits a
well-specified task; `--tier smart` suits planning, ambiguous debugging, cross-cutting
integration, review, or long-running work. A session the user starts defaults to smart; a
tier with no installed entry falls back to the other one and reports `tier_fallback`.
`--model` and `--effort` apply only with an explicit `--agent`. Give a
child an explicit input contract with `--brief-file <path>` (the seven headings described
in the bundled skill: Objective, Contract, Owns, Out of scope, Acceptance tests, Report must contain, Escalate when). A child writes `.aiman_report.md` before its PR, and the parent's
item stays open until that report has an `## Evidence` section citing a file or a test command and a `## Surprises` section.

### Creating an Ad-hoc Session

Skip the JIRA/branch/repo flow and jump straight to agent selection:

1. Press `n` on the dashboard
2. Pick the remote to run on
3. Choose `[4] Ad-hoc — no git repo, no JIRA ticket`
4. Optionally enter a label for the session, or leave blank for auto-generated
5. **Agent Selection**: Choose your AI coding assistant
6. **Summary**: Review and confirm

For an even shorter path, `N` creates a quick session directly on the default remote:
agent picker only, auto-named `q1`/`q2`/… in group `quick`.

Ad-hoc sessions still get their own terminal, mutagen sync, and AWS credentials.

**Faster path:** `N` on the dashboard. It uses the active (or filtered) remote, skips JIRA/branch/repo, opens the agent picker, and names the session `q1`, `q2`, … in group `quick`. Rename afterwards with `e`.

### Terminating a Session

Press `Ctrl+K` from the dashboard, then confirm with `y`.

When the session has children of its own, the dialog offers `[c]` to terminate
them too. It is off by default. Left alone, children keep running with no
parent; taken along, they are torn down first, deepest first. A worktree shared
with a session that is staying is never removed.

Before termination runs, Aiman checks the session worktree and blocks termination when:
- there are uncommitted tracked changes, or
- the current branch has commits not pushed to its upstream (or has no upstream yet).

Teardown's first step saves the session's pane as a snapshot, before the terminal
is killed and before a forced discard throws away the tree it describes. It is
stored cleaned and gzipped, with no AI summary — teardown does not wait on a
model — and shows up in the Snapshot Browser alongside archived sessions. An
unreadable or empty pane is reported as a skipped step, never a failure: a
session you have finished with must always be removable.

Use **archive** (`Ctrl+A`) instead when you want the summarised version.

### Archiving a Session

Press `Ctrl+A` on a selected session. Aiman will:

1. Capture the session's full scrollback
2. Strip ANSI escape sequences and collapse noise (package manager spam, progress bars, timestamps)
3. Preserve user prompts and agent conversation content
4. Send to the AI model for a **long summary** (overview + action items) and a **short summary**
5. Compress the cleaned content (gzip)
6. Show a preview — press `Enter` to save, `ESC` to discard, `d` to dump raw/cleaned content to `/tmp/`

### Session tree

Sessions an agent creates through `aiman session create` nest under the session
that created them. A parent row carries `▾N` (or `▸N` when collapsed) after its
name, where N counts every descendant — press space on the row to fold the
subtree away.

### Browsing Archived Sessions

Access the **Snapshot Browser** via the Admin Menu (`m`) → **Session Snapshots**:

- Left pane: list of archived sessions with short AI summary
- Right pane: full AI summary, git metadata, and a preview of the session head/tail
- `Delete` / `d`: delete the selected snapshot
- `ESC`: close the browser

### Restarting, resuming, and reviving a session

Press `s` on a selected session to resume it. Aiman resolves the last agent that ran
there — from the database, or (if that row was lost) inferred from a hook sidecar
file's transcript path — and restarts it in place with no picker and no re-asking:

1. Asks the current agent (if one is running) for a restart handoff; a failed or
   missing handoff never blocks the restart, the new agent just starts without one
2. Replaces the agent process in the session's PTY, in the **same working
   directory**, whether the old process is still running or gone (agent exited, host
   reboot). The git worktree, branch, and all files are always untouched
3. Resumes the agent's own native conversation (`--resume`/`--session`/…) when a prior
   conversation id is known

Press `S` to deliberately switch agents instead — this always shows the agent picker,
even when the last agent is already known. If the agent identity truly can't be
determined (new worktree, no hook data), `s` falls back to the picker too.

A pane whose agent process crashed or never started shows as `⚠ agent exited` in the
session list (distinct from a normal idle agent) — press `s` there to bring it back.

`s`/`S` only work on a session already visible in the dashboard. A worktree aiman has
never tracked before (hand-created, or from before aiman was managing this remote) is
invisible there by design — use **Menu → Revive Worktree** to find and resume those; see
"Revive Worktree" above for how it detects which agent worked in one.



Press `Ctrl+Y` on a selected session to recreate its mutagen sync binding using that session's current remote agent working directory and the canonical local path `~/.aiman/work/<session-id>`.

### Attaching and scrolling

Attach mirrors the terminal modes the agent turned on for itself, observed by
the PTY holder from the agent's own output.

- An agent that paints a full screen (`?1049h`) gets the alternate screen.
- An agent that reads mouse events gets mouse reporting, so the wheel reaches it.
- An agent that does neither — codex draws inline — keeps your terminal's own
  scrollback and its own wheel.

Asserting a fixed set breaks the third case both ways at once: no scrollback to
scroll, and a wheel whose events the agent discards.

### Terminal runtime

Every session runs in the PTY runtime of the remote's `aiman serve`. Session create
installs and starts `aiman serve` on the remote when its socket is missing, so a first
session does not require a manual Agent API install.

PTY sessions are owned by detached *holder* processes rather than by `aiman serve`
itself, so they survive a serve restart, update or crash, and serve finds them again
when it comes back.

That durability depends on the generated systemd unit setting `KillMode=process`.
A holder is placed in its own session (`setsid`), which is enough to escape
process-group signals, but a process cannot leave the cgroup it inherited, so
under systemd's default `KillMode=control-group`, stopping serve would SIGTERM
every holder along with it. If you manage the unit by hand, keep that setting.

Inspect and drive them directly with:

```bash
aiman pty list
aiman pty get <id>
aiman pty attach <id>     # interactive; detach with ctrl+q, which leaves it running
aiman pty capture <id>    # read the pane without attaching
aiman pty resize <id> --cols N --rows M
aiman pty events          # stream session activity as JSON lines
aiman pty input <id> --data TEXT | --file PATH | --key enter|ctrl-c|ctrl-d|esc|tab
aiman pty create --id <id> --command CMD [--name N] [--dir D] [--env K=V]…
aiman pty kill <id>
aiman pty forget <id>     # drop an exited session's directory
```

`aiman pty hold` is the holder itself and is not meant to be run by hand.

The runtime needs a Unix remote: it uses `setsid` and `SIGWINCH`, so the Windows build
omits it.

### Upgrading from tmux

aiman no longer runs tmux. New sessions always use the terminal runtime above, and
tmux is not needed on the remote.

Sessions created while aiman still ran tmux stay in the list as legacy rows, marked
`tmux (legacy) · stop it on the host, then s`. aiman does not attach to, preview,
prompt, revive or stop them, because a second agent on the same conversation would
fight the one still running in tmux. To move one over:

1. Run the stop command aiman shows on the remote it names:
   `tmux kill-session -t '=<name>'`.
2. Select the row and press `s`. Confirm that the tmux session is stopped.
3. aiman restarts the agent in the PTY runtime in the same worktree, resuming its
   conversation when it knows the id. The row is an ordinary session from then on.

To get rid of a legacy row instead, stop its tmux session the same way, then terminate
it with `Ctrl+K`. aiman leaves the tmux session to you and still removes the worktree
after its usual checks.

`remotes[].session_backend` in `~/.aiman/config.yaml` is ignored and reported as a
config warning; remove the key.

### Remote-side session creation

`aiman serve` builds its own flow manager over a local executor, so it can create
a session end to end on the remote: the git worktree, the terminal, the agent
launch and the initial prompt. The dashboard hands creation over whenever serve
is reachable, and the flow is not tied to the connection that asked for it — so
you can quit aiman as soon as you confirm the session, or before it finishes, and
the create still completes.

Two steps cannot follow it across, because they are made *from your machine*:

- **File sync.** Mutagen's local↔remote session is created by a mutagen daemon on
  your laptop. A remotely-created session therefore has no local mirror at first;
  the dashboard notices and builds it, one session at a time, the next time it is
  running.
- **Delegated AWS credentials.** STS tokens are minted from your local `~/.aws`.

Sessions carrying state that only exists locally are created locally instead
rather than silently losing it: per-session AWS overrides, session secrets, an
autonomous-trigger config, a snapshot being resumed, selected
skills, or adopting an existing worktree.

By hand, the same thing:

```bash
ssh myremote aiman session create --repo myrepo --branch WTB-123-thing --agent claude --prompt "..."
```

Worktrees go under the same git root serve itself uses (`git.root`, else
`$HOME/repos`, else `$HOME`). A caller's own worktree parent takes precedence so
a child session lands beside its parent, but a worktree sitting directly in
`$HOME` is never treated as a registry — otherwise one misplaced worktree gets
inherited by every session created from it.

Agents that ask "do you trust this directory?" on first run in a new worktree
are answered with Return (the default is always "yes") before the initial prompt
is typed. Without that the prompt lands in the dialog, which reads it as menu
input and quits the agent.

### Fitting the preview

Terminal text cannot be scaled, so the only way to make a session fit the preview
panel is to tell the session it is narrower and let the agent repaint its own UI at
that width. Remote sessions are as wide as the terminal that last sized them — 273
columns is typical — while the panel is a fraction of that, so otherwise most of the
screen sits off to the right.

The previewed session is therefore resized to the panel, automatically:

- **Debounced.** Dragging a window edge changes the target size many times a second
  and every change makes the remote agent repaint, so only the size it settles on is
  applied.
- **Never below 80x24.** Agent TUIs assume a classic terminal and start dropping
  their own columns below that, so a smaller panel scrolls and pans instead.
- **Attaching hands sizing back.** Attaching sends the attaching terminal's own size
  in the handshake, so the terminal you attach with wins.

`aiman pty resize <id> --cols N --rows M` does the same thing by hand.

The pane is rendered before it is shown: the spool is a raw byte stream of cursor
addressing and redraws, so previews and activity detection replay it through a terminal
emulator at the session's own size and return the rendered screen. The render keeps
the agent's colours, emitting foreground and background per run and closing each row's
styling.
Sessions also get `TERM=xterm-256color` and `COLORTERM=truecolor` — `aiman serve` is a
daemon with no tty, so without that the agent inherits no terminal type and emits no
colour.

### Administrative Menu

Press `m` to access, in order:

| Item | What it does |
|---|---|
| **Manage Remote Servers** | Add, scan `known_hosts`, edit, or test SSH connections |
| **Agent API** | Install, start, reload, update or stop `aiman serve` per remote |
| **Provision Remote Server** | Install baseline tooling on a fresh host (gh, agents, node, skills); Claude Code uses its native installer (`curl -fsSL https://claude.ai/install.sh \| bash`), not npm |
| **Auth Setup Wizard** | Guided auth checks and instructions per remote tool |
| **JIRA Configuration** | URL, email, API token, and which issue statuses the picker offers |
| **Git Configuration** | Which repositories and orgs the repo picker lists |
| **General Settings** | Experimental and general feature flags |
| **Agent defaults** | Per-agent launch model and thinking/reasoning effort |
| **Shared context** | Store size, lookups, and pack usage per remote |
| **Memory candidates** | Accept, edit or drop notes proposed from handovers |
| **AI Settings** | Enable the local model; Ollama host and model choice |
| **Secrets** | Env-var secrets injected into new sessions |
| **AWS Credentials** | Status, lifetime and renewal of delegated profiles; `L` signs in on the host with AWS SSO (serve's device flow) or console credentials (any account; paste the code); profile allowlist |
| **Session Snapshots** | Browse, search and preview archived sessions |
| **Scheduled Prompts** | Cron-scheduled prompt injection into a set of sessions |
| **Revive Worktree** | Find abandoned worktrees under a remote's repo root and resume the agent that worked there |

Doctor checks are not a menu item: they stream into the dashboard footer at startup,
and `r` re-runs them. If the issue picker comes up empty, read the JIRA line there
first — `Authentication failed` means the credentials are wrong, not the status filter.

### Git Repository Configuration

By default, Aiman shows your personal GitHub repositories. Customize which repos appear in the picker via `~/.aiman/config.yaml`:

```yaml
git:
  include_personal: true     # include your own repos (default: true)
  include_orgs:
    - "mycompany"            # include org repos
  include_patterns:
    - "^mycompany/.*"        # regex — only matching repos (optional)
  exclude_patterns:
    - ".*\.github\.io$"      # regex — exclude matching repos (optional)
```

### Repository Browser

Quickly browse GitHub repositories:

```bash
aiman repos
```

## Agent API (`aiman serve`)

Agents inside a session talk to **one server per remote**, not to the laptop TUI. That process is `aiman serve` (the agent API). The skill (`aiman --skill`) and `aiman session …` are clients of it. Its PTY runtime hosts the terminal. Mutagen, JIRA tokens, and the laptop SQLite file stay on the laptop.

`session list` reports the sessions actually running on that host, discovered from
the PTY runtime; it does not depend on the laptop having told the remote about them.
A session with no display name is addressable by its terminal name, and grouped
by its issue key.

There is no HTTP, MCP, or TCP port. The CLI is a thin JSON wrapper over `~/.aiman/aiman.sock`.

That socket path is resolved by the binary that uses it, so an in-session agent
reaches its own host's server (`/home/<user>/.aiman/aiman.sock` on the remote), not the
laptop's. `AIMAN_SOCKET_PATH` overrides it, but only when it points at something that
exists — a path that doesn't is ignored in favour of this host's default, so an agent
that inherited another machine's path keeps working without being restarted.

### Start and manage it from the laptop

Do not run `aiman serve` on your laptop. That starts a local API, not the remote one.

1. Open the dashboard: `aiman`
2. Press **m** (Admin Menu)
3. Select **Agent API**
4. Select the remote
5. Press **i** to install and enable
6. Status should show `RUNNING` and socket `up`

Creating a session also starts it if `~/.aiman/aiman.sock` is missing. `aiman serve --help` prints this path. The Daemons tab (Tab) still lists `agent API` next to `trigger` (the GitHub/cron daemon); the skill talks only to the agent API.

| Key | Action |
|---|---|
| `i` | Install the binary if missing, enable linger, write the systemd `--user` unit, start it |
| `s` | Start or restart |
| `c` | Reload (restart; serve re-reads remote `~/.aiman/config.yaml`) |
| `u` | Reinstall the latest GitHub release, then restart. On serve this also updates `aiman-gateway` when it is installed on that host, restarting it only if it was running |
| `ctrl+k` | Stop |
| `t` | Install [RTK](https://github.com/rtk-ai/rtk) and register its agent hooks |
| `a` | Open **Agents on &lt;host&gt;**: agent CLI versions and updates |
| `r` | Probe status, version, socket (serve), and logs |

#### Agent updates

`aiman serve` keeps the agent CLIs on its host current. Sessions aiman launches run with each
agent's own self-updater turned off (env vars and flags per process; your config files are
not touched), and serve applies updates itself, one at a time, never with sudo.

```yaml
agents:
  update:
    mode: auto            # off | notify | auto (default auto)
    window: "03:00-06:00" # host-local; auto applies updates only inside it
    check_every: 6h
    hold: []              # never updated automatically; manual updates still work
```

- `off`: no guards, probes or notifications.
- `notify`: probes, and one `agent_update` notification per new version:
  `codex 0.164.0 → 0.170.0 on <host> (press a on Agent API)`.
- `auto`: applies updates inside the window and notifies the result
  (`updated codex 0.164.0 → 0.170.0` or `codex update failed: <first line>`). Held agents
  still get the new-version notification.

An update waits while a session of that agent is working; an agent installed in place
(npm and similar prefixes) waits while any session of it runs. Running sessions keep the
old version until they restart. State is `~/.aiman/agent-versions.json` and every run is
logged to `~/.aiman/logs/agent-updates.log`.

**Agents on &lt;host&gt;** (`a` on the Agent API page) lists Agent, Installed, Latest, Method and
Status (`current`, `update available`, `updating`, `deferred: …`, `needs root`, `failed`,
`latest unknown`, `not installed`; `(held)` marks held agents). Keys: `u` update the
selected agent, `U` update every outdated agent, `r` re-probe, `esc` back. While an update
runs the page refreshes every 2 seconds.

On the host, `aiman agents status [--json] [--refresh]` and
`aiman agents update <agent>|--all` make the same `agents.status` and `agents.update` calls.

**Deep Code in a root-owned npm prefix.** `npm install -g` into `/usr/lib/node_modules`
needs root, so its update shows `needs root`. When the selected npm install is root-owned
(or its update needed root), the page offers `m` "move to user prefix". The confirm screen
lists exactly what serve runs, as you and never with sudo:

```bash
npm config set prefix ~/.npm-global
npm install -g @vegamo/deepcode-cli@latest
```

`~/.npm-global/bin` comes before the system paths in every PATH aiman uses on the host
(remote calls, PTY agent launches, serve's update runner), so the user copy wins. The
root-owned copy is never uninstalled; that needs root. The RPC is
`agents.move_prefix {agent}`, answered with `{"type":"agents_move_prefix","host","result":{agent, accepted, reason}}`;
serve re-probes the agent afterwards.

#### Agent priority

Every agent serve starts runs at a lower CPU priority than serve and the terminal holders,
so a busy build cannot starve the TUI, the phone or attach.

```yaml
host:
  load:
    agent_nice: 10 # nice increment for agents (default 10, 0 to disable, max 19)
```

The agent is born at that niceness and everything it starts (builds, tests, `git`, `ssh`)
inherits it, so those can miss short timeouts on a loaded host. Running agents keep their
priority until their session restarts. The wrapper runs `nice` (coreutils), so the host needs
it on PATH; `agent_nice: 0` disables the wrapper.

#### Session resource limits

On a Linux host with a user systemd, every session's terminal runs in its own cgroup scope,
`aiman-session-<id>.scope`, inside `aiman-sessions.slice`. A session that exhausts its memory
budget is throttled alone; other sessions, serve and the gateway keep running. Helper
terminals a session opens (`aiman pty create --id "$AIMAN_ID-run"`) are charged to that
session. On macOS, or any host without a user systemd, sessions start as before and none of
this applies.

```yaml
resources:
  enabled: true # false: no scopes, sessions share serve's cgroup
  session:
    memory_high: 6G # throttled above this
    memory_max: 10G # processes are killed above this
    memory_swap_max: 1G
    cpu_weight: 100
    io_weight: 100
    tasks_max: 4096
  sessions_slice:
    memory_high: 20G # all sessions together; unset: the user slice's MemoryHigh less a sixth (at least 2G)
  tmpdir: true # TMPDIR=~/.aiman/tmp/<session id> per session
```

Sizes take `K`, `M`, `G` or `T`, or `infinity`. An unreadable value keeps its default and is
logged at serve start. The block is pushed to each host with the rest of the serve config
(`c` on the Agent API page), and applies to terminals started after serve restarts: a running
session keeps what it started with until it is restarted (`s`).

- `aiman resources [--session NAME] [--json]` (RPC `resources.get`) shows each session's
  memory against its limit, anon and shmem, memory pressure, CPU, pids and OOM kills, with the
  user slice, the sessions slice and host pressure. The dashboard shows the same per session
  and a gauge for the user slice.
- `aiman session create --memory-high 12G [--memory-max 16G]` starts a session with its own
  limits, and `aiman session limits <session> --memory-high 12G` changes a running one at once.
  The override is kept across restarts and deleted with the session. Only the operator may set
  one; it does not raise the aggregate limit.
- A session that was already running when its host got scopes has none until it restarts.
  `aiman session adopt-scope <session>` (operator only) moves it into one without a restart; it
  keeps its old `TMPDIR`.
- A session held at 90% of `memory_high` for 30 seconds, or stalled on memory more than half
  the time, raises a `resources` notification and gets one `[aiman]` note in its pane telling it
  to reduce parallelism, at most once per ten minutes. The user slice or the sessions slice at
  90% raises a host-level notification.
- Each session's `TMPDIR` (and `CLAUDE_CODE_TMPDIR`, which Claude Code reads first) is
  `~/.aiman/tmp/<session id>`, on disk, so scratch files are not charged as memory on a host
  whose `/tmp` is tmpfs. It is deleted when the session is terminated or forgotten.
  The path is longer than `/tmp`, and a unix socket path holds at most 108 bytes: a test that
  binds a socket deep under `t.TempDir()` can fail with `bind: invalid argument`. Run that
  command with `TMPDIR=/tmp`, or set `resources.tmpdir: false` on the host.
- The serve and gateway units carry `MemoryLow`, `CPUWeight=200` and `IOWeight=200`.

Two things need root and are left to the host's administrator: the user slice's own limits
(`/etc/systemd/system/user-<uid>.slice.d/`), and `MemoryLow` on `user@<uid>.service`, without
which the units' `MemoryLow` protects serve only from reclaim inside the user manager. The
user manager is delegated `cpu`, `memory` and `pids` by default, so `io_weight` has no effect
unless `io` is delegated too.

#### Serve diagnostics

`aiman host stats` on the host prints the load average, CPU and the last minute of agent API
calls (`--json` for the whole result). When serve seems stuck, `aiman host dump` sends it
SIGUSR1 (the `aiman-serve` unit's main process, else the pid in `~/.aiman/serve.pid`) and
prints the file it writes: `~/.aiman/logs/serve-dump-<unix>.txt`, holding the call stats, the
load average, the calls in flight (method, caller, age) and every goroutine's stack, capped at
64 MiB. Serve writes the same file on its own, at most once per 10 minutes, when every
in-flight slot has been taken for 30 seconds.

#### RTK

[RTK](https://github.com/rtk-ai/rtk) is a CLI proxy that shrinks command output before it
reaches the agent. `t` installs it on the selected remote:

- Installs into `~/.local/bin` with RTK's install script (no sudo), the Apache-2.0 edition
  (`RTK_EDITION=oss`), with telemetry blocked (`RTK_TELEMETRY_DISABLED=1`). An `rtk`
  already on PATH is kept.
- Checks that `rtk` is RTK and not Rust Type Kit (`cargo install rtk`). A wrong binary
  stops the install with a warning toast.
- Runs `rtk init --global … --auto-patch` for each installed agent RTK can hook
  user-globally: Claude Code (`claude`), Codex, Cursor (`cursor-agent`), Gemini, Copilot
  and Pi. Antigravity and Kilo Code hooks are project-scoped in RTK; Grok, Muse Code,
  Deep Code and Ageni are not supported. The toast lists hooks that registered and any
  that failed.

The detail area under the selected remote shows `RTK: <version>` from the serve probe, or
`RTK: not installed (t to install)`. The `$` usage view adds each host's all-time savings
from `rtk gain --all --format json` to its host line.

### Provider limits in `$`

Open `$` on the sessions tab and each host lists what is left of every provider's allowance under its name, in dim text: percent left per window with when it resets (`week 70% left (resets in 2d)`), balances, spend, and how old the reading is. A window past its reset shows `reset`. Press `l` to refresh; the rows fill in as serve finishes each source. `aiman limits [--refresh] [--json]` prints the same on a host. A line such as `unknown: no usage yet in this window` means the source ran and could not read a number.

A session's own provider also appears under the TUI's meta line for that session, in `aiman session get`, and on the phone under Session details.

There is nothing to configure on the laptop or the phone. Claude Code reports its limits only through the status line, so serve changes the `command` of the `statusLine` in the host's `~/.claude/settings.json` when it starts; your original command still runs with the same input, and only the rate limits are recorded. To opt a host out, run `touch ~/.aiman/limits/claude-statusline.off` on it and reload serve (`c` on the Agent API page), which restores your original `statusLine` from `~/.aiman/limits/claude-statusline.original.json` (or removes it if you had none). A project-level `statusLine` overrides the wrapper, and Claude then shows no reading.

Linger is enabled *before* `systemctl --user` so the first SSH to a host with no lingering user instance can still install. Scripts set `XDG_RUNTIME_DIR` and the session bus so `systemctl --user` works over SSH. Starting, reloading or updating a daemon uses its systemd unit whenever user systemd answers, writing the unit if it is missing, so a daemon first started with nohup moves to systemd on its next start. If user systemd is still unavailable, Aiman falls back to a nohup supervisor (`~/.aiman/<unit>-supervise.sh`) that restarts the daemon 2 seconds after it exits; `~/.aiman/serve.pid` (or `trigger.pid`, `gateway.pid`) names the supervisor, and stopping kills it first so nothing restarts. A nohup log over 10 MiB is moved to `<log>.old` before each start.

Foreground on the remote (debugging):

```bash
aiman serve
# or
systemctl --user status aiman-serve
```

| Item | Path |
|---|---|
| Socket | `~/.aiman/aiman.sock` (`0o600`) |
| Lock | `~/.aiman/aiman.sock.lock` (one instance per host) |
| Log | `~/.aiman/serve.log` (and `journalctl --user -u aiman-serve` when systemd) |
| Unit | `~/.config/systemd/user/aiman-serve.service` |
| Override | `AIMAN_SOCKET_PATH` |

A second instance fails with `already_running`. `aiman serve` is Unix-only (not Windows).

#### Protocol methods

The full surface the socket dispatches. `aiman session`, `aiman pty` and `aiman context`
are thin clients over these; an agent can also speak the JSON directly.

| Group | Methods |
|---|---|
| Sessions | `session.list`, `session.get`, `session.read`, `session.prompt`, `session.wait`, `session.create`, `session.rename`, `session.move`, `session.forget` |
| PTY runtime | `pty.list`, `pty.get`, `pty.create`, `pty.input`, `pty.run`, `pty.wait-output`, `pty.capture`, `pty.resize`, `pty.kill`, `pty.forget` |
| Live activity | `session.events` (streaming; takes over the connection like `pty.attach`) |
| Notifications | `notify.since` (`after`, `limit`; `after: -1` returns only the tail seq) |
| Agent updates | `agents.status`, `agents.update`, `agents.move_prefix` (see [Agent updates](#agent-updates)) |
| Shared context | `context.list`, `context.find`, `context.get`, `context.put`, `context.pack`, `context.stats` |

Errors come back with a machine-readable `code` — `server_not_running`, `not_found`,
`invalid_params`, `agent_blocked`, `already_running` — so callers can branch on the
reason rather than parsing prose.

The server uses the remote `~/.aiman/config.yaml` (often sparse) and `~/.aiman/aiman.db`. Session create on the remote does **not** start mutagen or push AWS STS; those remain TUI/laptop concerns. The new session inherits whatever is already in remote `~/.aws`.

### `aiman session` CLI

From inside a pane (or any process on the remote with the socket):

```bash
aiman session list [--group GROUP]
aiman session get <target>
aiman session create --repo owner/repo --branch NAME [--agent AGENT] \
    [--tier smart|worker] [--model MODEL] [--effort EFFORT] \
    [--name NAME] [--group GROUP] [--parent ID] [--orphan] \
    [--for TODO-ID] [--brief-file PATH] [--consult] \
    [--dir SUBDIR] [--prompt TEXT] [--issue KEY] [--base BRANCH] [--existing]
aiman session create --quick [--tier smart|worker] [--name NAME] [--orphan]
aiman session rename <target> NEW-NAME
aiman session move <target> --group GROUP
aiman session forget <target>
aiman session prompt <target> TEXT [--wait] [--until STATE] [--timeout 120s] [--force]
aiman session wait <target> [--until idle|working|waiting_input|waiting_background|blocked] [--timeout 120s]
aiman session read <target> [--lines 120]
aiman session report-agent-session --from-stdin
```

`forget` drops the session from serve's database and from its PTY runtime. It is
what the dashboard's teardown calls: serve keeps its own database and the
dashboard rebuilds its list from serve's live stream, so deleting only the
dashboard's row let a terminated session reappear on the next poll. It does not
touch the worktree or the branch.

### `aiman phone`

Run this on the host you will SSH into from an iPhone (Termius). It uses the host `tailscale` CLI; it does not bundle Tailscale. The phone still needs the Tailscale app connected first.

```bash
aiman phone
aiman phone --up      # tailscale up if this host is not on the tailnet
aiman phone --json
```

Prints MagicDNS name, `100.x` IPv4, SSH user, and Termius fields.

### `aiman-gateway`

Runs on the remote, next to `aiman serve`. It is a proxy: HTTP and WebSocket to the phone, the existing line protocol to `~/.aiman/aiman.sock`. It has no database and no flow manager.

```bash
aiman-gateway                         # tailnet only, :8080, node aiman-gateway-<host>
aiman-gateway --funnel                # public Funnel on :443; token is then the only auth
aiman-gateway --allow-login you@x.ts.net
aiman-gateway pair --json             # one-time pairing code and its QR payload
aiman-gateway devices list            # paired phones; also revoke <id>, allow-destructive <id> on|off
```

The node name defaults to `aiman-gateway-<host>` (the OS hostname, lowercased), so several remotes share one tailnet.

Auth is `Authorization: Bearer <token>` on every request except `GET /v1/health` and `POST /v1/pair`. Two kinds of token work:

- **Host token**: created at `~/.aiman/gateway-token` (0600), never printed, full access. The TUI uses it.
- **Device token**: one per phone, from pairing. Stored only as a sha256 in `~/.aiman/gateway-devices.json`. A device token passes a method allowlist on `/v1/rpc` (deny by default): reads, `session.prompt`, `session.create`, `steer.send`, the to-do and gate methods, `ci.watch`, `pty.input` and push registration. `pty.kill`, `pty.forget`, `session.forget`, `review.post`, `agents.update` and `agents.move_prefix` also need `allow-destructive` on that device. A device acts as the operator.

The WebSocket routes also take the token as `access_token` in the query; no URL is logged. On the tailnet path, `WhoIs` must also succeed and match `gateway.allow_logins` when that list is set. Funnel supplies no identity; `--funnel` logs a warning and can be refused with `gateway.funnel: false`.

Pairing: `p` on the TUI's Agent API page updates a gateway older than v0.25.0, starts it if needed, runs `aiman-gateway pair --json` on the selected remote and draws the QR. The code is single use and expires after 5 minutes. The phone redeems it with `POST /v1/pair {code, device_name}` over the tailnet and gets `{device_id, token}`. Pairing is refused on Funnel, and more than 5 bad codes in a minute lock it for the rest of that minute.

Install from the TUI daemons tab (phone gateway row) or:

```bash
curl -sSfL https://raw.githubusercontent.com/bouwerp/aiman/main/install.sh | BINARY_NAME=aiman-gateway sh
```

The phone contract is `api/openapi.yaml`. Endpoints: `POST /v1/rpc`, `GET /v1/sessions`, `GET /v1/sessions/{id}`, `GET /v1/events` (WebSocket), `GET /v1/sessions/{id}/terminal` (WebSocket), `POST /v1/pair`, `GET /v1/devices`, `DELETE /v1/devices/{id}` (a device may revoke itself; revoking another needs `allow-destructive`). `internal/server/openapi_spec_test.go` fails when serve handles a method or publishes an event type the spec lacks. Gateway-owned RPC: `push.register` / `push.unregister` (Expo tokens in `~/.aiman/gateway-push.json`, never logged). The gateway does not infer state. It reads serve's notification log through `notify.since` and pushes each entry to the devices subscribed to it (see [Notifications](#notifications)). A device's default subscription is `waiting_input`; `exited`/`errored` are opt-in; `working` is never sent. `ci_escalation` and `review_done` ride the `waiting_input` subscription. A push carries `data` `{session, host, url}` with `url` `aimanphone://h/<host>/s/<session>`. A token Expo reports as `DeviceNotRegistered`, at send time or in receipts checked every 15 minutes, is dropped. Phone push is off when `notifications.phone` is `false`. `cmd/aiman` does not import `tailscale.com`.

Bare `aiman` starts the TUI. With `AIMAN_ENV=1` or no TTY, bare `aiman` is refused: use `aiman session …`.

`<target>` is resolved in this order: unique `name`, `group/name`, UUID (`id`), terminal name.

`--quick` is ad-hoc, group `quick`, generated `q1`/`q2`/…, current host. `--agent` is optional: when omitted, serve picks from a model tier, `--tier smart|worker` (default smart for a session you start, worker for a child), starting the first installed entry of that tier. `--model` and `--effort` apply only with `--agent`. `--for` links the new child to a parent to-do and derives its branch, base, repo, issue, group, backend and prompt from that parent; `--brief-file` sends the file contents as the child's input contract. `--for ID --consult --brief-file PATH` starts a hidden smart-tier consult instead: it reads the parent's worktree read-only from a scratch directory under `~/.aiman/consults/`, writes `.aiman_report.md` (`## Objections` with `[high]`/`[medium]`/`[low]` bullets, `## Verdict` starting with `approve`, `revise` or `reject`), and serve closes the to-do on that report alone, records `consult.finished` on the parent, sends the report to the parent as an `[aiman]` note and retires the consult. It is allowed while the design gate is open and fails with `consult_needs_smart` when no `agents.smart` entry is installed. A create from a session (RPC `caller` / `AIMAN_ID`) nests under that session on the dashboard; `--orphan` makes a root. The dashboard hears `session_created` on the existing `session.events` stream, so a new helper appears without `r`. `--wait` on prompt sends then waits until the first of `idle`, `waiting_input`, or `errored`. Default timeout is 120s; `--timeout 0` means no limit. `--until blocked` is an alias for `waiting_input`. Prompting a session that is already waiting for input fails with `agent_blocked` unless `--force`.

Rename changes the display name only. It does not rename the terminal or the git worktree.

Stdout is indented JSON. Server errors are JSON on stderr, exit 1. Usage errors exit 2.

```json
{
  "type": "session_list",
  "sessions": [
    {
      "id": "uuid",
      "name": "Fix auth",
      "group": "WTB-1925",
      "issue_key": "PROJ-123",
      "branch": "proj-123-fix-auth",
      "repo_name": "owner/repo",
      "tmux_session": "proj-123-fix-auth",
      "worktree_path": "/home/dev/src/repo@proj-123-fix-auth",
      "working_directory": "/home/dev/src/repo@proj-123-fix-auth",
      "agent_name": "claude",
      "status": "ACTIVE",
      "state": "working",
      "state_confidence": "high",
      "self": true
    }
  ]
}
```

`self` is true when `id` equals the caller's `AIMAN_ID`. `state` is `idle`, `working`, `waiting_input`, `waiting_background`, `errored`, or `unknown`.

| Code | Meaning |
|---|---|
| `invalid_params` | Missing or bad arguments |
| `not_found` | No session matches `<target>` |
| `name_taken` | Display name already in use on this host |
| `server_not_running` | Socket missing or `aiman serve` is down |
| `already_running` | Another `aiman serve` holds the lock |
| `agent_blocked` | Target is `waiting_input` and `--force` was not set |
| `timeout` | `--wait` / `wait` hit `--timeout` |
| `create_failed` | Worktree or terminal create failed |
| `jira_unavailable` | `--issue` given but JIRA is not configured on the remote |

### `aiman context` CLI

Shared notes on this host (`~/.aiman/context/`). Serve is used when the socket is up; otherwise the same commands read and write the files directly.

```bash
aiman context ls [--group GROUP | --repo owner/repo] [--limit N]
aiman context find QUERY [--group GROUP | --repo owner/repo]
aiman context get ID
aiman context put --title TITLE [--abstract TEXT] [--group GROUP | --repo owner/repo] [--body-file FILE]
aiman context pack [--group GROUP] [--repo owner/repo] [--limit N]
aiman context import [--agent all|claude,grok,codex,agy] [--group GROUP] [--repo owner/repo] [--dry-run]
```

`ls`/`find` return abstracts. `get` returns the body. Create and restart pack abstracts into `.aiman_context.md`. Archiving a session writes one note from the snapshot summary.

Each handover also queues proposed memory notes on serve. Menu → **Memory candidates** lists them per remote: `a` accepts (saved under the session's group, else its repo), `e` edits, `d` drops. The handover child supplies the candidates. Ollama is only a fallback: it proposes for a job that arrived without candidates when `ai.enabled` is on, and otherwise that job is cleared.

`import` copies this host's agent memories into the store: Claude auto-memory under `~/.claude/projects/*/memory/`, Grok `~/.grok/memory/**/MEMORY.md`, Codex `~/.codex/memories/*.md`, and agy `walkthrough.md` files. Project notes go under the git origin slug when it can be inferred. Re-running overwrites the same ids. `--group` / `--repo` pin every imported note to that namespace.

### Names and groups

Every session has a **name** (unique per host; up to 120 characters, no control characters, no leading or trailing spaces) and a **group** (work bucket: issue key, repo short name, `quick`, or `ungrouped`). The dashboard sidebar is a tree of groups. Each header shows the session count (`· N`).

| Key | On a group header | On a session |
|---|---|---|
| `enter` / `space` | Collapse or expand | (list select) |
| `e` | Rename the group (all members) | Rename the session |
| `g` | — | Assign to an existing group, **ungrouped**, or a **new** group |

Empty group is stored as `ungrouped` so discovery cannot blank it.

| | Name | Group |
|---|---|---|
| TUI `n` (full wizard) | as typed; the branch is derived from it | issue key, else repo short name, else `ungrouped` |
| TUI `N` (quick) | `q1`, `q2`, … | `quick` |
| CLI `--quick` | same as `N` | `quick` |
| CLI `--name` / `--group` | as given, if unique; with no `--branch`, the branch is derived from it | as given |
| CLI or phone with no name | the branch, suffixed if taken | issue key, else repo short name, else `ungrouped` |

### Environment (inside a pane)

`CreateSession` injects these into the session environment (not overridable by stored secrets):

| Variable | Value |
|---|---|
| `AIMAN_ENV` | `1` (skill/CLI gate) |
| `AIMAN_ID` / `AIMAN_SESSION_ID` | Session UUID |
| `AIMAN_SESSION_NAME` | Display name |
| `AIMAN_GROUP` | Group |
| `AIMAN_PARENT_ID` | Parent session UUID when this session was spawned |
| `AIMAN_SOCKET_PATH` | `~/.aiman/aiman.sock` |
| `AIMAN_BIN_PATH` | Path of the `aiman` binary |

### Agent skill

Coding agents on the remote should load the bundled skill, not invent the CLI:

```bash
aiman --skill
```

That prints the Markdown skill (`internal/aimanskill/SKILL.md`, embedded in the binary). The skill is gated on `AIMAN_ENV=1`. If that is unset, the agent is not inside an Aiman session and must stop.

`aiman serve` on start (and on restart) installs or updates the skill in each agent's user skill dir under `$HOME` (`.claude/skills/aiman`, `.cursor/skills/aiman`, and the other known loaders) and in every session worktree it knows about. Missing files are created; stale copies are replaced with the copy embedded in the binary. Session create still writes the worktree copy so a new session does not wait for a serve restart.

It also registers **native-session hooks** in each installed agent's config. Every hooked agent reports vendor conversation id, `SessionEnd`, and (where the runtime has it) `Notification` `idle_prompt`. Kilo Code and Pi also report lifecycle `idle` / `working` / `blocked` with an optional block reason and session title. Pi's extension (`~/.pi/agent/extensions/aiman-native-session.ts`) also reports its session file, so `aiman usage` counts Pi tokens, and restart resumes with `pi --session <id>`. Muse Code reports `SessionStart`, `Stop` (turn idle), and `UserPromptSubmit` (working) through `~/.config/muse/settings.json`. Deep Code has no hook API. `aiman serve` installs `~/.aiman/hooks/deepcode-launch.sh`, which runs `aiman session deepcode-watch` against `~/.deepcode/projects/<code>/sessions-index.json` and then the CLI. Resume is `deepcode --resume <uuid>`. Model and reasoning effort are `DEEPCODE_MODEL` and `DEEPCODE_REASONING_EFFORT`. Permissions stay the user's `defaultMode`. `aiman session wait` / `prompt --wait` prefer a fresh hook report over screen classification. Restart uses the native id (`claude --resume`, `codex resume`, `muse resume`, `deepcode --resume`, …). Ageni is not hooked. Missing agent config directories are left alone.

Typical helper spawn from an in-pane agent:

```bash
test "${AIMAN_ENV:-}" = 1
aiman session list
aiman session create --repo owner/repo --branch BRANCH --agent claude \
  --name reviewer --group "$AIMAN_GROUP"
aiman session prompt reviewer "Review the current diff." --wait --timeout 120s
aiman session read reviewer --lines 120
```

Do not run bare `aiman` from a pane (TUI). Do not run `aiman serve` to stop the server. Prefer names over UUIDs. Put helpers in `"$AIMAN_GROUP"`. Creates nest under the caller unless `--orphan`.

### Slack

One Slack app serves every agent, posting as the member who approved it. Install the manifest from Slack's App Manifest JSON editor, then:

```bash
aiman slack manifest
aiman slack auth check --app A012   # existing app; configuration token on stdin
aiman slack auth app                # client id on stdin
aiman slack auth login              # browser approval; forward port 43127 if the browser is elsewhere
aiman slack auth status
aiman slack send --channel engineering --text "Build is green."
aiman slack wait --channel engineering --thread 1711.000100 --timeout 5m
aiman slack search "release freeze" --private
aiman slack canvas read F012
aiman slack list set F056 Rec012 --set Status=Done
```

`aiman slack` covers what Claude's Slack tools do: search, channels, history, threads, members, profiles, reactions, emoji, canvases, files and uploads, Lists, scheduled messages, new channels, DMs and drafts (`aiman slack draft` creates one; Slack lets a user token create a draft but not list, edit or delete it). Every command prints JSON; the full list is in the bundled skill's `## Slack` section. Set `slack.writes: off` in `~/.aiman/config.yaml` to make a host read-only.

The credentials file is `~/.aiman/slack-oauth.json`, mode `0600`. `AIMAN_SLACK_USER_TOKEN` overrides the user token for one process. There is no bot user to invite.

### Artifacts

An artifact is an HTML page plus its files that a session publishes and the operator opens at a private URL, `https://<host>/a/<id>/`. Pages sit in a private R2 bucket, behind a Cloudflare Worker and Cloudflare Access with Google sign-in. Each page runs in a sandbox with no cookies or storage. Republishing adds a version; `/a/<id>/v/<n>/` pins one. A theme kit (`kit/theme.css`, `kit/kit.js`) gives pages and diagrams one look in light and dark.

One-time Cloudflare steps:

1. Put a zone (for example `aiman.fyi`) on Cloudflare and enable R2 on the account.
2. In Zero Trust, pick a team name and add Google as a login method.
3. Log in with the `cf` CLI on the machine that runs setup.

```bash
aiman artifact setup --cf-oauth --account ACCOUNT_ID --host aiman.fyi \
  --team TEAM --idp IDP_ID --owner you@example.com --viewer you@example.com
```

Setup is idempotent and prints the Access AUD and app id. Without `--cf-oauth` it reads a Cloudflare API token from stdin. Missing flags come from `artifacts:` in `~/.aiman/config.yaml` (`host`, `account_id`, `bucket`, `owners`, `team`, `identity_provider`, `auth`). `auth` is `cf_oauth` (the host uses the `cf` login) or `r2_key` (a bucket-scoped key in `~/.aiman/artifacts-r2.json`, written by `aiman artifact setup --host-key`).

```bash
aiman artifact publish report/index.html --title "Load test" --theme plex
aiman artifact publish report/index.html --id ID --expect-version 1
aiman artifact list
aiman artifact get ID
aiman artifact share ID --email lead@partner.com      # operator
aiman artifact unshare ID --all                       # operator
aiman artifact delete ID                              # operator
```

Sessions publish, list and get. Share, unshare, delete and setup are the operator's. Sharing writes the Worker's share list only; to let a new email sign in, run setup again with that `--viewer`.

## 📁 Configuration

All data is stored in `~/.aiman/`:

```
~/.aiman/
├── config.yaml          # Main configuration
├── aiman.db             # SQLite database (sessions + snapshots), WAL mode
├── aiman.db-wal         # its write-ahead log, while a process has it open
├── aiman.db-shm         # its shared-memory index, likewise
├── aiman.log            # TUI log — background goroutines write here, never to the screen
├── aiman.sock           # Remote: `aiman serve` Unix socket (`0o600`)
├── aiman.sock.lock      # Remote: serve singleton lock
├── serve.log            # Remote: serve log
├── serve.pid            # Remote: pid of the nohup supervisor of serve, when user systemd is unavailable
├── trigger.pid          # Remote: aiman-trigger pid, same fallback
├── debug.log            # `aiman --debug` dump (optional; the TUI otherwise
│                        #   traces to /tmp/aiman-debug.log)
├── context/             # Shared context notes (markdown + YAML frontmatter)
├── skills/              # Skills synced into agents and worktrees
├── hooks/               # Agent hook reporter script installed per host
├── native-sessions/     # Per-session vendor conversation ids reported by hooks
├── pty/                 # Remote: one directory per built-in PTY session
├── sockets/             # SSH ControlMaster sockets (hashed filenames)
└── work/                # Local mutagen sync roots — one subdirectory per session ID
```

The database runs in WAL mode. A clean stop folds `aiman.db-wal` back into `aiman.db`, so a copy taken then is the file alone. A copy, rsync or backup taken while serve (or the TUI, or `aiman-trigger`) runs must take `aiman.db`, `aiman.db-wal` and `aiman.db-shm` together; the main file alone can miss recent writes.

### Example Config

```yaml
integrations:
  jira:
    url: "https://company.atlassian.net"
    email: "you@company.com"
    api_token: "ATATT..."
    # Statuses the issue picker offers. Omit to use the built-in defaults:
    # Groomed, Analysis In Progress, Research, Discovery, Dev Ready,
    # In Development, Dev Review
    issue_statuses:
      - "Dev Ready"
      - "In Development"
      - "Dev Review"
    # Optional: status to move an issue to when a session starts on it.
    transition_status: "In Development"

git:
  include_personal: true
  include_orgs:
    - "mycompany"

features:
  # Classify what each session is doing (busy / input / idle / agent exited)
  # and show it in the sidebar.
  input_prompt_detection: true

skills:
  # Skills synced into each agent's config and into new worktrees.
  repo: ""                       # optional git repo to source skills from
  path: ~/.aiman/skills          # local skill directory (this is the default)

# Per-agent launch defaults, keyed by the agent name as aiman reports it.
# Also editable in Menu → Agent defaults.
agent_defaults:
  "Claude Code":
    model: sonnet
    effort: medium
  "Grok Build CLI":
    model: "4.6"
    effort: medium

agents:
  # The smart tier: agents a planning, debugging, integration, review or
  # long-running session is launched from, in order. serve starts the first
  # entry whose agent is installed; a smart request with nothing installed
  # falls back to the worker tier. An entry is a command, or agent/model/effort.
  # Editable in Menu → Model tiers.
  smart:
    - agent: pi
      model: openrouter/moonshotai/kimi-k3
      effort: high
    - agent: claude
      model: opus
      effort: high
  # The worker tier: agents a coordinator may start for child sessions, in
  # order. `worker` is also the default tier for a child, and a worker request
  # with nothing installed falls back to smart. An entry's model and effort
  # override agent_defaults and repo agent_overrides for that session. The same
  # agent may appear more than once with different models. Editable in
  # Menu → Model tiers, which lists Pi's providers and models from the default
  # remote (`pi --list-models`).
  preferred:
    - agent: pi
      model: openrouter/qwen/qwen3-coder
      effort: high
    - agent: pi
      model: deepseek/deepseek-flash
    - claude

ai:
  enabled: true
  # Where Ollama listens. Defaults to http://localhost:11434.
  ollama_host: http://localhost:11434
  # Model used for summaries. Defaults to qwen3:4b.
  model: qwen3:4b
  # Model used to classify session activity. Defaults to `model`.
  # Smaller models were measured and rejected — see "Session activity" below.
  classify_model: qwen3:4b

aws:
  # Pre-fills the Profile and Region fields on the session summary screen so
  # they don't have to be retyped for every session. Still overridable there.
  default_profile: dev
  default_region: eu-west-1
  # Which local ~/.aws profiles aiman may use, managed from
  # Menu → AWS Credentials. Omit the key to allow every profile; an explicit
  # empty list allows none.
  include_profiles:
    - dev

sync:
  # Extra paths to exclude from the local mirror, on top of the built-in set.
  # Prefix with "!" to mirror a built-in exclusion after all (e.g. "!dist").
  ignore:
    - "tmp"
  # Set false to mirror everything, including node_modules and build output.
  use_default_ignores: true

remotes:
  - name: devbox
    host: devbox.company.com
    user: developer
    root: /home/developer/repos
    aws_delegation:
      profile: default                         # name of the profile written on the remote
      source_profile: my-local-aws-profile   # local ~/.aws profile with long-lived creds
      role_name: TemporaryDelegatedRole        # IAM role to assume on the remote
      account_id: "123456789012"               # 12-digit AWS account ID
      region: us-east-1                        # default region written to remote profile
      sync_credentials: true                   # push fresh STS tokens before each session
      duration_seconds: 3600                   # credential lifetime (900–43200)
      managed_role: false                      # create the IAM role if it does not exist
      regions:                                 # restrict creds via aws:RequestedRegion
        - us-east-1
      session_policy: ""                       # optional inline JSON IAM policy
    # For more than one delegated profile on the same remote, use the plural
    # form instead of (or alongside) aws_delegation:
    # aws_delegations:
    #   - profile: prod
    #     source_profile: my-prod-profile
    #     account_id: "210987654321"
    # `aiman aws permission-set-apply --profile <admin> --remote devbox` sets up
    # the Identity Center permission set and writes an aws_delegations entry
    # here with sso_start_url, sso_region, sso_account_id and sso_role_name.
    # An admin profile that is plain IAM credentials works too: the command
    # discovers the Identity Center region and instance and derives and
    # verifies the access portal URL (--sso-region and --start-url override).
    # It cannot do the console steps, once per account:
    #   1. A stand-alone account first becomes an organization
    #      (aws organizations create-organization --feature-set ALL).
    #   2. Enable IAM Identity Center as an organization instance from the
    #      management account and note its region. An account instance (one
    #      enabled before the organization existed) cannot hold permission sets.
    #   3. Users -> Add user, with an email invitation; set the password from
    #      that email. A user created through the API has no password.
    # The admin profile also needs sso:DescribeInstance,
    # organizations:DescribeOrganization and account:ListRegions (all in
    # AdministratorAccess).

# Per-repo worktree bootstrap, keyed by owner/name. See
# "Worktree bootstrap and code graph".
repos:
  mycompany/web:
    copy: [.env.local]
    symlink: [node_modules]
    setup: "make deps"

active_remote: devbox
```

### Notifications

`aiman serve` decides when a session needs you, once, and appends that decision to a notification log in the remote `~/.aiman/aiman.db`. Every channel reads the log; none of them guesses state on its own.

```yaml
notifications:
  events: [waiting_input, ended, error, ci_escalation, review_done, agent_update]  # default
  phone: true             # push through aiman-gateway (default true)
  webhook: ""             # POST plain text, e.g. an ntfy topic URL
  slack_channel: ""       # needs `aiman slack auth` on the remote
  min_interval: 2m        # at most one per session and event kind per interval

remotes:
  - name: devbox
    host: devbox.company.com
    notifications:        # optional; overrides the global block for this host
      slack_channel: devbox-agents
```

Edit this on the laptop. Install, restart, reload and update push the resolved block for each host into the remote config, which overwrites edits made there.

Only high-confidence states count: a hook report, or a pane classified at high confidence. The first observation of each session after serve starts records its state without notifying, so a restart does not re-announce every waiting session. Entries are kept for 7 days.

| Channel | Delivered by | Cursor |
|---|---|---|
| Webhook / ntfy, Slack | `aiman serve` | `serve`, in the database |
| Phone push | `aiman-gateway` | its own; starts at the log tail |
| TUI toast | the dashboard, from the `notify` event on `session.events` | none (live only) |

A sink that fails is retried on its own, up to 3 attempts per entry, without resending to sinks that succeeded. The TUI toasts only `waiting_input`, `error`, `ci_escalation` and `review_done`; `ended` never toasts. Message text is `<ticket or name> on <host>: <event> · <question or last line>`, one line, capped at 200 runes. `agent_update` belongs to the host, not a session: its text is the whole message (see [Agent updates](#agent-updates)), `min_interval` does not apply to it, it never toasts and it is not pushed to the phone.

### AWS Credential Delegation

When `sync_credentials: true`, each new session on that remote gets:

1. Fresh STS tokens pushed into the remote `~/.aws/credentials`
2. The remote `~/.aws/config` updated for the managed profile/default region
3. Only region env vars injected into the session environment when needed (`AWS_REGION` / `AWS_DEFAULT_REGION`)

#### Setting the default profile

Without configuration, the summary screen starts from the delegation's own
`source_profile` and `region`. Set a default so it doesn't have to be retyped:

```yaml
aws:
  default_profile: dev          # applies to every remote
  default_region: eu-west-1

remotes:
  - name: devbox
    aws_default_profile: prod   # this remote only, overrides the global value
    aws_default_region: us-east-1
```

Precedence, most specific first: what you type on the summary screen, then the
remote's `aws_default_profile` / `aws_default_region`, then the global `aws:`
block, then the delegation's `source_profile` / `region`. Profile and region
resolve independently, so setting only one leaves the other inheriting.

**Per-session overrides** are available in the session creation summary screen — edit the **Profile** and **Region** fields to override the remote defaults for just that session:

```
> Profile:  [dev                                    ]   ← tab to edit
  Region:   [eu-west-1                              ]
```

The profile and region can differ per session; all other settings (role, account, session policy, duration) inherit from the remote config.

#### Phone sign-in: the delegated permission set

Phone sign-in reads credentials from a dedicated Identity Center permission set. Its inline policy is the same region-locked policy the laptop generates, so print it instead of writing it by hand:

```bash
aiman aws permission-set-policy --regions us-east-2,eu-west-1
aiman aws permission-set-policy --account 123456789012 --steps
```

With no `--regions`, the command uses the first delegation in your config that has regions. `--name` replaces the default name, `aiman-delegated`. Then, once, in IAM Identity Center:

1. Create a permission set named `aiman-delegated`, with session duration `PT12H`.
2. Paste the printed JSON as its inline policy.
3. Assign it to your user for the account.

Finally, set `sso_role_name: aiman-delegated` in that account's aiman delegation.

### Session activity

The dashboard reports whether each session is **working**, **needs input**, or
**idle**. This is decided without a model, from two cheap signals:

- The PTY holder's own record of when a session last produced output
  (`activity.json`). Reading it needs no pane capture.
- The tail of the pane — an advancing elapsed timer means work in progress, a
  rendered choice list means the agent is blocked, and an agent sitting at its
  own input box means the turn is finished.

Only the last few lines are examined. Scanning the whole pane is what made the
previous detector unreliable: any occurrence of "confirm" or "thinking" anywhere
in scrollback decided the answer, so an agent working on a task it had once
asked about was reported as blocked.

Press `i` on a session to run both the rules and the local model and compare
them:

```
rules: working (high) — elapsed timer in status line  =  model(qwen3:4b): working in 601ms
```

`=` means they agree, `≠` that they do not. Every probe is written to
`/tmp/aiman-debug.log`.

Against seventeen live sessions the rules resolved every one at high confidence,
so the model is not consulted automatically. On panes captured from those
sessions `qwen3:4b` scored 3/3 at ~600 ms while `qwen3:1.7b` managed 1/3 at
~210 ms — small models read an agent idling at its own input box as working — so
`classify_model` defaults to the same model used for summaries.

### What gets synced

The local mirror at `~/.aiman/work/<session-id>` excludes dependency and build
directories by default: `node_modules`, `target`, `dist`, `build`, `out`,
`.venv`, `__pycache__`, `.next`, `.turbo`, `.gradle`, `.terraform`, `coverage`
and similar. These are large, regenerable, and rebuilt on the remote anyway, so
mirroring them only costs transfer time. On a 3 MB/s link a worktree carrying
`node_modules` took several minutes to reach a usable state; excluding them
brings that down to seconds.

`.git` is deliberately still synced, so the mirror stays a working git checkout
for the VS Code handoff.

Tune it with the `sync:` block shown in the example config above. Ignored paths
are never propagated in either direction, so excluding a directory leaves the
remote copy untouched rather than deleting it.

Legacy `~/.aiman/aws/...` session files from older releases are cleaned up automatically when encountered, but current sync flows operate on `~/.aws/{credentials,config}` directly.

A session's profile is validated before it is exported: legacy per-session `aiman-<id>` profiles (written before v0.8.11) and profiles missing from `~/.aws` are dropped, so the session uses the default credential chain instead of an `AWS_PROFILE` that cannot resolve. Stored copies of those names are cleared when aiman opens its database; to do it on demand and see what was removed:

```bash
aiman clear-aws-profiles
```

Affected sessions need a restart to pick up the change.

#### Expiry tracking and refresh

Every push records the STS expiry in the remote credentials file as `x_security_token_expires` (a key the AWS CLI ignores), so the credentials manager can show an **Expires in** column without calling STS:

```
  Status        Host                        Local profile   Remote profile   Lifetime  Expires in
  ✓ Valid       ubuntu@worker.example.com   prod            default          12h       9h13m
  ✓ Valid       ubuntu@worker.example.com   dev             dev              1h        36m
  ✗ Expired     ec2-user@build.example.com  lab             lab              3h        expired
  ✓ Valid       ec2-user@build.example.com  —               aiman-58f485ff   —         ~2h59m
```

A `~` marks an estimate derived from the credentials file's age plus the configured `duration_seconds`, used for profiles pushed before aiman recorded expiry. Refreshing replaces it with the exact time.

**Lifetime** is the configured `duration_seconds` for the profile, editable in place with `t` (900–43200 seconds; empty means the 12-hour default). The new value applies the next time the profile is renewed — saving it does not re-mint credentials on its own. Profiles with no local delegation config show `—` and cannot be edited, since aiman has nothing to mint from.

`shift+R` refreshes **all** delegated profiles regardless of status, from either the credentials screen or the main dashboard. Profiles on the same host are refreshed sequentially, since they share one `~/.aws/credentials`. The dashboard shows an amber banner when anything is within 15 minutes of expiry, turning red once a credential has actually expired.

Refreshes and status checks run in the background, so you can leave the credentials page while they finish:

- A blue dashboard banner reports `Refreshing AWS credentials… (continues in the background)` while any refresh is in flight, wherever you started it.
- Returning to the page while work is outstanding shows what is still running (`⟳ 2 refresh(es) and 1 check(s) in flight`) with per-row `⟳ Renewing` / `· Checking` status, instead of restarting the scan and losing it.
- A refresh that completes while you are on another screen raises a toast, including a failure count if any profile did not renew.

## 🏗 Architecture

Aiman follows **Clean Architecture** principles:

```
┌──────────────────────────────────────────────────────────┐
│  UI (Bubble Tea)                internal/ui              │
│  - Dashboard, pickers, wizards, admin screens            │
├──────────────────────────────────────────────────────────┤
│  Use Cases                      internal/usecase         │
│  - Doctor, session discovery, FlowManager (create)        │
│  - Restart/revive handoff, SnapshotManager, context       │
├──────────────────────────────────────────────────────────┤
│  Domain                         internal/domain          │
│  - Session, Issue, Repo, Snapshot, agent state           │
├──────────────────────────────────────────────────────────┤
│  Infrastructure                 internal/infra/*         │
│  - jira, git, ssh, sqlite, mutagen, agent (scan),        │
│    ai (Ollama), awsdelegation, config, local, remotesvc, │
│    skills, tailscale                                     │
└──────────────────────────────────────────────────────────┘
```

Two processes run *on the remote*, both driven from the laptop TUI but
independent of it once started:

```
laptop                          remote host
──────                          ───────────
aiman (TUI) ──ssh──────────────► aiman serve ──► ptyhold (holder) ──► agent
            │
            └──ssh──────────────► aiman-trigger (scheduled / GitHub-driven runs)
```

The laptop owns mutagen, JIRA credentials and the authoritative SQLite database.
`aiman serve` answers the agent API over a Unix socket and owns the terminals
through detached holder processes, so sessions outlive a serve restart.

### Key Components

- **`jira.Provider`**: JIRA Cloud API v3 integration
- **`GitSlugger`**: Branch name sanitization
- **`ssh.Manager`**: ControlMaster multiplexing with per-call 30s timeout and automatic retry/socket reset, plus batched whole-remote discovery scans
- **`mutagen.Engine`**: File synchronization
- **Worktree and terminal lifecycle**: not single types — worktree setup lives in `internal/infra/git`, while session start/stop/restart is coordinated in `internal/usecase` (`flow_manager.go`, `session_terminal.go`, `restart_handoff.go`) and driven from `internal/ui`
- **`SkillEngine`**: Agent configuration injection
- **`aiman serve`**: Headless Unix-socket JSON server on the remote (`internal/server`)
- **`ptyruntime` / `ptyhold`**: The terminal runtime. `ptyruntime` is a thin client over a file-and-socket contract; `ptyhold` is the detached holder process that actually owns a terminal, which is what lets a session survive a serve restart
- **`pane`**: Classifies what a session is doing (working, blocked on a question, waiting on background agents, idle, agent exited) from the tail of the pane plus the holder's last-output timestamp — no model required
- **`agenthook`**: Installs per-vendor hooks so agents report their own lifecycle (session id, title, idle/blocked, session end) back to aiman, and infers which agent worked in a directory when reviving one
- **`contextstore`**: The shared markdown note store behind `aiman context`
- **`remotesvc`**: Installs and supervises the two remote daemons (`aiman serve`, `aiman-trigger`) over systemd `--user`, falling back to `nohup`
- **Agent skill**: `aiman --skill` / `internal/aimanskill/SKILL.md`
- **`SnapshotManager`**: Session archiving (capture → clean → compress → AI → persist)
- **`IntelligenceProvider`**: AI summarisation via Ollama (local LLM)
- **`AWSDelegation`**: Session-scoped AWS credential push and cleanup

> For a deep dive into implementation details, architectural decisions, and known gotchas relevant to contributors and AI agents, see [AGENTS.md](AGENTS.md).

## 🔄 Development Workflow

```
┌──────────┐    ┌──────────┐    ┌──────────┐    ┌──────────┐
│  JIRA    │───▶│  Branch  │───▶│  Repo    │───▶│  Connect │
│  Issue   │    │  Name    │    │  Select  │    │   SSH    │
└──────────┘    └──────────┘    └──────────┘    └──────────┘
                                                        │
┌──────────┐    ┌──────────┐    ┌──────────┐           │
│   Sync   │◀───│  Launch  │◀───│ Terminal │◀──────────┘
│ Mutagen  │    │  Agent   │    │   PTY    │
└──────────┘    └──────────┘    └──────────┘
```

## 🚧 Roadmap

Aiman is two things stacked: a terminal multiplexer for coding agents, and a
workflow that turns a ticket into a worktree, an agent, a PR and a snapshot.
The second half has no real competition. The first half does — [herdr](https://github.com/ogulcancelik/herdr)
is the same architecture (session server owning PTYs, thin TUI client, agent
state in a sidebar, socket API for agents to drive each other) and it is good at
it.

The plan is to win on both. The order below is deliberate, and each phase pays
for the next.

### Phase 1 — Local mode: run aiman with nothing configured

Today aiman cannot start without a remote: session lookup needs a configured
host, every call goes through SSH, and the remote needs `aiman serve` installed.
A competitor you run as a single binary wins on that alone.

The pieces already exist — `local.Executor` satisfies the same interfaces as
`ssh.Manager`, which is how `aiman serve` drives its own host — the TUI simply
never wires them.

- [ ] Treat "no remote configured" as localhost
- [ ] Resolve a local executor instead of an SSH manager for local sessions
- [ ] Skip SSH, mutagen and AWS delegation when host and target are the same machine
- [ ] Splash and doctor checks degrade cleanly with no JIRA, no remote, no git host

The remote, JIRA and AWS layers become the upgrade path rather than the entry fee.

### Phase 2 — Make the PTY layer boring

This is where every regression lives. `v0.19.23`–`v0.19.28` were all fixes here:
prompts typed into a first-run trust dialog, the session backend missing from the
wire, attach forcing terminal modes an agent never asked for, a dropped Return
leaving a prompt unsent, teardown killing the wrong runtime, previews stuck on a
placeholder.

Head-to-head on the terminal means this layer stops producing surprises. Feature
parity built on a layer that drops Returns is worse than no parity.

- [ ] PTY conformance harness: a scripted TUI under a real PTY that enables the
      alternate screen, mouse reporting, the kitty keyboard protocol, bracketed
      paste, and a first-run modal
- [ ] Assert attach/detach round-trips, resize, mode mirroring, prompt
      submission, and scrollback against it
- [ ] Every fix from `v0.19.23`–`v0.19.28` becomes a regression case
- [ ] Run it on Linux and macOS in CI, and fix the flaky `TestPTYAttachSameSize*`

Phase 1 is what makes this runnable in CI without a remote box, which is why it
comes first.

### Phase 3 — Panes, tabs and spaces

Aiman is currently one session to one holder to one process; there is no pane
model at all.

Build the layout *above* the holder — several holders composed by the TUI into a
split tree — never inside it. The holder's value is that it owns exactly one PTY
and is otherwise dumb; making it a multiplexer forfeits that and rebuilds tmux
inside our own process. The emulator in `internal/ptyruntime` (`render.go`,
`screen.go`) already turns a spool into a rendered screen, which is the hard half
of compositing.

- [ ] Split tree, focus model and keybindings
- [ ] Mouse-native drag-to-resize, mapped to `pty.resize` per holder
- [ ] Tabs and spaces over the split tree
- [ ] Detach/reattach restores the whole layout, not just a session

### Where aiman should win on their ground

Herdr infers agent state from process names and output patterns. Aiman gets
lifecycle events from the agent itself through `internal/agenthook`, installed
into each agent's own config. A sidebar whose state is *reported* rather than
guessed is a better multiplexer, not merely a different one — and it is the part
that cannot be copied without doing the per-agent integration work.

- [ ] Make hook state the primary signal everywhere, with screen classification
      as fallback rather than a competing opinion
- [ ] Publish agent state over the socket API so agents can wait on each other
      precisely
- [ ] Extend hook coverage as agents are added

### Also planned

- [ ] Git intelligence panel

### Shipped

- [x] JIRA issue search with filtering
- [x] Git branch name sanitization
- [x] SSH multiplexing
- [x] Built-in PTY terminal runtime
- [x] Real-time pane previews
- [x] VS Code integration
- [x] SQLite persistence for sessions
- [x] JIRA-driven initial prompt injection (auto-generates `.aiman_task.md` and seeds agent with task context)
- [x] Skill injection system
- [x] Claude Code integration
- [x] Antigravity CLI integration
- [x] GitHub Copilot CLI support
- [x] Kilo Code integration
- [x] Cursor integration
- [x] Ad-hoc sessions (no JIRA issue required)
- [x] AWS credential delegation to remotes (`~/.aws`-based sync, per-session overrides)
- [x] Session tunnel management (local port forwarding)
- [x] AI session summaries (brief + long) with action items
- [x] Session archiving and snapshot browser
- [x] Pane kept automatically when a session is terminated
- [x] Self-update (`aiman update`) and downgrade (`aiman downgrade [tag]`)
- [x] Autonomous trigger daemon (`aiman-trigger`) released per platform and installable onto a remote from the Daemons tab
- [x] Remote `aiman serve` + JSON `aiman session` CLI (list/get/create/prompt/wait/read/rename/move/forget)
- [x] `aiman serve` / `aiman-trigger` as systemd `--user` services (linger), install/monitor/restart/update from the Daemons tab
- [x] Session names and groups, TUI grouped sidebar, quick start (`N`) and rename (`e`)
- [x] Child sessions: agents create sessions under themselves, shown as a tree
- [x] Bundled agent skill (`aiman --skill`), gated on `AIMAN_ENV=1`

## 🔧 Development

### Prerequisites

- Go 1.26 or later
- Make (optional, but recommended)
- golangci-lint (for linting)

### Building from Source

```bash
git clone https://github.com/bouwerp/aiman.git
cd aiman

# Build the binary
make build

# Or use go directly
go build -o aiman ./cmd/aiman
```

### Running Tests

```bash
# Run all tests with coverage
make test

# Run tests for a specific package
go test -v ./internal/domain
```

### Linting

```bash
# Install golangci-lint (if not already installed)
brew install golangci-lint

# Run the linter
make lint
```

### Development Workflow

```bash
# Format code
make fmt

# Run all CI checks locally (format + vet + test + lint)
make ci

# Run the deterministic harness evals
make eval

# Clean build artifacts
make clean
```

`make eval` runs the cases under `evals/` against an in-process `aiman serve`,
a temp SQLite database and a temp Unix socket, with a fake remote and fake
agent. It covers session lifecycle, steering, to-dos, handover, usage and the
verify pass/deny/reproduce paths. It needs no SSH host, agent binary or network,
and leaves no files behind. `make ci` stays the unit and race gate; CI also
runs `make eval` in a separate five-minute job. Only the opt-in real-agent
track spends money, and that track is nightly, cost-capped and never part of
CI.

### CI/CD Pipeline

Aiman uses GitHub Actions for continuous integration and releases:

#### Pull Request Checks
Every PR automatically runs:
- **Tests** with race detection and coverage reporting
- **Linting** using golangci-lint
- **Build verification** across platforms

#### Releases
To create a new release:

1. Tag the commit with a semantic version:
   ```bash
   git tag v1.0.0
   git push origin v1.0.0
   ```

2. GitHub Actions automatically:
   - Builds binaries for macOS (Intel & Apple Silicon), Linux (amd64 & arm64), and Windows (amd64)
   - Creates a GitHub release with changelog
   - Attaches all binaries with SHA256 checksums

## 🤝 Contributing

Contributions are welcome! Please follow these steps:

1. Fork the repository
2. Create a feature branch: `git checkout -b feature/amazing-feature`
3. Make your changes with tests (all code changes must include tests)
4. Run the CI checks locally: `make ci`
5. Commit your changes: `git commit -m 'Add amazing feature'`
6. Push to the branch: `git push origin feature/amazing-feature`
7. Open a Pull Request

### Contribution Guidelines

- **All code changes must include unit tests**
- Code must pass `make ci` before submission
- Follow Go best practices and idioms
- Keep commits atomic and messages descriptive
- Update documentation for user-facing changes

## 📄 License

MIT License — see LICENSE file for details

## 🙏 Acknowledgments

- Built with [Bubble Tea](https://github.com/charmbracelet/bubbletea) by Charm
- Inspired by [Claude Code](https://claude.ai/code) and other agentic tools
- Uses [Mutagen](https://mutagen.io/) for file synchronization

---

*Built with ❤️ in Go by Pieter Bouwer*
