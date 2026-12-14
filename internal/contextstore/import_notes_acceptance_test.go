// Acceptance tests for memory-notes piece P4. Do not edit.
//
// Contract: docs/specs/memory-notes.md sections 16.2 and 22.6. Uses the P1
// rig in notes_acceptance_test.go.
//
// Run: go test ./internal/contextstore -run 'TestCollectQwen|TestImportStartsCold'

package contextstore

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

func mnWriteFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCollectQwen(t *testing.T) {
	if got := ParseImportAgents("all"); !reflect.DeepEqual(got, []string{"claude", "grok", "codex", "agy", "qwen"}) {
		t.Errorf("ParseImportAgents(all) = %v", got)
	}
	if got := ParseImportAgents("qwen-code, claude"); !reflect.DeepEqual(got, []string{"qwen", "claude"}) {
		t.Errorf("ParseImportAgents(qwen-code, claude) = %v", got)
	}

	home := t.TempDir()
	t.Setenv("QWEN_HOME", "")
	q := filepath.Join(home, ".qwen")
	mnWriteFile(t, filepath.Join(q, "memories", "prefs.md"), "---\nname: Tabs not spaces\n---\nThe operator wants tabs.\n")
	mnWriteFile(t, filepath.Join(q, "projects", "-w-x", "memory", "MEMORY.md"), "# Index\n- builds.md\n")
	mnWriteFile(t, filepath.Join(q, "projects", "-w-x", "memory", "builds.md"), "---\nname: Build rule\n---\nRun make ci.\n")
	mnWriteFile(t, filepath.Join(q, "projects", "-w-y", "memory", "MEMORY.md"), "# Only index\nUse the fast path.\n")
	mnWriteFile(t, filepath.Join(q, "memories", "empty.md"), "")

	files := CollectMemories(home, []string{"qwen"})
	var titles []string
	for _, f := range files {
		if f.Agent != "qwen" {
			t.Errorf("%s: agent %q", f.RelPath, f.Agent)
		}
		if f.Repo != "" {
			t.Errorf("%s: repo %q, want none (no git checkout)", f.RelPath, f.Repo)
		}
		titles = append(titles, f.Title)
	}
	sort.Strings(titles)
	if !reflect.DeepEqual(titles, []string{"Build rule", "Only index", "Tabs not spaces"}) {
		t.Errorf("titles = %v (MEMORY.md skipped only beside other notes; empty file skipped)", titles)
	}
	for _, f := range files {
		if f.Title == "Build rule" && !strings.HasSuffix(filepath.ToSlash(f.RelPath), "projects/-w-x/memory/builds.md") {
			t.Errorf("rel path %q", f.RelPath)
		}
	}
	if e := EntryFromMemory(files[0]); !strings.HasPrefix(e.Title, "Qwen: ") {
		t.Errorf("entry title %q, want the Qwen label", e.Title)
	}

	// QWEN_HOME moves the root.
	alt := t.TempDir()
	mnWriteFile(t, filepath.Join(alt, "memories", "alt.md"), "---\nname: Alt root\n---\nFrom QWEN_HOME.\n")
	t.Setenv("QWEN_HOME", alt)
	files = CollectMemories(home, []string{"qwen"})
	if len(files) != 1 || files[0].Title != "Alt root" {
		t.Errorf("with QWEN_HOME: %+v", files)
	}
}

func TestImportStartsCold(t *testing.T) {
	r := mnOpen(t, TierConfig{})
	ctx := context.Background()
	files := []MemoryFile{
		{Agent: "claude", RelPath: ".claude/projects/-w-a/memory/a.md", Title: "Use shortTempDir", Abstract: "socket tests", Body: "Paths are capped at 108 bytes."},
		{Agent: "claude", RelPath: ".claude/projects/-w-a/memory/empty.md", Title: "Empty"},
	}
	dry, err := ImportNotes(ctx, r.n, files, true)
	if err != nil {
		t.Fatal(err)
	}
	if dry.Imported != 1 || dry.Skipped != 1 || !dry.DryRun || len(dry.Notes) != 1 {
		t.Fatalf("dry run = %+v", dry)
	}
	id := dry.Notes[0].ID
	if _, err := r.n.Note(ctx, id); err == nil {
		t.Fatal("dry run stored a note")
	}

	res, err := ImportNotes(ctx, r.n, files, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Imported != 1 || res.Skipped != 1 || res.Notes[0].ID != id {
		t.Fatalf("import = %+v", res)
	}
	n := r.note(id)
	mnWant(t, "source", n.Prov.Source, domain.NoteSourceNative)
	mnWant(t, "taint", n.Prov.Taint, domain.NoteTaintWeak)
	if !reflect.DeepEqual(n.Prov.TaintReasons, []string{"native_import"}) {
		t.Errorf("reasons = %v", n.Prov.TaintReasons)
	}
	mnWant(t, "tier", n.Tier.Tier, domain.NoteTierCold)

	// Uses raise it to warm (its cap); a second import keeps the tier.
	r.use(id, UseGet, 3)
	mnWant(t, "after uses", r.tierOf(id), domain.NoteTierWarm)
	files[0].Body = "Paths are capped at 108 bytes on Linux."
	again, err := ImportNotes(ctx, r.n, files, false)
	if err != nil || again.Notes[0].ID != id {
		t.Fatalf("reimport = %+v, %v", again, err)
	}
	n = r.note(id)
	mnWant(t, "tier after reimport", n.Tier.Tier, domain.NoteTierWarm)
	if !strings.Contains(n.Entry.Body, "on Linux") {
		t.Errorf("body not replaced: %q", n.Entry.Body)
	}
}
