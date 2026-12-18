# repo-attach: a running session works in a second repository

Design (approved rev 3): https://aiman.fyi/a/zr7tygfgnai5y3x7lytq/. Operator answers: a child does not inherit its coordinator's attached repositories (it asks for its own); there is no detach (terminate removes the worktree).

Terms:
- A is the session's own repository (`Session.RepoName`, worktree `WorktreePath`).
- B is a repository attached later: one `domain.SessionRepo` in `Session.Members`.
- A plain session with members is a session with `RepoName != ""` and `len(Members) > 0`.
- A workspace session (created with `repos`) keeps `RepoName == ""` and its `@ws` directory.

## 1. Model (P1)

`internal/domain/session_repo.go`:

| Name | Rule |
|---|---|
| `func (s Session) IsWorkspace() bool` | `len(s.Members) > 0 && s.RepoName == ""`: the session directory is not a git checkout |
| `func (s Session) HasMembers() bool` | `len(s.Members) > 0`: the session has repositories besides (or instead of) A |
| `func (s Session) Repos() []string` | the slugs the session works in: `RepoName` first when not empty, then each member's `Repo` in `Ord` order, no duplicates ignoring case; nil for a session with neither |
| `MemberFor`, `WorkspaceMarkerFile`, `SessionRepo` | unchanged |

Every non-test `IsWorkspace()` call site is classified:
- **keep**: the question is "the session directory is not a git checkout". Verify, land, harness, design publish, `applyFor` (`--for`) and the workspace layout belong here.
- **change**: the question is "which repositories does this session have". These sites use `HasMembers()` or `Repos()`.

P1's report carries the full keep/change table of all call sites.

Required changes in P1 (the rest of the change sites belong to P2 and P5, listed there):

| Site | Change |
|---|---|
| `internal/ui/session_events.go` `saveMembers` | stores members when `HasMembers()` |
| `internal/ui/terminate_workspace.go` `terminateViaServe` | true when `HasMembers()` |
| `internal/ui/dashboard.go` `branchInUse` | a session counts through `Repos()` (A and every member) |
| `internal/ui/dashboard.go` git status (`fetchMemberGitStatus` path) | a plain session with members reads A as today and adds one part per member, `<dir> ↑<ahead>[ ✎]`, as a workspace does |
| `internal/ui/a1_detail.go`, `dashboard.go:308` | a plain session with members shows A as today plus one `Repo:` entry per member |
| `internal/ui/session_merge.go` | a plain placeholder matches a live plain session by branch even when the live row has members; a workspace placeholder still matches only a workspace |
| `internal/server/handlers_session.go` `discardChild` | removes member worktrees whenever `HasMembers()`, then A's worktree as today for a plain session |

## 2. Wire (P1)

- `SessionInfo.repos` (`repoInfos(s.Members)`) stays the members only. A plain session with members answers `repo_name` = A and `repos` = the attached members. A is never in `repos`, so `membersFromInfo` never copies A into `Members`.
- `session.register` keeps sending and storing no members (`registrableSession` sets `Members = nil`). Members are written only by `SetSessionRepos`.
- `SetSessionRepos` stores members for any session id, plain or workspace. `Get` and `List` fill them as today.

## 3. CI gate (P2)

`internal/server/handlers_ci_local.go`, `internal/agenthook/ci_gate.go`, `cmd/aiman/ci_cmd.go`.

### 3.1 Hook cwd

- `agenthook.GateQuestion` gains `Cwd string`. `GateQuestionFor` reads the payload's top-level `cwd` (Claude PreToolUse sends it). `GateQuestionForCommand` leaves it empty.
- `ciGateHook` adds `"cwd": q.Cwd` to the `ci.gate` params when it is not empty.
- `aiman ci gate` without `--hook` sends its working directory as `cwd`, as `ci local|status|ready` already do.

### 3.2 Target pick for a plain session with members

`ciLocalTarget`, for a session where `HasMembers() && !IsWorkspace()` (a plain session with members):

| Call | Target |
|---|---|
| any method with `repo` equal to A (ignoring case) | A (`ciTargetFor`) |
| any method with `repo` equal to a member | that member (`ciTargetForMember`; `member` set, so records key by (session, repo)) |
| any method with another `repo` | `invalid_params`: `<repo> is not a repository of session <name>; its repositories are <A>, <members>` |
| `ci.local`, `ci.status`, `ci.ready` with no `repo` | the member holding `cwd` (`memberForPath`), else A |
| `ci.gate` with no `repo` | see 3.3 |

