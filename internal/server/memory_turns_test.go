package server

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/memory"
)

func TestMemoryTurnsResumesAfterCursor(t *testing.T) {
	raw, err := os.ReadFile("../transcript/testdata/claude/session.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.SplitAfter(raw, []byte("\n"))
	half := len(lines) / 2
	home := t.TempDir()
	dir := filepath.Join(home, ".claude", "projects", "-w-x")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "s1.jsonl")
	if err := os.WriteFile(path, bytes.Join(lines[:half], nil), 0o600); err != nil {
		t.Fatal(err)
	}
	sess := domain.Session{ID: "x", AgentName: "claude", AgentSessionID: "s1", WorkingDirectory: "/w/x"}
	turns := NewMemoryTurns(NewTranscriptSource(home))

	first, c1, err := turns.Turns(context.Background(), sess, memory.Cursor{})
	if err != nil {
		t.Fatal(err)
	}
	if len(first) == 0 || c1.Path != path || c1.Offset <= 0 {
		t.Fatalf("first read: %d items, cursor %+v", len(first), c1)
	}
	again, c2, err := turns.Turns(context.Background(), sess, c1)
	if err != nil || len(again) != 0 || c2 != c1 {
		t.Fatalf("idle read: %d items, cursor %+v, err %v", len(again), c2, err)
	}

	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	second, c3, err := turns.Turns(context.Background(), sess, c1)
	if err != nil || c3.Offset <= c1.Offset {
		t.Fatalf("second read: cursor %+v, err %v", c3, err)
	}
	all, _, err := NewMemoryTurns(NewTranscriptSource(home)).Turns(context.Background(), sess, memory.Cursor{})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, it := range append(first, second...) {
		if seen[it.ID] {
			t.Fatalf("item %s returned twice", it.ID)
		}
		seen[it.ID] = true
	}
	if len(seen) != len(all) {
		t.Fatalf("incremental reads gave %d items, a full read %d", len(seen), len(all))
	}

	// Another path starts from the beginning.
	moved, _, err := turns.Turns(context.Background(), sess, memory.Cursor{Path: "/elsewhere", Offset: c3.Offset})
	if err != nil || len(moved) != len(all) {
		t.Fatalf("other path: %d items, err %v", len(moved), err)
	}
}

func TestMemoryTurnsNoReader(t *testing.T) {
	turns := NewMemoryTurns(NewTranscriptSource(t.TempDir()))
	_, _, err := turns.Turns(context.Background(), domain.Session{ID: "x", AgentName: "cursor-agent"}, memory.Cursor{})
	if !errors.Is(err, memory.ErrNoReader) {
		t.Fatalf("err %v", err)
	}
	items, _, err := turns.Turns(context.Background(), domain.Session{ID: "x", AgentName: "claude", AgentSessionID: "s", WorkingDirectory: "/w"}, memory.Cursor{})
	if err != nil || len(items) != 0 {
		t.Fatalf("no file yet: %d items, err %v", len(items), err)
	}
}
