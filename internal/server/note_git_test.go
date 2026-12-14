package server

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestExecAnchorGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nfunc Foo() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-qm", "one")
	ctx := context.Background()
	g := ExecAnchorGit{}
	first, err := g.Head(ctx, dir)
	if err != nil || len(first) != 40 {
		t.Fatalf("head %q %v", first, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nfunc Bar() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("commit", "-qam", "two")
	if ok, err := g.IsAncestor(ctx, dir, first, "HEAD"); err != nil || !ok {
		t.Errorf("ancestor = %v %v", ok, err)
	}
	head, _ := g.Head(ctx, dir)
	if ok, err := g.IsAncestor(ctx, dir, head, first); err != nil || ok {
		t.Errorf("reverse ancestor = %v %v", ok, err)
	}
	if ok, _ := g.PathExists(ctx, dir, "HEAD", "a.go"); !ok {
		t.Error("a.go missing")
	}
	if ok, _ := g.PathExists(ctx, dir, "HEAD", "b.go"); ok {
		t.Error("b.go found")
	}
	if ok, _ := g.SymbolFound(ctx, dir, "HEAD", "a.Bar"); !ok {
		t.Error("Bar missing")
	}
	if ok, _ := g.SymbolFound(ctx, dir, "HEAD", "Foo"); ok {
		t.Error("Foo found")
	}
	base, err := g.MergeBase(ctx, dir, first, "HEAD")
	if err != nil || base != first {
		t.Errorf("merge-base %q %v", base, err)
	}
	if ch, err := g.ChangedPaths(ctx, dir, base, "HEAD", []string{"a.go"}); err != nil || len(ch) != 1 {
		t.Errorf("changed %v %v", ch, err)
	}
}