### 3.3 `ci.gate` for a plain session with members

1. **Push with `git -C <abs dir>`:** `ciGateDirPush` as today. `ciOwnerOf` (3.4) now finds a member of any session, so the push is judged as that member.
2. **`gh -R <slug>` or `--repo`:** the hook passes `repo`, and 3.2 applies.
3. **Bare push, create or ready with `cwd`:** inside a member, judged as that member. Inside A's worktree or working directory, judged as A.
4. **Anything else:** an answer `{allow:false}`, a bare command with no `cwd` or a `cwd` outside every repo of the session. The `reason` is `attachedGateRefusal(sess, kind)`: `aiman: this session has attached repositories, so the <kind> must name its repository: git -C <dir> push for a push, gh -R <owner/name> pr create|ready for a PR. Repositories: <A>, <members>`. The text names `git -C` and `gh -R`.
5. **Session with no members:** unchanged.

A workspace session keeps `handleCIGateWorkspace`.

### 3.4 Ownership

`ciOwnerOf(ctx, top)` checks `memberForPath(sess, top)` for every session with `HasMembers()`, then a plain session's own `WorkingDirectory`/`WorktreePath` as today. So `git -C <B> push` from any caller is judged as B's owning session's member and never reaches `ciGateUnowned`.

### 3.5 Verify

`verifiedHead(ctx, t)` returns nil when `t.member != ""`: verify covers only A. An allowed create or ready of a member already carries `workspaceVerifyNote` while `verify.before_pr` is on (`ciGateFor`). A's target is unchanged.

### 3.6 `ci.get`

`ciResponse` for a plain session with members answers A's PR in the top-level fields as today. It adds `repos` with one entry per member, in the same shape as `ciWorkspaceResponse`'s entries (`repo`, `pr_number`, `pr_state`, `head_sha`, `escalated`, `last_polled_at`, `last_error`).

## 4. PR watcher (P2)

`internal/ciwatch/watcher.go` `targets(s)`:
- For a plain session with members: `{repo: "", dir: sessionDir(s)}` first (A, under its existing repo-less rows), then `{repo: m.Repo, dir: m.WorktreePath}` per member in `Ord` order.
- For a workspace session: unchanged.

A's rows (`LoadPRWatch`, repo `""`) are never rewritten under a slug. A member's to-dos use `CheckRefRepo`/`ReviewRefRepo` (`check:<slug>:<name>`, `review:<slug>:<id>`), and its notes and escalations name `<slug> PR #<n>`, as for a workspace member. A's refs stay `check:<name>` and `review:<id>`.

The feed's `feedPushPR` reads A's row with key `""` and each member's with its slug (P5).

## 5. Terminate (P2)

`planWorktreeRemoval` for a plain session with members plans A's worktree as today and one `memberPlan` per member with `planTreeRemoval`.

