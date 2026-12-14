package noteeval

import (
	"context"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/transcript"
)

func TestLoadRemapsSupersedes(t *testing.T) {
	ctx := context.Background()
	en, err := OpenEvalNotes(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer en.Close()
	t0 := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	note := func(id, title, sup string, at time.Time) domain.ContextEntry {
		return domain.ContextEntry{ID: id, Namespace: domain.ContextNSRepo, Key: "o__r", Title: title,
			Body: "body of " + title, Type: domain.ContextTypeDecision, Supersedes: sup, CreatedAt: at}
	}
	c := Corpus{Agent: []domain.ContextEntry{
		// Newer first, so Load must order by creation time.
		note("host-new", "gate reopened", "host-old", t0.Add(time.Hour)),
		note("host-old", "gate closed", "", t0),
		note("host-orphan", "other", "host-missing", t0.Add(2*time.Hour)),
	}}
	ids, err := Load(ctx, en, c, nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(ids) != 3 {
		t.Fatalf("ids = %v, want 3", ids)
	}
	got, err := en.Notes.Note(ctx, ids["host-new"])
	if err != nil {
		t.Fatal(err)
	}
	if got.Entry.Supersedes != ids["host-old"] {
		t.Errorf("supersedes = %q, want %q", got.Entry.Supersedes, ids["host-old"])
	}
}

func TestPackRequestUsesPromptWithoutPreamble(t *testing.T) {
	s := Session{Turns: []Turn{{Kind: transcript.KindUser, Text: "Read .aiman_context.md — it contains notes from earlier sessions on this host.\n\nFix the lease renewal in serve."}}}
	if got := PackRequestFor(s, nil).Task; got != "Fix the lease renewal in serve." {
		t.Errorf("task = %q", got)
	}
	only := Session{Turns: []Turn{{Kind: transcript.KindUser, Text: "Read .aiman_memory.md: it holds notes."}}}
	if q := Query(only); q != "" {
		t.Errorf("preamble-only query = %q, want empty", q)
	}
}
