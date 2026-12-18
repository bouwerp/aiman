//go:build acceptance_ra5

// Acceptance tests for repo-attach P5 (docs/specs/repo-attach.md §8). Do not edit: the piece's child must make them pass.

package server

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/handover"
	"github.com/bouwerp/aiman/internal/infra/local"
)

// ra5Session is a plain session on o/a with o/b attached.
func ra5Session(a, b string) domain.Session {
	return domain.Session{
		ID: "s1", Name: "host-tab", Group: "g", RepoName: "o/a", Branch: "host-tab", BaseBranch: "main",
		WorktreePath: a, WorkingDirectory: a, AgentName: "claude",
		Members: []domain.SessionRepo{{Repo: "o/b", Branch: "host-tab", BaseBranch: "main", WorktreePath: b, Ord: 0}},
	}
}

// The session reads A's bank and the attached repo's, and writes the bank of
// the repo it names or the one holding the first path.
func TestAttachedNotesBanks(t *testing.T) {
	s := ra5Session("/r/a@host-tab", "/r/b@host-tab")
	banks := readerBanks(s)
	want := []string{contextstore.RepoBank("o/a"), contextstore.RepoBank("o/b")}
	if len(banks) < 2 || !slices.Equal(banks[:2], want) {
		t.Fatalf("reader banks = %v, want A's then o/b's first", banks)
	}

	for _, c := range []struct {
		what    string
		repo    string
		paths   []string
		key     string
		wantDir string
	}{
		{"no repo, no path", "", nil, "o/a", "/r/a@host-tab"},
		{"names A", "O/A", nil, "o/a", "/r/a@host-tab"},
		{"names the member", "o/b", nil, "o/b", "/r/b@host-tab"},
		{"path in the member", "", []string{"/r/b@host-tab/internal/x.go"}, "o/b", "/r/b@host-tab"},
		{"path in A", "", []string{"/r/a@host-tab/x.go"}, "o/a", "/r/a@host-tab"},
	} {
		ns, key, dir, code, msg := sessionWriteTarget(s, c.repo, c.paths)
		if code != "" || ns != domain.ContextNSRepo || key != c.key || dir != c.wantDir {
			t.Errorf("%s: ns %q key %q dir %q code %q %s; want repo %s in %s", c.what, ns, key, dir, code, msg, c.key, c.wantDir)
		}
	}
	if _, _, _, code, _ := sessionWriteTarget(s, "o/zz", nil); code != CodeSessionScope {
		t.Fatalf("a repo the session lacks: code %q", code)
	}
}

// session.file reads inside the attached worktree; a relative path still
// resolves against A's working directory.
func TestAttachedFilesRoots(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, b := filepath.Join(root, "a@host-tab"), filepath.Join(root, "b@host-tab")
	putFile(t, filepath.Join(a, "a.txt"), "from a\n")
	putFile(t, filepath.Join(b, "b.txt"), "from b\n")
	srv, _, _ := todoServer(t, ra5Session(a, b))
	p3SetMembers(t, srv, "s1", ra5Session(a, b).Members)

	var res struct {
		Data string `json:"data"`
	}
	rpcOK(t, srv, "", "session.file", map[string]any{"session": "s1", "path": filepath.Join(b, "b.txt")}, &res)
	if res.Data != "from b\n" {
		t.Fatalf("member file = %q", res.Data)
	}
	res.Data = ""
	rpcOK(t, srv, "", "session.file", map[string]any{"session": "s1", "path": "a.txt"}, &res)
	if res.Data != "from a\n" {
		t.Fatalf("relative path = %q, want A's file", res.Data)
	}
	outside := filepath.Join(root, "c.txt")
	putFile(t, outside, "no\n")
	if resp := rpc(t, srv, "", "session.file", map[string]any{"session": "s1", "path": outside}); resp.Error == nil || resp.Error.Code != CodeForbidden {
		t.Fatalf("outside both: %+v, want forbidden", resp.Error)
	}
}

func ra5Repo(t *testing.T, dir, file string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "init", "-q", "-b", "main")
	putFile(t, filepath.Join(dir, "base.txt"), "base\n")
	gitRun(t, dir, "add", ".")
	gitRun(t, dir, "commit", "-qm", "base")
	gitRun(t, dir, "checkout", "-q", "-b", "host-tab")
	putFile(t, filepath.Join(dir, file), "change\n")
	gitRun(t, dir, "add", ".")
	gitRun(t, dir, "commit", "-qm", "change")
}

// The handover's evidence has A's diff and the attached repo's.
func TestAttachedHandoverDiffs(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, b := filepath.Join(root, "a@host-tab"), filepath.Join(root, "b@host-tab")
	ra5Repo(t, a, "only_in_a.txt")
	ra5Repo(t, b, "only_in_b.txt")
	srv, _, _ := todoServer(t, ra5Session(a, b))
	srv.remote = local.NewExecutor(root)

	in := srv.handoverInput(context.Background(), ra5Session(a, b), "restart", a)
	if !strings.Contains(in.DiffStat, "only_in_a.txt") {
		t.Fatalf("DiffStat = %q, want A's diff", in.DiffStat)
	}
	if len(in.RepoDiffs) != 1 || in.RepoDiffs[0].Repo != "o/b" || !strings.Contains(in.RepoDiffs[0].DiffStat, "only_in_b.txt") {
		t.Fatalf("RepoDiffs = %+v, want the member's diff", in.RepoDiffs)
	}
	md := handover.Render(in)
	if !strings.Contains(md, "only_in_a.txt") || !strings.Contains(md, "Diff o/b (git diff --stat") || !strings.Contains(md, "only_in_b.txt") {
		t.Fatalf("rendered handover lacks one of the diffs:\n%s", md)
	}
	if missing := handover.MissingSections(md); len(missing) != 0 {
		t.Fatalf("missing sections %v", missing)
	}
}

// The feed counts the attached repo for intel and push.
func TestAttachedFeedRepos(t *testing.T) {
	srv, _, _ := todoServer(t, ra5Session("/r/a@host-tab", "/r/b@host-tab"))
	p3SetMembers(t, srv, "s1", ra5Session("", "/r/b@host-tab").Members)
	q := srv.intelQuery(context.Background(), ra5Session("/r/a@host-tab", "/r/b@host-tab"))
	if !slices.Equal(q.Repos, []string{"o/a", "o/b"}) {
		t.Fatalf("intel repos = %v, want o/a and o/b", q.Repos)
	}
	targets, err := srv.FeedPushTargets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tg := range targets {
		if tg.SessionID == "s1" {
			got = tg.Repos
		}
	}
	if !slices.Equal(got, []string{"o/a", "o/b"}) {
		t.Fatalf("push target repos = %v, want o/a and o/b", got)
	}
}