- **Dirty check:** a dirty removable member refuses the whole call with `worktree_dirty`. `data.paths` are prefixed by the member directory's base name (`memberPlan.dir()`, for example `aiman-phone@host-tab/x.txt`), and the counts are summed with A's.
- **Removal:** `git worktree remove` runs on every removable member, then on A as today. A member another session uses stays (`worktreeUser`, which also counts plain sessions' members).
- **Result:** `worktree_removed` is A's. `repos: [{repo, branch, worktree_removed, worktree_note?}]` lists the members.

The TUI terminates such a session through serve (section 1).

## 6. Attach: RPCs, gate, flow (P3)

### 6.1 Gate

`internal/todo/gate.go`:

| Name | Rule |
|---|---|
| `RepoGatePrefix = "gate:repo:"` | serve-only (`ServeOnlyGate` true), a gate for `isGateRef`, so `GuardGate` and `ClampGate` lock it |
| `RepoGateRef(slug) string` | `RepoGatePrefix + strings.ToLower(slug)` |
| `RepoGateSlug(ref) (string, bool)` | the inverse; false for an empty slug |
| `RepoGateText(slug) string` | `"Repo approved: " + slug` |
| `AddRepoGate(l *domain.TodoList, slug string) bool` | an open item with the ref: nothing (false). A dropped or done item with the ref is reopened as pending with the text reset (true). No item: insert the open gate before the Done-when item (true) |
| `ClosedRepoGates(prev, next domain.TodoList) []string` | slugs whose repo gate was open in `prev` and is done in `next` |
| `DroppedRepoGates(prev, next domain.TodoList) []string` | slugs whose repo gate was open in `prev` and is dropped in `next` |

`todo.gate` refuses a `gate:repo:` ref (serve-only).

### 6.2 RPCs

`internal/server/handlers_repo_attach.go`:

| Method | Caller | Answer |
|---|---|---|
| `repo.attach {session?, repo, base?}` | the session itself or the operator. `session` defaults to the caller. A session caller may attach only to itself (`session_scope` otherwise) | session caller: `{"type":"repo_attach","state":"pending","session","repo","todo":"<item id>"}`. Operator: the attach runs inside the call and answers `{"type":"repo_attach","state":"attached","session","repo","member":SessionRepoInfo}` |
| `repo.approve {session, repo}` | operator only (`needs_operator` for a session caller, checked before params) | closes the gate as the operator, then attaches inside the call; the answer is the operator `repo.attach` answer |
| `repo.refuse {session, repo}` | operator only (`needs_operator`) | drops the gate. `{"type":"repo_attach","state":"refused","session","repo"}`. No open gate: `invalid_params` |

`repo.attach` checks, in order, before any gate:
1. `repo` passes `validRepoSlug`, and `base` passes `domain.ValidBranchName` when set (`invalid_params`).
2. The session exists (`not_found`).
3. A legacy tmux row is refused (`legacy_terminal`).
4. A hidden role, a fixer (`FixPR` set) or an ended agent is refused (`invalid_params`).
5. A session with no branch is refused (`invalid_params`).
6. A repo equal to A or to a member, ignoring case, is refused (`invalid_params`, "already a repository of this session").
7. If `len(Repos())` is already 8, the call is refused (`invalid_params`; the cap counts A).
8. `RepoAttacher.Reachable(ctx, repo)` fails: `repo_unreachable` (`CodeRepoUnreachable`).

A second session call for a repo with an open gate answers `pending` with the same item id and adds nothing. A call after the gate was dropped or a failed attach reopens it (`AddRepoGate`).

Each request also:
- records `repo.attach_requested {repo, base}`;
- emits `domain.NotifyRepoAttach` (`repo_attach`, NeedsYou) through `NotifyRecorder().Emit` with detail `<session name> asks to attach <repo>`;
- steers nothing (the agent is the asker).

### 6.3 Approval by the to-do list

- `todo.update` from the operator that closes a repo gate starts the attach in the background (`approveClosedRepoGates`, next to `approveClosedImageGates`).
- `todo.update` from the operator that drops a repo gate is a refusal: it records `repo.attach_refused`.
- A session closing, dropping or editing the gate gets `gate_needs_operator` (`GuardGate`).
- `Server.WaitRepoAttach()` waits for background attaches (tests and shutdown).

### 6.4 The attach

Both the background path and the operator path run `Server.attachRepo(ctx, sessionID, spec)`:

1. Re-read the row (`repo.Get`). Stop with no worktree when the row is gone, the agent ended, or the repo is already a member.
2. `RepoAttacher.Attach(ctx, sess, spec)` makes the worktree (section 7).
3. Re-read the row again. If it is gone or the repo is already a member, call `RepoAttacher.Remove(ctx, sess, member)`, record `repo.attach_failed {repo, reason}` and stop.
4. Append the member with `Ord = len(Members)`, `SetSessionRepos` the full list, then `sessList.invalidate()`. Publish `session_created` for the row again so clients see `repos`.
5. Record `repo.attached {repo, branch, path}` and steer the session from `aiman`: `[aiman] repository <repo> is attached at <path> on branch <branch>. Read its CLAUDE.md or AGENTS.md first. Push with git -C <path> push; open its PR with gh -R <repo> pr create; run its CI with aiman ci local --repo <repo>.`
6. On an attach error: record `repo.attach_failed {repo, reason}` and steer `[aiman] attaching <repo> failed: <reason>.` The gate stays done; a new request reopens it. An error whose text holds `WORKTREE_EXISTS` is `worktree_exists` (`CodeWorktreeExists`) on the operator path.

`Server.SetRepoAttacher(RepoAttacher)`; without one, `repo.attach` and `repo.approve` answer `unavailable`.

```go
// RepoAttacher makes and removes attached member worktrees on this host.
type RepoAttacher interface {
	Reachable(ctx context.Context, slug string) error
	Attach(ctx context.Context, sess domain.Session, spec domain.RepoSpec) (domain.SessionRepo, error)
	Remove(ctx context.Context, sess domain.Session, m domain.SessionRepo) error
}
```

Serve wires it in `cmd/aiman/serve.go` over `usecase.FlowManager.AttachRepo` and `RemoveAttachedRepo`. `Reachable` is `gh repo view <slug> --json name` with a 15-second limit.

### 6.5 Domain

- `domain.NotifyRepoAttach NotifyKind = "repo_attach"`, in `AllNotifyKinds`; `NeedsYou` is true; `EventLabel` is `repo attach requested`.
- Ledger kinds `domain.EventRepoAttachRequested` (`repo.attach_requested`), `EventRepoAttached` (`repo.attached`), `EventRepoAttachRefused` (`repo.attach_refused`), `EventRepoAttachFailed` (`repo.attach_failed`).
- P3 also adds the three methods and the event kinds to `api/openapi.yaml`'s enums, because `TestOpenAPIListsEveryMethodAndEvent` reads `dispatch`.

## 7. Usecase attach (P3)

`internal/usecase/repo_attach.go`:

```go
func (m *FlowManager) AttachRepo(ctx context.Context, remote domain.RemoteExecutor, sess domain.Session, spec domain.RepoSpec) (domain.SessionRepo, error)
func (m *FlowManager) RemoveAttachedRepo(ctx context.Context, remote domain.RemoteExecutor, member domain.SessionRepo) error
func AttachedMemberDir(sess domain.Session, slug string) (string, error)
```

### 7.1 Path

`AttachedMemberDir` gives the directory name:
- **Plain session:** `infraGit.ScopedWorktreeDir(slug, sess.Branch)` (the exported `scopedWorktreeDir`: `<name>@<branch with / as ->`). If the name part equals, ignoring case, the base name of A or of any member, it becomes `<owner>-<name>@<branch>`. The path is `<remote root>/<dir>`, a sibling of A's worktree.
- **Workspace session:** `<name>`, or `<owner>-<name>` on such a clash. The path is `<WorktreePath>/<dir>`.

### 7.2 Steps

1. Needs `domain.WorkspaceGit`.
2. `BranchCheckedOut(slug, sess.Branch)`: if true, `WORKTREE_EXISTS: branch <b> is checked out in <slug>`, and nothing is made.
3. `if [ -e <path> ]; then echo EXISTS; fi`: if EXISTS, `WORKTREE_EXISTS: <path> already exists`.
4. `SetupWorkspaceMember(repo, sess.Branch, spec.Base, path)`: from `origin/<branch>`, else `base`, else B's default branch.
5. `applyBootstrap` for the repo, `EnsureAimanSessionFilesGitignored`, `workspaceMarkerScript(path, sess.ID)` (so discovery never offers the worktree as an orphan), `git config --global --add safe.directory <path>`, and graphify (`BackgroundUpdateScript`) when graphify is on the host.
6. Rewrite `## Repositories` in `<WorkingDirectory>/.aiman_task.md` with `ReplaceWorkspaceRepositories(ctx, remote, dir, sess, members)`. It replaces an existing section instead of skipping the file. For a plain session the section names A first (`this worktree`), then each attached member with branch, base and path, and the `git -C`, `gh -R` and `aiman ci local --repo` rules.
7. A failure after step 4 removes the member (`RemoveWorkspaceMember`) before it returns.

The returned `SessionRepo` has `Repo`, `Branch` = `sess.Branch`, `BaseBranch` (`sessionBaseBranch`), `WorktreePath`, and `Ord` = `len(sess.Members)`.

## 8. Notes, files, handover, kit, feed (P5)

| Site | Rule |
|---|---|
| `note_scope.go` `sessionRepos` | `sess.Repos()` |
| `readerBanks` | reads every repo bank of `Repos()` |
| `sessionWriteTarget` | `repo` naming A or a member writes that bank with that checkout as `dir`. With no `repo`, an absolute first path inside a member (`MemberFor`) writes the member. Otherwise A for a plain session; a workspace session is unchanged |
| `handlers_file.go` `fileRoots` | adds each member's worktree (after symlinks) to the roots. The base for a relative path stays the working directory |
| `handover.go` `handoverInput` | a plain session with members gets `DiffStat` for A as today plus `RepoDiffs` from `memberDiffStats(sess.Members)` |
| `internal/handover/render.go` `evidence` | today `RepoDiffs` replaces A's block. A plain session with members renders A's `Diff (git diff --stat <base>):` block first, then one block per member (for example an `Input.PrimaryDiff bool` that `handoverInput` sets for a session with `RepoName`) |
| `restart_session.go` | the memory pack's repos are `usecase.SessionRepoSlugs(s)` (= `s.Repos()`). The kit of a plain session with members is A's kit as today |
| `handlers_feed_browse.go` `intelQuery`, `feed_push.go` `FeedPushTargets` | `Repos` lower-cased from `sess.Repos()` |
| `feedPushPR` | A's row with key `""`, then each member's row with its slug |

`usecase.SessionRepoSlugs(s domain.Session) []string` is exported for serve and the TUI.

## 9. Surfaces (P4)

CLI `cmd/aiman/repo_cmd.go`:

```go
type repoCaller func(method string, params map[string]any) (json.RawMessage, error)
func repoMain(args []string, getenv func(string) string, call repoCaller, stdout io.Writer) error
```

| Command | Call |
|---|---|
| `aiman repo attach <owner/name> [--base B] [--session S]` | `repo.attach {session: S or $AIMAN_ID, repo, base?}`; prints `pending (to-do <id>): waiting for the operator` or `attached <repo> at <path>` |
| `aiman repo approve <owner/name> --session S` | `repo.approve {session, repo}` |
| `aiman repo refuse <owner/name> --session S` | `repo.refuse {session, repo}` |
| `aiman repo list [--session S]` | `session.get {id: S or $AIMAN_ID}`; prints A (`repo_name`) then each `repos` entry with its path |

- A missing slug, or a missing `--session` for approve and refuse, is a usage error with no call. `--json` prints the answer as it is.
- Gateway:
  - `repo.approve` and `repo.refuse` are destructive device methods.
  - `repo.attach` is on no device list.
  - `pushKinds` gains `domain.NotifyRepoAttach`; `phoneStateFor` answers `waiting_input`.
- `rpcMethods` gains `repo.attach`, `repo.approve` and `repo.refuse`.
- `api/openapi.yaml`: request and result schemas for the three methods.
- The skill's multi-repo section and AGENTS.md say:
  - a plain session with attached repositories is not a workspace: its working directory is A's git checkout;
  - children, land, harness, verify and design apply to A;
  - a child that needs B attaches it itself;
  - name the repository in every push and PR.

## 10. Pieces

### P1 Model, audit and TUI
- **Files:**
  - `internal/domain/session_repo.go`
  - `internal/server/handlers_session.go` (`discardChild`, `SessionInfo.repos` comment)
  - `internal/ui/session_events.go`, `terminate_workspace.go`, `dashboard.go`, `a1_detail.go`, `session_merge.go`
- **Test:** `go test -tags acceptance_ra1 ./internal/domain ./internal/server ./internal/ui -run 'TestAttachedModel'`
- **Older tests it may update:** none expected. The `IsWorkspace` narrowing keeps every workspace test's meaning.

### P2 CI gate, watch, verify, terminate
- **Files:**
  - `internal/server/handlers_ci_local.go`, `handlers_ci.go`, `ci_state.go`, `handlers_lifecycle.go`
  - `internal/ciwatch/watcher.go`
  - `internal/agenthook/ci_gate.go`
  - `cmd/aiman/ci_cmd.go`
- **Test:** `go test -tags acceptance_ra2 ./internal/server ./internal/ciwatch ./internal/agenthook ./cmd/aiman -run 'TestAttachedGate|TestAttachedWatch|TestAttachedTerminate'`
- **Older tests it may update:** `cmd/aiman/ci_hook_acceptance_test.go` only if a test there pins the exact params map without `cwd`; its payloads carry no `cwd`, so none is expected.

### P3 Attach and gate
- **Files:**
  - `internal/server/handlers_repo_attach.go` (new), `handlers_todo.go`, `protocol.go` (codes)
  - `internal/usecase/repo_attach.go` (new), `workspace_create.go` (shared member body, `ReplaceWorkspaceRepositories`)
  - `internal/infra/git/manager.go` (`ScopedWorktreeDir`)
  - `internal/todo/gate.go`
  - `internal/domain/events.go`, `notification.go`
  - `cmd/aiman/serve.go` (wiring)
  - `api/openapi.yaml` (enums only)
- **Test:** `go test -tags acceptance_ra3 ./internal/server ./internal/usecase ./internal/todo -run 'TestRepoAttach|TestRepoGate'`
- **Older tests it may update:** none.

### P5 Notes, files, handover, kit, feed
- **Files:**
  - `internal/server/note_scope.go`, `handlers_file.go`, `handover.go`, `handlers_feed_browse.go`, `feed_push.go`
  - `internal/handover/render.go`
  - `internal/usecase/restart_session.go`
- **Test:** `go test -tags acceptance_ra5 ./internal/server ./internal/usecase -run 'TestAttachedNotes|TestAttachedFiles|TestAttachedHandover|TestAttachedKit|TestAttachedFeed'`
- **Older tests it may update:** none.

### P4 Surfaces
- **Files:**
  - `cmd/aiman/repo_cmd.go` (new), `cmd/aiman/main.go` (route), `cmd/aiman/rpc_cmd.go`
  - `internal/gateway/allowlist.go`, `notify.go`
  - `api/openapi.yaml`
  - `internal/aimanskill` skill text, AGENTS.md
- **Test:** `go test -tags acceptance_ra4 ./cmd/aiman ./internal/gateway -run 'TestRepoCmd'`, then `go test ./internal/server ./internal/gateway ./cmd/aiman -run 'TestOpenAPI|TestAllowlist|TestRPCMethods'`
- **Older tests it may update:** `internal/gateway/notify_allowlist_acceptance_test.go` if it pins the exact push kind set.

## 11. Points settled

1. `Repos()` returns slugs, not `SessionRepo` values; A has no `SessionRepo` row. `HasMembers()` names "has other repos".
2. Bare-command rule: with `cwd` in A, judged as A; with `cwd` in a member, judged as the member; no `cwd` (or a `cwd` outside the session's repositories) while members exist is refused naming `git -C` and `gh -R`. The non-hook `aiman ci gate` sends its working directory as `cwd`.
3. `repo` on `ci.*` naming A picks A, so `gh -R <A> pr create` is judged as A.
4. A member's records key by (session, slug) like a workspace member; A keeps the plain layout and its `""` watch rows.
5. The repo gate reuses one item per repo. A drop or a failed attach is reopened by a new request instead of adding a second item, because `insertGate` skips any existing ref and `GuardGate` keeps a dropped gate from session edits only.
6. `Reachable` runs before the gate, so you are never asked about a repo the host's gh cannot read. The operator path runs it too.
7. The operator attach runs inside the call and answers `attached`. The session's request only opens the gate. `repo.approve` closes the gate and attaches inside the call; ticking the to-do attaches in the background.
8. After the attach, serve re-reads the row. A session that went away meanwhile gets its new worktree removed (`RemoveAttachedRepo`) and `repo.attach_failed`.
9. A workspace session can attach too; the member goes under `@ws` and the workspace rules apply unchanged.
10. `ScopedWorktreeDir` is exported from `internal/infra/git` so the attach path equals the create path. The owner prefix applies only on a base-name clash with A or a member.
11. `ci.get` for a plain session with members adds member `repos` beside A's top-level fields.
12. P3 adds the three methods and the four event kinds to `api/openapi.yaml`'s enums so the dispatch test stays green between P3 and P4. P4 adds the schemas.
13. The terminate result's `repos` lists only members; `worktree_removed` stays A's.
14. `handover.Input.RepoDiffs` replaced `DiffStat` in the render; P5 renders both for a plain session with members.
15. `session.get` takes `id`, not `session`; `aiman repo list` sends `{id}`.
16. No acceptance test covers the TUI meta line, the detail pane or the placeholder match for a plain session with members. P1's brief asks for a capture in its report.
