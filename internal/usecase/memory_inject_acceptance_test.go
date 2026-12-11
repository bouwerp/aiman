package usecase

// Acceptance tests for the shared-memory design (piece M5). Do not edit.
//
// Contract assumed (docs/specs/shared-memory.md 8.5):
//
//	const MemoryFileName = ".aiman_memory.md"
//	const MemoryPackPrompt = "Read " + MemoryFileName + ": it holds ..."
//	type SessionPackRequest struct {
//		Dir     string
//		Group   string
//		Repos   []string
//		Issue   string
//		Task    string
//		Session string
//	}
//	func InjectSessionMemory(ctx context.Context, remote contextRemote, r SessionPackRequest, prompt string) string
//
// The remote call is `aiman context pack` with --group, --repo (one repo) or
// --repos a,b (several), --task (cut to 2000 runes), --issue and --session,
// each value through shellx.Quote. source "memory" writes <Dir>/.aiman_memory.md
// and prepends MemoryPackPrompt; source "files" or none keeps the old
// .aiman_context.md path and ContextPackPrompt.
//
// Run: go test ./internal/usecase -run TestMemoryBacked

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/shellx"
)

type injRemote struct {
	pack  string
	err   error
	packs []string
	wrote map[string]string
}

func (f *injRemote) Execute(_ context.Context, cmd string) (string, error) {
	if strings.Contains(cmd, "aiman context pack") {
		f.packs = append(f.packs, cmd)
		return f.pack, f.err
	}
	return "", nil // sha256sum of a file that is not there yet
}

func (f *injRemote) WriteFile(_ context.Context, path string, content []byte) error {
	if f.wrote == nil {
		f.wrote = map[string]string{}
	}
	f.wrote[path] = string(content)
	return nil
}

