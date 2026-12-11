package server

import (
	"context"
	"os/exec"
	"strings"
)

// ExecAnchorGit is AnchorGit over the git binary.
type ExecAnchorGit struct{}

func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) //nolint:gosec // G204: fixed git subcommands; paths and refs are arguments, never a shell
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func (ExecAnchorGit) Head(ctx context.Context, dir string) (string, error) {
	return gitOut(ctx, dir, "rev-parse", "HEAD")
}

func (ExecAnchorGit) IsAncestor(ctx context.Context, dir, sha, ref string) (bool, error) {
	_, err := gitOut(ctx, dir, "merge-base", "--is-ancestor", sha, ref)
	if err == nil {
		return true, nil
	}
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

func (ExecAnchorGit) MergeBase(ctx context.Context, dir, a, b string) (string, error) {
	return gitOut(ctx, dir, "merge-base", a, b)
}

func (ExecAnchorGit) PathExists(ctx context.Context, dir, ref, path string) (bool, error) {
	_, err := gitOut(ctx, dir, "cat-file", "-e", ref+":"+path)
	if err == nil {
		return true, nil
	}
	if _, ok := err.(*exec.ExitError); ok {
		return false, nil
	}
	return false, err
}

// SymbolFound greps the tree at ref for the symbol's last element as a word.
func (ExecAnchorGit) SymbolFound(ctx context.Context, dir, ref, symbol string) (bool, error) {
	name := symbol
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	_, err := gitOut(ctx, dir, "grep", "-q", "-w", "-F", "-e", name, ref)
	if err == nil {
		return true, nil
	}
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

func (ExecAnchorGit) ChangedPaths(ctx context.Context, dir, base, ref string, paths []string) ([]string, error) {
	out, err := gitOut(ctx, dir, append([]string{"diff", "--name-only", base, ref, "--"}, paths...)...)
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(out, "\n"), nil
}
