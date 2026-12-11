package contextstore

// Acceptance tests for the shared-memory design (piece M5). Do not edit.
//
// Contract assumed (docs/specs/shared-memory.md 8.1):
//
//	func NoteText(e domain.ContextEntry) string
//	func WriteThrough(ctx context.Context, store domain.ContextStore, e domain.ContextEntry,
//		retain func(context.Context, domain.ContextEntry) error) (domain.ContextEntry, error)
//	func (s *Files) All(ctx context.Context) ([]domain.ContextEntry, error)
//	func EntryFromMemory(f MemoryFile) domain.ContextEntry
//
// Run: go test ./internal/contextstore -run TestMemoryBacked

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/domain"
)

type wtFailStore struct {
	domain.ContextStore
	puts int
}

func (f *wtFailStore) Put(context.Context, domain.ContextEntry) (domain.ContextEntry, error) {
	f.puts++
	return domain.ContextEntry{}, errors.New("disk full")
}

func wtNote(title string) domain.ContextEntry {
	return domain.ContextEntry{
		Namespace: domain.ContextNSRepo, Key: "owner/app",
		Title: title, Abstract: "Short abstract of " + title, Body: "The full body of " + title + ".",
	}
}

func TestMemoryBackedWriteThroughPutsFileThenRetains(t *testing.T) {
	ctx := context.Background()
	store := NewFiles(t.TempDir())
	var got []domain.ContextEntry
	stored, err := WriteThrough(ctx, store, wtNote("CGO off"), func(_ context.Context, e domain.ContextEntry) error {
		// The file is written before the retain runs.
		if _, err := store.Get(ctx, e.ID); err != nil {
			t.Errorf("retain ran before the note was on disk: %v", err)
		}
		got = append(got, e)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if stored.ID == "" {
		t.Fatal("stored note has no id")
	}
	if len(got) != 1 || got[0].ID != stored.ID || got[0].Title != "CGO off" {
		t.Fatalf("retain got %+v, want the stored note once", got)
	}
}

func TestMemoryBackedWriteThroughRetainFailureKeepsPut(t *testing.T) {
	ctx := context.Background()
	store := NewFiles(t.TempDir())
	stored, err := WriteThrough(ctx, store, wtNote("kept"), func(context.Context, domain.ContextEntry) error {
		return errors.New("engine queue broken")
	})
	if err != nil {
		t.Fatalf("a retain failure failed the put: %v", err)
	}
	if _, err := store.Get(ctx, stored.ID); err != nil {
		t.Fatalf("note not stored: %v", err)
	}
	// nil retain is a plain put.
	if _, err := WriteThrough(ctx, store, wtNote("plain"), nil); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryBackedWriteThroughPutFailureSkipsRetain(t *testing.T) {
	fail := &wtFailStore{}
	called := false
	_, err := WriteThrough(context.Background(), fail, wtNote("lost"), func(context.Context, domain.ContextEntry) error {
		called = true
		return nil
	})
	if err == nil {
		t.Fatal("a failed put answered success")
	}
	if called || fail.puts != 1 {
		t.Fatalf("retain called %v, puts %d", called, fail.puts)
	}
}

func TestMemoryBackedNoteText(t *testing.T) {
	e := wtNote("Auth cookie")
	got := NoteText(e)
	if !strings.HasPrefix(got, "Auth cookie") {
		t.Fatalf("text does not start with the title: %q", got)
	}
	for _, want := range []string{e.Abstract, e.Body} {
		if !strings.Contains(got, want) {
			t.Errorf("text %q lacks %q", got, want)
		}
	}
	if got != strings.TrimSpace(got) {
		t.Errorf("text not trimmed: %q", got)
	}

	same := domain.ContextEntry{Title: "T", Abstract: "same text", Body: "same text"}
	if n := strings.Count(NoteText(same), "same text"); n != 1 {
		t.Errorf("abstract equal to body written %d times: %q", n, NoteText(same))
	}
	if got := NoteText(domain.ContextEntry{Title: "Only", Abstract: "abs"}); strings.Contains(got, "\n\n\n") || !strings.Contains(got, "abs") {
		t.Errorf("empty body: %q", got)
	}

	big := domain.ContextEntry{Title: "Big", Body: strings.Repeat("é", 20<<10)}
	out := NoteText(big)
	if len(out) > 16<<10 {
		t.Errorf("text is %d bytes, over 16 KiB", len(out))
	}
	if !utf8.ValidString(out) {
		t.Error("text cut inside a rune")
	}
}

func TestMemoryBackedAllListsEveryLiveNote(t *testing.T) {
	ctx := context.Background()
	store := NewFiles(t.TempDir())
	var ids []string
	for i := 0; i < 60; i++ {
		e := wtNote(fmt.Sprintf("note %02d", i))
		switch i % 3 {
		case 1:
			e.Namespace, e.Key = domain.ContextNSGroup, "g1"
		case 2:
			e.Namespace, e.Key = domain.ContextNSHost, "host"
		}
		stored, err := store.Put(ctx, e)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, stored.ID)
	}
	expired := wtNote("expired")
	expired.ValidUntil = time.Now().Add(-time.Hour)
	if _, err := store.Put(ctx, expired); err != nil {
		t.Fatal(err)
	}
	newer := wtNote("replacement")
	newer.Supersedes = ids[0]
	stored, err := store.Put(ctx, newer)
	if err != nil {
		t.Fatal(err)
	}

	all, err := store.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, e := range all {
		if seen[e.ID] {
			t.Errorf("note %s listed twice", e.ID)
		}
		seen[e.ID] = true
		if e.Title == "expired" {
			t.Error("an expired note is listed")
		}
	}
	if seen[ids[0]] {
		t.Error("a superseded note is listed")
	}
	if !seen[stored.ID] {
		t.Error("the superseding note is missing")
	}
	for _, id := range ids[1:] {
		if !seen[id] {
			t.Errorf("live note %s missing", id)
		}
	}
	if len(all) != 60 {
		t.Errorf("All listed %d notes, want 60 (59 live plus the replacement)", len(all))
	}
}

func TestMemoryBackedEntryFromMemoryMatchesContextImport(t *testing.T) {
	files := []MemoryFile{
		{Agent: "claude", RelPath: ".claude/projects/x/memory/a.md", Title: "Pnpm", Body: "Always use pnpm.", Repo: "acme/app"},
		{Agent: "grok", RelPath: ".grok/memory/MEMORY.md", Title: "Prefs", Body: "Terse answers."},
	}
	res, err := ImportMemories(context.Background(), nil, files, "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Notes) != 2 {
		t.Fatalf("dry-run import notes %+v", res.Notes)
	}
	for i, f := range files {
		e := EntryFromMemory(f)
		n := res.Notes[i]
		if e.ID != n.ID || e.Namespace != n.NS || e.Key != n.Key || e.Title != n.Title {
			t.Errorf("EntryFromMemory(%s) = %s %s/%s %q, context import writes %s %s/%s %q",
				f.RelPath, e.ID, e.Namespace, e.Key, e.Title, n.ID, n.NS, n.Key, n.Title)
		}
		if !strings.Contains(e.Body, strings.TrimSuffix(f.Body, ".")) {
			t.Errorf("body %q lacks the file's", e.Body)
		}
	}
	if e := EntryFromMemory(files[1]); e.Namespace != domain.ContextNSHost {
		t.Errorf("a memory with no repo goes to %s, want host", e.Namespace)
	}
}