func injPack(t *testing.T, text, source string) string {
	t.Helper()
	m := map[string]any{"type": "context_pack", "text": text}
	if source != "" {
		m["source"] = source
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

const injMemoryText = "# Memory\n\nWhat aiman remembers about this repository and this task.\n\n## Overview (owner/app)\n\nA Go CLI.\n\n## Recalled\n\n- build with make ci\n"

func TestMemoryBackedInjectWritesMemoryFile(t *testing.T) {
	r := &injRemote{pack: injPack(t, injMemoryText, "memory")}
	req := SessionPackRequest{Dir: "/wt", Group: "G1", Repos: []string{"owner/app"}, Issue: "ABC-1",
		Task: "Fix the login cookie", Session: "s1"}
	got := InjectSessionMemory(context.Background(), r, req, "Implement ABC-1.")

	if len(r.packs) != 1 {
		t.Fatalf("pack calls %q, want one", r.packs)
	}
	cmd := r.packs[0]
	for _, want := range []string{
		"--group " + shellx.Quote("G1"),
		"--repo " + shellx.Quote("owner/app"),
		"--task " + shellx.Quote("Fix the login cookie"),
		"--issue " + shellx.Quote("ABC-1"),
		"--session " + shellx.Quote("s1"),
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("pack command %q lacks %q", cmd, want)
		}
	}
	if strings.Contains(cmd, "--repos") {
		t.Errorf("a single repo used --repos: %q", cmd)
	}

	body, ok := r.wrote["/wt/.aiman_memory.md"]
	if !ok {
		t.Fatalf("no .aiman_memory.md written; wrote %v", injKeys(r.wrote))
	}
	if !strings.Contains(body, "## Overview (owner/app)") || !strings.Contains(body, "build with make ci") {
		t.Errorf(".aiman_memory.md = %q", body)
	}
	if _, ok := r.wrote["/wt/.aiman_context.md"]; ok {
		t.Error(".aiman_context.md written while memory answered")
	}
	if !strings.HasPrefix(got, MemoryPackPrompt) || !strings.HasSuffix(got, "Implement ABC-1.") {
		t.Errorf("prompt %q: want the memory pointer first, then the task", got)
	}
	if MemoryFileName != ".aiman_memory.md" || !strings.Contains(MemoryPackPrompt, MemoryFileName) {
		t.Errorf("MemoryFileName %q, MemoryPackPrompt %q", MemoryFileName, MemoryPackPrompt)
	}
}

func TestMemoryBackedInjectWithoutOverviewStillWrites(t *testing.T) {
	text := "# Memory\n\nWhat aiman remembers about this repository and this task.\n\n## Recalled\n\n- tests need TMPDIR=/tmp\n"
	r := &injRemote{pack: injPack(t, text, "memory")}
	got := InjectSessionMemory(context.Background(), r, SessionPackRequest{Dir: "/wt", Repos: []string{"owner/app"}, Task: "x"}, "Go.")
	if body := r.wrote["/wt/.aiman_memory.md"]; !strings.Contains(body, "TMPDIR=/tmp") {
		t.Fatalf("memory file %q", body)
	}
	if !strings.HasPrefix(got, MemoryPackPrompt) {
		t.Fatalf("prompt %q", got)
	}
}

func TestMemoryBackedInjectFallsBackToContextFile(t *testing.T) {
	pack := "# Shared context\n\nNotes from earlier sessions on this host.\n\n- **Cookie** [fact] (`n1`): set it on the API host\n"
	for name, source := range map[string]string{"files": "files", "older serve": ""} {
		t.Run(name, func(t *testing.T) {
			r := &injRemote{pack: injPack(t, pack, source)}
			got := InjectSessionMemory(context.Background(), r, SessionPackRequest{Dir: "/wt", Group: "G1", Repos: []string{"owner/app"}, Task: "t"}, "Do it.")
			if body := r.wrote["/wt/.aiman_context.md"]; !strings.Contains(body, "set it on the API host") {
				t.Fatalf(".aiman_context.md = %q (wrote %v)", body, injKeys(r.wrote))
			}
			if _, ok := r.wrote["/wt/.aiman_memory.md"]; ok {
				t.Error(".aiman_memory.md written for a files answer")
			}
			if !strings.HasPrefix(got, ContextPackPrompt) || strings.Contains(got, MemoryPackPrompt) {
				t.Errorf("prompt %q", got)
			}
		})
	}
}

func TestMemoryBackedInjectLeavesPromptAloneWithoutPack(t *testing.T) {
	for name, r := range map[string]*injRemote{
		"empty text":  {pack: injPack(t, "", "memory")},
		"call failed": {err: errors.New("ssh: broken pipe")},
		"no output":   {},
	} {
		t.Run(name, func(t *testing.T) {
			got := InjectSessionMemory(context.Background(), r, SessionPackRequest{Dir: "/wt", Repos: []string{"owner/app"}, Task: "t"}, "Just this.")
			if got != "Just this." {
				t.Errorf("prompt %q", got)
			}
			if len(r.wrote) != 0 {
				t.Errorf("wrote %v", injKeys(r.wrote))
			}
		})
	}
}

func TestMemoryBackedInjectWorkspaceOneCall(t *testing.T) {
	r := &injRemote{pack: injPack(t, injMemoryText, "memory")}
	InjectSessionMemory(context.Background(), r, SessionPackRequest{Dir: "/ws", Group: "G", Repos: []string{"owner/app", "owner/phone"}, Task: "t"}, "p")
	if len(r.packs) != 1 {
		t.Fatalf("pack calls %d, want one for the workspace", len(r.packs))
	}
	if !strings.Contains(r.packs[0], "--repos "+shellx.Quote("owner/app,owner/phone")) {
		t.Errorf("workspace pack command %q", r.packs[0])
	}
	if _, ok := r.wrote["/ws/.aiman_memory.md"]; !ok {
		t.Errorf("wrote %v", injKeys(r.wrote))
	}
}

func TestMemoryBackedInjectCutsTaskAndOmitsEmptyFlags(t *testing.T) {
	r := &injRemote{pack: injPack(t, injMemoryText, "memory")}
	task := strings.Repeat("ü", 3000)
	InjectSessionMemory(context.Background(), r, SessionPackRequest{Dir: "/wt", Repos: []string{"owner/app"}, Task: task}, "p")
	cmd := r.packs[0]
	if !strings.Contains(cmd, "--task "+shellx.Quote(strings.Repeat("ü", 2000))) || strings.Contains(cmd, strings.Repeat("ü", 2001)) {
		t.Errorf("task not cut to 2000 runes: %d runes in the command", utf8.RuneCountInString(cmd))
	}
	for _, flag := range []string{"--group", "--issue", "--session"} {
		if strings.Contains(cmd, flag) {
			t.Errorf("empty %s sent: %q", flag, cmd)
		}
	}
}

// Create, workspace create and restart all inject through InjectSessionMemory.
func TestMemoryBackedCreateAndRestartUseSessionMemory(t *testing.T) {
	for _, f := range []string{"flow_manager.go", "workspace_create.go", "restart_session.go"} {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(raw)
		if !strings.Contains(src, "InjectSessionMemory(") {
			t.Errorf("%s does not call InjectSessionMemory", f)
		}
		for _, old := range []string{"InjectSharedContext(", "InjectWorkspaceContext("} {
			if strings.Contains(src, old) {
				t.Errorf("%s still calls %s", f, strings.TrimSuffix(old, "("))
			}
		}
	}
}

func injKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
