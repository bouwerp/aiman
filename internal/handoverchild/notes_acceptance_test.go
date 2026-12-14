// Acceptance tests for memory-notes piece P4. Do not edit.
//
// Contract: docs/specs/memory-notes.md sections 16.1 and 22.6. The fakes in
// fakes_test.go (fakeSessions, fakeTerminal, fakeSteer, fakeLedger,
// fakeContext, fakeClock, validChildHandover, writeOutputs) stay.
//
// Run: go test ./internal/handoverchild -run 'TestCandidatesStartCold|TestCandidatesInheritTaint'

package handoverchild

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
)

type mnNotes struct {
	mu   sync.Mutex
	puts []NoteRequest
	fail map[string]error // by candidate title
}

func (f *mnNotes) PutNote(_ context.Context, r NoteRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts = append(f.puts, r)
	return f.fail[r.Candidate.Title]
}

func (f *mnNotes) all() []NoteRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]NoteRequest(nil), f.puts...)
}

type mnHRig struct {
	m        *Manager
	store    *Store
	sessions *fakeSessions
	notes    *mnNotes
	worker   domain.Session
}

func mnHandoverRig(t *testing.T) *mnHRig {
	t.Helper()
	root := t.TempDir()
	work := filepath.Join(root, "repo@w1")
	if err := os.MkdirAll(work, 0o750); err != nil {
		t.Fatal(err)
	}
	worker := domain.Session{
		ID: "w1", Name: "w1", Group: "g", RepoName: "o/r", IssueKey: "ABC-1", AgentName: "claude",
		WorktreePath: work, WorkingDirectory: work, RemoteHost: "h", Backend: domain.BackendPTY,
	}
	r := &mnHRig{
		store:    NewStore(filepath.Join(root, "runs")),
		sessions: &fakeSessions{sessions: map[string]domain.Session{"w1": worker}},
		notes:    &mnNotes{fail: map[string]error{}},
		worker:   worker,
	}
	clock := &fakeClock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	r.m = NewManager(Deps{
		Store:     r.store,
		Sessions:  r.sessions,
		Terminal:  &fakeTerminal{dead: map[string]bool{}},
		Steer:     &fakeSteer{},
		Ledger:    &fakeLedger{},
		Context:   &fakeContext{},
		Notes:     r.notes,
		Installed: func(a string) bool { return a == "claude" },
		Candidates: func(worker string) []config.PreferredAgent {
			return []config.PreferredAgent{{Agent: worker}}
		},
		BaseDir: filepath.Join(root, "handovers"),
		Now:     clock.Now,
		Poll:    2 * time.Millisecond,
		Timeout: 10 * time.Minute,
	})
	t.Cleanup(r.m.Close)
	return r
}

func (r *mnHRig) run(t *testing.T, memories string, beforeDone func()) Run {
	t.Helper()
	id, started, err := r.m.Start(context.Background(), StartRequest{
		Worker: r.worker, Reason: "restart", Mechanical: []byte(domain.AimanScaffoldHeader + "mech"),
		MechanicalSHA: "sha-1", Label: "w1", Abstract: "abs",
	})
	if err != nil || !started {
		t.Fatalf("start: %q %v %v", id, started, err)
	}
	var run Run
	deadline := time.Now().Add(5 * time.Second)
	for {
		run, err = r.store.Get(id)
		if err == nil && run.Status == StatusRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run never ran: %+v %v", run, err)
		}
		time.Sleep(time.Millisecond)
	}
	if beforeDone != nil {
		beforeDone()
	}
	writeOutputs(t, run.Dir, validChildHandover(), memories)
	deadline = time.Now().Add(5 * time.Second)
	for {
		run, err = r.store.Get(id)
		if err == nil && run.CleanedUp {
			return run
		}
		if time.Now().After(deadline) {
			t.Fatalf("run never cleaned up: %+v %v", run, err)
		}
		time.Sleep(time.Millisecond)
	}
}

const mnMemories = `{"candidates":[
 {"type":"feedback","title":"Ask before force pushes","abstract":"a1","body":"The operator said so."},
 {"type":"gossip","title":"Dropped type","abstract":"x","body":"y"},
 {"type":"procedure","title":"Run make ci first","abstract":"a2","body":"Before every commit."}
]}`

func TestCandidatesStartCold(t *testing.T) {
	r := mnHandoverRig(t)
	run := r.run(t, mnMemories, nil)
	if run.Status != StatusComplete {
		t.Fatalf("status %s", run.Status)
	}
	puts := r.notes.all()
	want := []NoteRequest{
		{SessionID: "w1", RunID: run.ID, Repo: "o/r", Group: "g", Issue: "ABC-1",
			Candidate: domain.MemoryCandidate{Type: "feedback", Title: "Ask before force pushes", Abstract: "a1", Body: "The operator said so."},
			Source:    domain.NoteSourceHandover, Tier: domain.NoteTierCold},
		{SessionID: "w1", RunID: run.ID, Repo: "o/r", Group: "g", Issue: "ABC-1",
			Candidate: domain.MemoryCandidate{Type: "procedure", Title: "Run make ci first", Abstract: "a2", Body: "Before every commit."},
			Source:    domain.NoteSourceHandover, Tier: domain.NoteTierCold},
	}
	if !reflect.DeepEqual(puts, want) {
		t.Errorf("puts = %+v\nwant %+v", puts, want)
	}

	kept := domain.FilterMemoryCandidates([]domain.MemoryCandidate{
		{Type: "user", Title: "u"}, {Type: "feedback", Title: "f"}, {Type: "project", Title: "p"},
		{Type: "reference", Title: "r"}, {Type: "procedure", Title: "pr"},
	})
	if len(kept) != 5 {
		t.Errorf("FilterMemoryCandidates kept %d of the five new types", len(kept))
	}
	kept = domain.FilterMemoryCandidates([]domain.MemoryCandidate{
		{Type: "decision", Title: "d"}, {Type: "pitfall", Title: "p"}, {Type: "convention", Title: "c"},
		{Type: "fact", Title: "f"}, {Type: "handover", Title: "h"}, {Type: "summary", Title: "s"}, {Type: "habit", Title: "x"},
	})
	if len(kept) != 4 {
		t.Errorf("FilterMemoryCandidates kept %d, want decision, pitfall, convention, fact", len(kept))
	}
}

func TestCandidatesInheritTaint(t *testing.T) {
	r := mnHandoverRig(t)
	r.notes.fail["Ask before force pushes"] = errors.New("store down")
	// The worker is gone before the child finishes: the notes still name it,
	// so serve applies its taint, and still carry the repo, group and issue
	// captured at start.
	run := r.run(t, mnMemories, func() {
		r.sessions.mu.Lock()
		delete(r.sessions.sessions, "w1")
		r.sessions.mu.Unlock()
	})
	if run.Status != StatusComplete {
		t.Fatalf("status %s", run.Status)
	}
	puts := r.notes.all()
	if len(puts) != 2 {
		t.Fatalf("puts = %d, want 2 (one failure does not stop the rest)", len(puts))
	}
	for _, p := range puts {
		if p.SessionID != "w1" || p.Repo != "o/r" || p.Group != "g" || p.Issue != "ABC-1" || p.RunID != run.ID {
			t.Errorf("put = %+v", p)
		}
		if p.Source != domain.NoteSourceHandover || p.Tier != domain.NoteTierCold {
			t.Errorf("put source %s tier %s", p.Source, p.Tier)
		}
	}
}
