// Acceptance tests for the FreeHand design (piece P3). Do not edit.
//
// FreeHand's trust store is from microsoft/FreeHand tag v0.1.1 (commit
// 26ec14cd), src/freehand/session.py: trust(cwd) reads
// config.json["projects"][project_key(cwd)], where project_key is
// `git rev-parse --show-toplevel` of the resolved cwd, else the resolved cwd,
// and the value is the string "trusted" or "untrusted" (set_trust merges into
// the existing settings). read_settings refuses a file that is not a JSON
// object, and the CLI will not start with one.

package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// fhp3TrustHost gives a temp home, a base dir for workspaces that git will
// not search above, and fake copilot and gh so the other trust steps stay
// local.
func fhp3TrustHost(t *testing.T, freehand bool) (home, base string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	home = t.TempDir()
	base = t.TempDir()
	bin := t.TempDir()
	for _, name := range []string{"copilot", "gh"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil { //nolint:gosec // an executable test double
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GIT_CEILING_DIRECTORIES", base)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if freehand {
		if err := os.MkdirAll(filepath.Join(home, ".freehand"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return home, base
}

func fhp3GitRepo(t *testing.T, home, dir string) {
	t.Helper()
	cmd := exec.Command("git", "init", "-q", dir)
	cmd.Env = append(os.Environ(), "HOME="+home)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
}

func fhp3Resolved(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func fhp3WriteConfig(t *testing.T, home, body string) string {
	t.Helper()
	path := filepath.Join(home, ".freehand", "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func fhp3Projects(t *testing.T, home string) (map[string]any, map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(home, ".freehand", "config.json"))
	if err != nil {
		t.Fatalf("config.json: %v", err)
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatalf("config.json is not JSON: %v\n%s", err, raw)
	}
	projects, _ := root["projects"].(map[string]any)
	return root, projects
}

func TestFreehandTrustGitRoot(t *testing.T) {
	home, base := fhp3TrustHost(t, true)
	repo := filepath.Join(base, "repo")
	fhp3GitRepo(t, home, repo)
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	fhp3WriteConfig(t, home, `{"model":"claude-opus-5-5","hooks":{"pre_bash":["a.sh"]},"projects":{"/other":"trusted","/no":"untrusted"}}`)

	TrustWorkspacePaths(context.Background(), shellRemote{home: home}, sub, "")

	root, projects := fhp3Projects(t, home)
	key := fhp3Resolved(t, repo)
	if v, ok := projects[key].(string); !ok || v != "trusted" {
		t.Fatalf("projects[%q] = %v, want \"trusted\"; projects %v", key, projects[key], projects)
	}
	if _, ok := projects[fhp3Resolved(t, sub)]; ok {
		t.Errorf("the key is the git root, not the subdirectory: %v", projects)
	}
	if projects["/other"] != "trusted" || projects["/no"] != "untrusted" {
		t.Errorf("other projects lost: %v", projects)
	}
	if root["model"] != "claude-opus-5-5" {
		t.Errorf("model lost: %v", root)
	}
	hooks, _ := root["hooks"].(map[string]any)
	if pre, _ := hooks["pre_bash"].([]any); len(pre) != 1 || pre[0] != "a.sh" {
		t.Errorf("hooks changed: %v", root["hooks"])
	}
}

func TestFreehandTrustCreatesConfigInFreehandDir(t *testing.T) {
	home, base := fhp3TrustHost(t, true)
	repo := filepath.Join(base, "repo")
	fhp3GitRepo(t, home, repo)

	TrustWorkspacePaths(context.Background(), shellRemote{home: home}, repo, repo)

	_, projects := fhp3Projects(t, home)
	if projects[fhp3Resolved(t, repo)] != "trusted" {
		t.Fatalf("projects = %v", projects)
	}
}

func TestFreehandTrustNonGitDir(t *testing.T) {
	home, base := fhp3TrustHost(t, true)
	plain := filepath.Join(base, "plain")
	if err := os.MkdirAll(plain, 0o700); err != nil {
		t.Fatal(err)
	}
	fhp3WriteConfig(t, home, `{}`)

	TrustWorkspacePaths(context.Background(), shellRemote{home: home}, plain, "")

	_, projects := fhp3Projects(t, home)
	key := fhp3Resolved(t, plain)
	if v, ok := projects[key].(string); !ok || v != "trusted" {
		t.Fatalf("projects[%q] = %v, want \"trusted\"; projects %v", key, projects[key], projects)
	}
}

func TestFreehandTrustKeepsUntrusted(t *testing.T) {
	home, base := fhp3TrustHost(t, true)
	repo := filepath.Join(base, "repo")
	fhp3GitRepo(t, home, repo)
	key := fhp3Resolved(t, repo)
	body, _ := json.Marshal(map[string]any{"projects": map[string]any{key: "untrusted"}})
	fhp3WriteConfig(t, home, string(body))

	TrustWorkspacePaths(context.Background(), shellRemote{home: home}, repo, "")

	_, projects := fhp3Projects(t, home)
	if projects[key] != "untrusted" {
		t.Fatalf("an untrusted decision was changed: %v", projects)
	}
}

func TestFreehandTrustLeavesInvalidConfig(t *testing.T) {
	home, base := fhp3TrustHost(t, true)
	repo := filepath.Join(base, "repo")
	fhp3GitRepo(t, home, repo)
	broken := []byte("{\"projects\": {\n")
	path := fhp3WriteConfig(t, home, string(broken))

	TrustWorkspacePaths(context.Background(), shellRemote{home: home}, repo, "")

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, broken) {
		t.Errorf("invalid config.json rewritten:\n%s", got)
	}
	// The other agents are still trusted.
	claude, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil {
		t.Fatalf("Claude trust skipped: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(claude, &doc); err != nil {
		t.Fatal(err)
	}
	projects, _ := doc["projects"].(map[string]any)
	entry, _ := projects[repo].(map[string]any)
	if entry["hasTrustDialogAccepted"] != true {
		t.Errorf("Claude trust missing for %s: %s", repo, claude)
	}
}

func TestFreehandTrustNothingWithoutFreehandDir(t *testing.T) {
	home, base := fhp3TrustHost(t, false)
	repo := filepath.Join(base, "repo")
	fhp3GitRepo(t, home, repo)

	TrustWorkspacePaths(context.Background(), shellRemote{home: home}, repo, "")

	if _, err := os.Stat(filepath.Join(home, ".freehand")); !os.IsNotExist(err) {
		t.Errorf("~/.freehand created on a host without FreeHand (err %v)", err)
	}
}
