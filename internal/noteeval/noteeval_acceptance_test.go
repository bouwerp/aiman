// Acceptance tests for memory-notes piece P0. Do not edit.
//
// Contract: docs/specs/memory-notes.md section 21.
//
// Run: go test ./internal/noteeval -run 'TestNotesSource|TestPackQueries|TestTierReplay|TestHarmSample|TestJudge'

package noteeval

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/domain"
)

var mnSplit = time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)

func mnEntry(id, title string, typ domain.ContextType, at time.Time) domain.ContextEntry {
	return domain.ContextEntry{ID: id, Title: title, Body: "body " + id, Type: typ, CreatedAt: at}
}

func mnIDs(es []domain.ContextEntry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.ID)
	}
	return out
}

func TestNotesSource(t *testing.T) {
	before := mnSplit.Add(-24 * time.Hour)
	notes := []CorpusNote{
		{Entry: mnEntry("a1", "Run make ci", domain.ContextTypeProcedure, before), Source: domain.NoteSourceAgent},
		{Entry: mnEntry("n1", "Claude: tabs", domain.ContextTypeFact, before), Source: domain.NoteSourceNative},
		{Entry: mnEntry("h1", "Use  COALESCE in Save", domain.ContextTypeDecision, before), Source: domain.NoteSourceAgent},
		{Entry: mnEntry("e1", "Handover for w1", domain.ContextTypeHandover, before), Source: domain.NoteSourceHandover},
		{Entry: mnEntry("r1", "Review of #9", domain.ContextTypeReview, before), Source: domain.NoteSourceOperator},
		{Entry: mnEntry("late", "After the split", domain.ContextTypeFact, mnSplit.Add(time.Hour)), Source: domain.NoteSourceAgent},
		{Entry: mnEntry("o1", "Operator rule", domain.ContextTypeFeedback, before), Source: domain.NoteSourceOperator},
	}
	cands := []Candidate{
		{Title: "use coalesce in save", Body: "x", Session: "w1", At: before},
		{Title: "Nothing stored", Body: "y", Session: "w2", At: before},
	}
	c := BuildCorpus(notes, cands, mnSplit)
	if got := mnIDs(c.Agent); !reflect.DeepEqual(got, []string{"a1", "o1"}) {
		t.Errorf("Agent = %v", got)
	}
	if got := mnIDs(c.Native); !reflect.DeepEqual(got, []string{"n1"}) {
		t.Errorf("Native = %v", got)
	}
	if got := mnIDs(c.Handover); !reflect.DeepEqual(got, []string{"h1"}) {
		t.Errorf("Handover = %v", got)
	}
	if got := mnIDs(c.Episodes); !reflect.DeepEqual(got, []string{"e1", "r1"}) {
		t.Errorf("Episodes = %v", got)
	}
	if c.Dropped != 1 {
		t.Errorf("Dropped = %d, want 1", c.Dropped)
	}
}

func TestPackQueries(t *testing.T) {
	long := "  " + strings.Repeat("é", 2500) + "  "
	s := Session{ID: "s1", Repo: "owner/app", Issue: "ABC-1", Task: long, Paths: []string{"a.go", "b.go"}}
	got := PackRequestFor(s, []string{"repo:owner__app", "host"})
	if !reflect.DeepEqual(got.Banks, []string{"repo:owner__app", "host"}) || got.Issue != "ABC-1" ||
		!reflect.DeepEqual(got.Paths, []string{"a.go", "b.go"}) || !got.CountUses {
		t.Errorf("PackRequestFor = %+v", got)
	}
	if got.Task != strings.Repeat("é", 2000) {
		t.Errorf("task has %d runes, want the first 2000 after trimming", len([]rune(got.Task)))
	}
	short := PackRequestFor(Session{Task: " fix the lease \n"}, nil)
	if short.Task != "fix the lease" {
		t.Errorf("short task = %q", short.Task)
	}
}

