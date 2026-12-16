//go:build acceptance_fs2

// Acceptance tests for feed-stats P2 (docs/specs/feed-stats.md §3, §4.2, §5). Do not edit: the piece's child must make them pass.

package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedpush"
	"github.com/bouwerp/aiman/internal/infra/sqlite"
	"github.com/bouwerp/aiman/internal/todo"
	"github.com/bouwerp/aiman/internal/transcript"
)

const fs2FeedText = "[aiman] feed: PROJ-12 In Progress → Blocked. Details: aiman feed show 912."

// A feed note is its own record at once, typed alone, and its delivery is
// reported by id.
func TestPushNoteIDOwnRow(t *testing.T) {
	store := &fakeSteerStore{}
	target := &fakeSteerTarget{ready: true, submitAt: time.Now()}
	s := newSteerer(store, target, nil, testSteerWindow)

	s.Enqueue(SteerNote{SessionID: "s1", Author: domain.AuthorUser, Text: "first"})
	id, err := s.EnqueueFeed(SteerNote{SessionID: "s1", Author: domain.AuthorAiman, Text: fs2FeedText})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("EnqueueFeed returned no id")
	}
	var rec *domain.SteerRecord
	for _, r := range store.records() {
		if r.ID == id {
			rec = &r
		}
	}
	if rec == nil || rec.Kind != domain.SteerKindFeed || rec.Text != fs2FeedText || rec.Author != domain.AuthorAiman {
		t.Fatalf("stored at once = %+v, want the feed note as its own row", rec)
	}
	s.Enqueue(SteerNote{SessionID: "s1", Author: domain.AuthorUser, Text: "second"})

	runSteerer(t, s)
	eventually(t, 3*time.Second, func() bool {
		s.Kick("s1")
		return s.Status("s1").Queued == 0
	})
	var alone int
	for _, d := range target.deliveries() {
		if d == fs2FeedText {
			alone++
		} else if strings.Contains(d, fs2FeedText) {
			t.Errorf("feed note joined with other text: %q", d)
		}
	}
	if alone != 1 {
		t.Errorf("deliveries = %q, want the feed note typed alone once", target.deliveries())
	}
	if _, ok := s.Delivered(id); !ok {
		t.Error("Delivered(id) does not report the feed note")
	}

	for _, bad := range []SteerNote{
		{SessionID: "s1", Author: domain.AuthorUser, Text: "x"},
		{SessionID: "s1", Author: domain.AuthorAiman, Text: "  "},
		{Author: domain.AuthorAiman, Text: "x"},
	} {
		if _, err := s.EnqueueFeed(bad); err == nil {
			t.Errorf("EnqueueFeed(%+v) accepted", bad)
		}
	}
}

// steer.claim never leases a feed note.
func TestPushNoteIDClaimSkipsFeed(t *testing.T) {
	store := &fakeSteerStore{}
	s := newSteerer(store, &fakeSteerTarget{}, nil, testSteerWindow)
	feedID, err := s.EnqueueFeed(SteerNote{SessionID: "s1", Author: domain.AuthorAiman, Text: fs2FeedText})
	if err != nil {
		t.Fatal(err)
	}
	s.Enqueue(SteerNote{SessionID: "s1", Author: domain.AuthorUser, Text: "plain"})
	runSteerer(t, s)
	waitQueued(t, s, "s1", 2)
	c := s.Claim("s1", SteerClaimRequest{Vendor: "claude", Event: "PostToolUse"})
	if slices.Contains(c.IDs, feedID) || strings.Contains(c.Text, fs2FeedText) {
		t.Errorf("claim = %+v, leased the feed note", c)
	}
	if len(c.IDs) != 1 {
		t.Errorf("claim ids = %v, want the plain note", c.IDs)
	}
}

type fs2Rows interface {
	ListSessionEvents(ctx context.Context, sessionID string, since int64, limit int) ([]domain.SessionEvent, error)
}

func fs2Payloads(t *testing.T, srv *Server, session, kind string) []map[string]any {
	t.Helper()
	rows, err := srv.repo.(fs2Rows).ListSessionEvents(context.Background(), session, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, r := range rows {
		if string(r.Kind) != kind {
			continue
		}
		var p map[string]any
		if err := json.Unmarshal(r.Payload, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// The push loop sends through EnqueueFeed and records the note's id with
// its subscriptions, rules, topics and facts.
func TestPushNoteIDRecordsLedger(t *testing.T) {
	repo := fs2Repo(t)
	srv := New(nil, repo, nil, nil, nil, nil, "test")
	srv.EnableTodos(todo.NewFiles(t.TempDir()), repo)
	ctx := context.Background()
	s := todoSession("s1")
	s.IssueKey = "PROJ-12"
	if err := repo.Save(ctx, &s); err != nil {
		t.Fatal(err)
	}
	p := srv.FeedPusher(filepath.Join(t.TempDir(), "push.json"), 0)
	ev := domain.FeedEvent{ID: 912, Sub: "jira/wave", Kind: "issue.status", Title: "PROJ-12 In Progress → Blocked",
		Entities: []domain.FeedEntity{{Kind: domain.FeedEntityIssue, Value: "PROJ-12"}}}
	hits := feedpush.Match([]domain.FeedEvent{ev}, []feedpush.Target{{SessionID: "s1", IssueKey: "PROJ-12"}}, func(string) bool { return true })
	if n, err := p.Step(ctx, hits); err != nil || n != 1 {
		t.Fatalf("Step = %d, %v", n, err)
	}

	steerRecs, err := repo.ListUndeliveredSteerNotes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var noteID int64
	for _, r := range steerRecs {
		if r.SessionID == "s1" && r.Kind == domain.SteerKindFeed {
			noteID = r.ID
		}
	}
	if noteID == 0 {
		t.Fatalf("no feed steer note stored: %+v", steerRecs)
	}

	rows := fs2Payloads(t, srv, "s1", "feed.pushed")
	if len(rows) != 1 {
		t.Fatalf("feed.pushed rows = %v", rows)
	}
	r := rows[0]
	if r["note"] != float64(noteID) || r["count"] != float64(1) || !fs2Has(r["subs"], "jira/wave") || !fs2Has(r["rules"], "issue.status") || !fs2Has(r["topics"], "issue:PROJ-12") {
		t.Errorf("feed.pushed = %v, want note %d with subs, rules and topics", r, noteID)
	}
	if strings.Contains(mustJSON(t, r), "Blocked") {
		t.Errorf("feed.pushed holds note text: %v", r)
	}

	pend, err := repo.PendingFeedPushNotes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pend) != 1 || pend[0].Note != noteID || pend[0].SessionID != "s1" || !slices.Equal(pend[0].Events, []int64{912}) ||
		!slices.Contains(pend[0].Facts, "912") || !slices.Contains(pend[0].Facts, "Blocked") || pend[0].PushedAt.IsZero() {
		t.Errorf("push note = %+v", pend)
	}
}

func fs2Has(v any, want string) bool {
	list, _ := v.([]any)
	for _, x := range list {
		if x == want {
			return true
		}
	}
	return false
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type fs2Rig struct {
	srv  *Server
	repo *sqlite.Repository
	tr   *fakeTranscripts
	now  time.Time
}

func newFS2Rig(t *testing.T) *fs2Rig {
	t.Helper()
	repo := fs2Repo(t)
	srv := New(nil, repo, nil, nil, nil, nil, "test")
	tr := &fakeTranscripts{}
	srv.SetTranscripts(tr)
	return &fs2Rig{srv: srv, repo: repo, tr: tr, now: time.Now().UTC().Truncate(time.Millisecond)}
}

func (r *fs2Rig) session(t *testing.T, s domain.Session) {
	t.Helper()
	if err := r.repo.Save(context.Background(), &s); err != nil {
		t.Fatal(err)
	}
}

// note stores a feed steer note for session and its push note; delivered
// zero leaves it queued.
func (r *fs2Rig) note(t *testing.T, session string, delivered time.Time) int64 {
	t.Helper()
	ctx := context.Background()
	rec := domain.SteerRecord{SessionID: session, Author: domain.AuthorAiman, Kind: domain.SteerKindFeed, Text: fs2FeedText, CreatedAt: r.now.Add(-time.Hour)}
	if err := r.repo.AddSteerNote(ctx, &rec); err != nil {
		t.Fatal(err)
	}
	if !delivered.IsZero() {
		if err := r.repo.MarkSteerNotesDelivered(ctx, []int64{rec.ID}, delivered); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.repo.AddFeedPushNote(ctx, domain.FeedPushNote{Note: rec.ID, SessionID: session, PushedAt: r.now.Add(-time.Hour),
		Events: []int64{912}, Subs: []string{"jira/wave"}, Rules: []string{"issue.status"}, Facts: []string{"912", "Blocked"}}); err != nil {
		t.Fatal(err)
	}
	return rec.ID
}

func (r *fs2Rig) items(session string, items ...transcript.Item) {
	r.tr.add(session, "", &fakeReader{page: transcript.Page{Type: transcript.PageType, Session: session, Source: transcript.SourceTranscript, Items: items}})
}

func fs2Tool(at time.Time, name, input string) transcript.Item {
	return transcript.Item{ID: name + at.String(), Kind: transcript.KindToolCall, At: at, ToolCall: &transcript.ToolCall{Name: name, Input: input}}
}

func fs2Say(at time.Time, text string) transcript.Item {
	return transcript.Item{ID: "a" + at.String(), Kind: transcript.KindAssistant, At: at, Text: text}
}

func TestPushOutcomePass(t *testing.T) {
	r := newFS2Rig(t)
	ctx := context.Background()
	now := r.now
	for _, id := range []string{"s-open", "s-pane", "s-wait", "s-queued", "s-idle"} {
		r.session(t, todoSession(id))
	}
	ended := todoSession("s-ended")
	ended.AgentEnded = true
	r.session(t, ended)
	idle := todoSession("s-idle")
	idle.HookState, idle.HookStateAt = domain.AgentStateIdle, now.Add(-9*time.Minute)
	r.session(t, idle)

	open := r.note(t, "s-open", now.Add(-20*time.Minute))
	r.items("s-open",
		fs2Say(now.Add(-19*time.Minute), "SECRET reasoning about Blocked"),
		fs2Tool(now.Add(-18*time.Minute), "Bash", `{"command":"aiman feed show 912"}`))
	pane := r.note(t, "s-pane", now.Add(-20*time.Minute))
	wait := r.note(t, "s-wait", now.Add(-2*time.Minute))
	r.items("s-wait")
	queued := r.note(t, "s-queued", time.Time{})
	gone := r.note(t, "s-gone", time.Time{})
	endedNote := r.note(t, "s-ended", time.Time{})
	idleNote := r.note(t, "s-idle", now.Add(-10*time.Minute))
	r.items("s-idle", fs2Say(now.Add(-9*time.Minute-30*time.Second), "The ticket is blocked, so I stop."))

	if err := r.srv.FeedOutcomePass(ctx, now); err != nil {
		t.Fatal(err)
	}
	all, err := r.repo.ListFeedPushNotes(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]domain.FeedPushNote{}
	for _, n := range all {
		got[n.Note] = n
	}
	want := map[int64][2]string{
		open:      {"opened", "Bash"},
		pane:      {"unknown", "pane"},
		wait:      {"", ""},
		queued:    {"", ""},
		gone:      {"undelivered", ""},
		endedNote: {"undelivered", ""},
		idleNote:  {"referenced", "Blocked"},
	}
	for id, w := range want {
		if n := got[id]; n.Outcome != w[0] || n.Evidence != w[1] {
			t.Errorf("note %d (%s) = %q/%q, want %q/%q", id, n.SessionID, n.Outcome, n.Evidence, w[0], w[1])
		}
	}

	rows := fs2Payloads(t, r.srv, "s-open", "feed.push_outcome")
	if len(rows) != 1 || rows[0]["note"] != float64(open) || rows[0]["outcome"] != "opened" || rows[0]["evidence"] != "Bash" {
		t.Errorf("s-open feed.push_outcome = %v", rows)
	}
	if strings.Contains(mustJSON(t, rows), "SECRET") {
		t.Errorf("outcome row holds transcript text: %v", rows)
	}
	if rows := fs2Payloads(t, r.srv, "s-wait", "feed.push_outcome"); len(rows) != 0 {
		t.Errorf("s-wait decided early: %v", rows)
	}

	// A second pass records nothing twice.
	if err := r.srv.FeedOutcomePass(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if rows := fs2Payloads(t, r.srv, "s-open", "feed.push_outcome"); len(rows) != 1 {
		t.Errorf("second pass added rows: %v", rows)
	}
	// The open window closes at 15 minutes.
	if err := r.srv.FeedOutcomePass(ctx, now.Add(14*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if rows := fs2Payloads(t, r.srv, "s-wait", "feed.push_outcome"); len(rows) != 1 || rows[0]["outcome"] != "ignored" {
		t.Errorf("s-wait after the window = %v, want ignored", rows)
	}
}

func TestIntelReadPass(t *testing.T) {
	r := newFS2Rig(t)
	ctx := context.Background()
	now := r.now
	wd := t.TempDir()
	file := filepath.Join(wd, ".aiman_intel.md")
	if err := os.WriteFile(file, []byte("# intel\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v1 := now.Add(-30 * time.Minute)
	if err := os.Chtimes(file, v1, v1); err != nil {
		t.Fatal(err)
	}
	s := todoSession("s-intel")
	s.WorkingDirectory = wd
	r.session(t, s)
	plain := todoSession("s-none")
	plain.WorkingDirectory = t.TempDir()
	r.session(t, plain)
	r.items("s-none", fs2Tool(now.Add(-5*time.Minute), "Bash", "cat .aiman_intel.md"))

	reads := []transcript.Item{
		fs2Tool(now.Add(-20*time.Minute), "Read", `{"file_path":"`+file+`"}`),
		fs2Tool(now.Add(-10*time.Minute), "Bash", "cat .aiman_intel.md"),
		{ID: "u", Kind: transcript.KindUser, At: now.Add(-9 * time.Minute), Text: "read .aiman_intel.md"},
	}
	r.items("s-intel", reads...)
	for range 2 {
		if err := r.srv.FeedOutcomePass(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	rows := fs2Payloads(t, r.srv, "s-intel", "feed.intel_read")
	if len(rows) != 1 || rows[0]["file"] != file || rows[0]["version"] != v1.UTC().Format(time.RFC3339Nano) || rows[0]["tool"] != "Read" {
		t.Fatalf("feed.intel_read = %v, want one row for version 1 by Read", rows)
	}
	if rows := fs2Payloads(t, r.srv, "s-none", "feed.intel_read"); len(rows) != 0 {
		t.Errorf("a session with no intel file counted a read: %v", rows)
	}

	// A new version counts once more, and only for reads after it.
	v2 := now.Add(-3 * time.Minute)
	if err := os.Chtimes(file, v2, v2); err != nil {
		t.Fatal(err)
	}
	r.items("s-intel", append(reads, fs2Tool(now.Add(-time.Minute), "Read", `{"file_path":"`+file+`"}`))...)
	if err := r.srv.FeedOutcomePass(ctx, now); err != nil {
		t.Fatal(err)
	}
	rows = fs2Payloads(t, r.srv, "s-intel", "feed.intel_read")
	if len(rows) != 2 || rows[1]["version"] != v2.UTC().Format(time.RFC3339Nano) {
		t.Errorf("after version 2 = %v", rows)
	}

	// A restarted serve does not count the version again.
	srv2 := New(nil, r.repo, nil, nil, nil, nil, "test")
	srv2.SetTranscripts(r.tr)
	if err := srv2.FeedOutcomePass(ctx, now); err != nil {
		t.Fatal(err)
	}
	if rows := fs2Payloads(t, r.srv, "s-intel", "feed.intel_read"); len(rows) != 2 {
		t.Errorf("after a restart = %v, want still two", rows)
	}
}

func fs2Repo(t *testing.T) *sqlite.Repository {
	t.Helper()
	repo, err := sqlite.NewRepository(filepath.Join(shortTempDir(t), "aiman.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	return repo
}