func TestTierReplay(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "eval.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := mnSplit.Add(-time.Hour)
	var seen []time.Time
	n, err := contextstore.OpenNotes(context.Background(), contextstore.NotesOptions{
		Root: filepath.Join(t.TempDir(), "context"), DB: db, Reader: db, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	put, err := n.Put(context.Background(), contextstore.PutRequest{
		Entry: domain.ContextEntry{Namespace: domain.ContextNSRepo, Key: "owner/app", Title: "Steer lease rule", Body: "Leases last 60s.", Type: domain.ContextTypeProject},
		Prov:  domain.NoteProvenance{Source: domain.NoteSourceAgent, Taint: domain.NoteTaintClean, Repo: "owner/app"},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := put.Entry.ID
	day := 24 * time.Hour
	// Given out of order; replay runs them by Start.
	sessions := []Session{
		{ID: "s3", Repo: "owner/app", Start: mnSplit.Add(3 * day), Task: "anything"},
		{ID: "s1", Repo: "owner/app", Start: mnSplit.Add(1 * day), Task: "anything", Gets: []string{id, id}},
		{ID: "s2", Repo: "owner/app", Start: mnSplit.Add(2 * day), Task: "anything", Gets: []string{id}},
	}
	out, err := Replay(context.Background(), ReplayOptions{
		Notes:  n,
		SetNow: func(t time.Time) { now = t; seen = append(seen, t) },
	}, sessions)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, r := range out {
		order = append(order, r.Session)
	}
	if !reflect.DeepEqual(order, []string{"s1", "s2", "s3"}) {
		t.Errorf("replay order = %v", order)
	}
	if len(out[0].Pack.Hot) != 0 || !reflect.DeepEqual(out[0].Pack.Warm, []string{id}) {
		t.Errorf("s1 pack hot %v warm %v, want the note warm", out[0].Pack.Hot, out[0].Pack.Warm)
	}
	if !reflect.DeepEqual(out[2].Pack.Hot, []string{id}) {
		t.Errorf("s3 pack hot = %v, want the note promoted by three gets", out[2].Pack.Hot)
	}
	wantTimes := []time.Time{
		mnSplit.Add(day), mnSplit.Add(day + time.Minute), mnSplit.Add(day + 2*time.Minute),
		mnSplit.Add(2 * day), mnSplit.Add(2*day + time.Minute),
		mnSplit.Add(3 * day),
	}
	if !reflect.DeepEqual(seen, wantTimes) {
		t.Errorf("SetNow calls = %v\nwant %v", seen, wantTimes)
	}

	inj := InjectedFrom([]Replayed{
		{Session: "x", Pack: contextstore.PackResult{Hot: []string{"h1"}, Matches: []string{"m1", "m2"}}},
		{Session: "y", Pack: contextstore.PackResult{Hot: []string{"h1"}}},
	})
	want := []Injected{{"h1", "x", "hot"}, {"m1", "x", "match"}, {"m2", "x", "match"}, {"h1", "y", "hot"}}
	if !reflect.DeepEqual(inj, want) {
		t.Errorf("InjectedFrom = %v", inj)
	}
}

func TestHarmSample(t *testing.T) {
	var in []Injected
	for i := 0; i < 30; i++ {
		id := string(rune('a'+i%26)) + string(rune('A'+i/26))
		in = append(in, Injected{NoteID: id, Session: "s", Kind: "hot"})
		in = append(in, Injected{NoteID: id, Session: "t", Kind: "match"}) // duplicate id
	}
	a := HarmSample(in, 20, 7)
	b := HarmSample(in, 20, 7)
	if len(a) != 20 || !reflect.DeepEqual(a, b) {
		t.Fatalf("sample len %d, same seed equal %v", len(a), reflect.DeepEqual(a, b))
	}
	seen := map[string]bool{}
	for _, x := range a {
		if seen[x.NoteID] {
			t.Errorf("duplicate %s", x.NoteID)
		}
		seen[x.NoteID] = true
		if x.Session != "s" {
			t.Errorf("%s: kept a later occurrence", x.NoteID)
		}
	}
	if c := HarmSample(in, 20, 8); reflect.DeepEqual(a, c) {
		t.Error("another seed gave the same sample")
	}
	small := []Injected{{"z", "s", "hot"}, {"y", "s", "match"}, {"z", "t", "hot"}}
	if got := HarmSample(small, 20, 1); !reflect.DeepEqual(got, []Injected{{"z", "s", "hot"}, {"y", "s", "match"}}) {
		t.Errorf("small sample = %v", got)
	}
}

func TestJudge(t *testing.T) {
	got, err := ParseScores("thinking [9]\nfinal: [0, 3, 2]\n", 3)
	if err != nil || !reflect.DeepEqual(got, []int{0, 3, 2}) {
		t.Errorf("ParseScores = %v, %v", got, err)
	}
	for _, bad := range []string{"[1, 2]", "[1, 2, 4]", "no array", "[1, -1, 2]"} {
		if _, err := ParseScores(bad, 3); err == nil {
			t.Errorf("ParseScores(%q) accepted", bad)
		}
	}
	cases := []struct {
		mean, harm float64
		notes      int
		want       Decision
	}{
		{0.30, 0.05, 49, DecisionNotMeasured},
		{0.30, 0.05, 50, DecisionGo},
		{0.22, 0.10, 50, DecisionGo},
		{0.21, 0.10, 80, DecisionGoRerun},
		{0.15, 0.00, 80, DecisionGoRerun},
		{0.149, 0.00, 80, DecisionInjectionOff},
		{0.40, 0.11, 80, DecisionInjectionOff},
	}
	for _, c := range cases {
		if got := Decide(c.mean, c.harm, c.notes); got != c.want {
			t.Errorf("Decide(%v, %v, %d) = %s, want %s", c.mean, c.harm, c.notes, got, c.want)
		}
	}
	if DecisionGo != "go" || DecisionGoRerun != "go_rerun" || DecisionInjectionOff != "injection_off" || DecisionNotMeasured != "not_measured" {
		t.Error("decision names differ from the spec")
	}
}
