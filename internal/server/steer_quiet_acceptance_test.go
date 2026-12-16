package server

// Acceptance tests for the todo-steer design (piece P1). Do not edit.
//
// Design: .aiman_design_todo_steer.md rev 3, spec docs/specs/todo-steer.md.
// A to-do change with no waking op is stored quiet. deliver passes over quiet
// rows while the session has a claim path, so they wait for a hook claim; a
// quiet row in front of a typed wake batch goes along. With no claim path,
// quiet rows type as before.
//
// Contract assumed:
//
//	domain.SteerRecord.Quiet bool            // steer_notes.quiet INTEGER DEFAULT 0
//	todo.Op.From domain.TodoState            // old state of an OpState
//	func (c todo.Change) Wakes() bool
//	steerTarget.hasClaimPath(id string) bool // Server: sessions.steer_hooks on and
//	                                         // agent.BaseOf(AgentName) in the prompt-claim vendors
//	func (s *Server) SetSteerHooks(on bool)  // off Kicks every session
//
// quietTarget embeds fakeSteerTarget and overrides hasClaimPath, so it works
// whether or not fakeSteerTarget gains its own hasClaimPath.

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/agenthook"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/sqlite"
	"github.com/bouwerp/aiman/internal/todo"
)

type quietTarget struct {
	*fakeSteerTarget
	mu    sync.Mutex
	claim func(id string) bool
}

func (q *quietTarget) hasClaimPath(id string) bool {
	q.mu.Lock()
	f := q.claim
	q.mu.Unlock()
	return f != nil && f(id)
}

func (q *quietTarget) setClaim(f func(string) bool) {
	q.mu.Lock()
	q.claim = f
	q.mu.Unlock()
}

func claimAlways(string) bool { return true }

type quietRig struct {
	s      *steerer
	store  *fakeSteerStore
	target *quietTarget
	dir    string
}

// quietSteerer runs a steerer over a ready target with a flag directory.
func quietSteerer(t *testing.T, claim func(string) bool) *quietRig {
	t.Helper()
	store := &fakeSteerStore{}
	ft := &fakeSteerTarget{list: domain.TodoList{Items: []domain.TodoItem{
		{ID: "t1", Text: "write tests", State: domain.TodoDone},
		{ID: "t2", Text: "ship it", State: domain.TodoPending},
	}}}
	ft.setReady(true, "")
	target := &quietTarget{fakeSteerTarget: ft, claim: claim}
	s := newSteerer(store, target, nil, testSteerWindow)
	dir := filepath.Join(t.TempDir(), "steer")
	s.dir = dir
	runSteerer(t, s)
	return &quietRig{s: s, store: store, target: target, dir: dir}
}

func (r *quietRig) hasFlag(id string) bool {
	_, err := os.Stat(filepath.Join(r.dir, "pending", id))
	return err == nil
}

var (
	opDone = todo.Op{Kind: todo.OpState, ID: "t1", From: domain.TodoActive, State: domain.TodoDone}
	opAdd  = todo.Op{Kind: todo.OpAdd, ID: "t2", Text: "ship it", State: domain.TodoPending}
)

// stillNoDelivery waits a few windows and fails if anything was typed.
func stillNoDelivery(t *testing.T, r *quietRig) {
	t.Helper()
	time.Sleep(6 * testSteerWindow)
	r.s.Kick("")
	time.Sleep(4 * testSteerWindow)
	if got := r.target.deliveries(); len(got) != 0 {
		t.Fatalf("typed %q, want nothing typed", got)
	}
}

func recordsFor(store *fakeSteerStore, id string) []domain.SteerRecord {
	var out []domain.SteerRecord
	for _, r := range store.records() {
		if r.SessionID == id {
			out = append(out, r)
		}
	}
	return out
}

// A change that only marks an item done is stored quiet and is not typed to
// an idle session with a claim path; the flag stays and a claim takes it.
func TestSteerQuietDoneIsHeldForClaim(t *testing.T) {
	r := quietSteerer(t, claimAlways)
	r.s.EnqueueTodo("q1", domain.AuthorUser, []todo.Op{opDone})
	waitQueued(t, r.s, "q1", 1)

	recs := recordsFor(r.store, "q1")
	if len(recs) != 1 || !recs[0].Quiet {
		t.Fatalf("records = %+v, want one quiet record", recs)
	}
	stillNoDelivery(t, r)
	if st := r.s.Status("q1"); st.Queued != 1 {
		t.Fatalf("queued %d, want the quiet note kept", st.Queued)
	}
	if !r.hasFlag("q1") {
		t.Fatal("pending flag removed while a quiet note waits")
	}

	c := r.s.Claim("q1", SteerClaimRequest{Vendor: "claude", Event: "UserPromptSubmit"})
	if c.Lease == "" || len(c.IDs) != 1 || c.IDs[0] != recs[0].ID {
		t.Fatalf("claim = %+v, want the quiet note", c)
	}
	if !strings.Contains(c.Text, recs[0].Text) {
		t.Fatalf("claim text %q lacks the to-do note %q", c.Text, recs[0].Text)
	}
	if !r.s.Ack(c.Lease) {
		t.Fatal("ack refused")
	}
	if st := r.s.Status("q1"); st.Queued != 0 {
		t.Fatalf("queued %d after the ack, want 0", st.Queued)
	}
}

// Every quiet kind is held; an add wakes and is typed as before.
func TestSteerQuietKindsHeldAddTyped(t *testing.T) {
	r := quietSteerer(t, claimAlways)
	r.s.EnqueueTodo("q2", domain.AuthorUser, []todo.Op{
		{Kind: todo.OpState, ID: "t1", From: domain.TodoPending, State: domain.TodoDropped},
		{Kind: todo.OpEdit, ID: "t1", Text: "renamed"},
		{Kind: todo.OpMove, ID: "t2", ToIndex: 0},
		{Kind: todo.OpState, ID: "t2", From: domain.TodoActive, State: domain.TodoPending},
	})
	waitQueued(t, r.s, "q2", 1)
	if recs := recordsFor(r.store, "q2"); len(recs) != 1 || !recs[0].Quiet {
		t.Fatalf("records = %+v, want one quiet record", recs)
	}
	stillNoDelivery(t, r)

	r.s.EnqueueTodo("q3", domain.AuthorUser, []todo.Op{opAdd})
	eventually(t, 2*time.Second, func() bool { return len(r.target.deliveries()) == 1 })
	if recs := recordsFor(r.store, "q3"); len(recs) != 1 || recs[0].Quiet {
		t.Fatalf("add records = %+v, want one wake record", recs)
	}
}

// A reopen and a move to active wake.
func TestSteerReopenAndActiveWake(t *testing.T) {
	for _, op := range []todo.Op{
		{Kind: todo.OpState, ID: "t1", From: domain.TodoDone, State: domain.TodoPending},
		{Kind: todo.OpState, ID: "t1", From: domain.TodoDropped, State: domain.TodoPending},
		{Kind: todo.OpState, ID: "t1", From: domain.TodoPending, State: domain.TodoActive},
	} {
		r := quietSteerer(t, claimAlways)
		r.s.EnqueueTodo("qw", domain.AuthorUser, []todo.Op{op})
		eventually(t, 2*time.Second, func() bool { return len(r.target.deliveries()) == 1 })
		if recs := recordsFor(r.store, "qw"); len(recs) != 1 || recs[0].Quiet {
			t.Fatalf("%+v: records = %+v, want one wake record", op, recs)
		}
	}
}

// With no claim path (an agent with no prompt-time claim) a quiet note is
// typed as today.
func TestSteerQuietTypedWithoutClaimPath(t *testing.T) {
	r := quietSteerer(t, func(string) bool { return false })
	r.s.EnqueueTodo("q4", domain.AuthorUser, []todo.Op{opDone})
	eventually(t, 2*time.Second, func() bool { return len(r.target.deliveries()) == 1 })
	if recs := recordsFor(r.store, "q4"); len(recs) != 1 || !recs[0].Quiet {
		t.Fatalf("records = %+v, want the note still stored quiet", recs)
	}
}

// hasClaimPath is read at each deliver: a session that loses its path types
// the quiet rows it holds on the next pass.
func TestSteerQuietTypedOnceClaimPathGoes(t *testing.T) {
	r := quietSteerer(t, claimAlways)
	r.s.EnqueueTodo("q5", domain.AuthorUser, []todo.Op{opDone})
	waitQueued(t, r.s, "q5", 1)
	stillNoDelivery(t, r)
	r.target.setClaim(func(string) bool { return false })
	r.s.Kick("q5")
	eventually(t, 2*time.Second, func() bool { return len(r.target.deliveries()) == 1 })
}

// A text note is never quiet. Joined with a quiet to-do note of the same
// window, the quiet row in front goes along with the typed text.
func TestSteerTextNeverQuietCarriesQuietRow(t *testing.T) {
	r := quietSteerer(t, claimAlways)
	r.s.EnqueueTodo("q6", domain.AuthorUser, []todo.Op{opDone})
	r.s.Enqueue(SteerNote{SessionID: "q6", Author: domain.AuthorUser, Text: "please rebase"})
	eventually(t, 2*time.Second, func() bool { return len(r.target.deliveries()) == 1 })

	recs := recordsFor(r.store, "q6")
	if len(recs) != 2 || !recs[0].Quiet || recs[1].Quiet {
		t.Fatalf("records = %+v, want [quiet to-do, wake text]", recs)
	}
	if got, want := r.target.deliveries()[0], recs[0].Text+"\n\n"+recs[1].Text; got != want {
		t.Fatalf("typed %q, want the quiet to-do note then the text %q", got, want)
	}
	eventually(t, 2*time.Second, func() bool { return r.s.Status("q6").Queued == 0 })
}

// A quiet row queued earlier goes along with the next typed wake batch.
func TestSteerQuietRowRidesWakeBatch(t *testing.T) {
	r := quietSteerer(t, claimAlways)
	r.s.EnqueueTodo("q7", domain.AuthorUser, []todo.Op{opDone})
	waitQueued(t, r.s, "q7", 1)
	stillNoDelivery(t, r)

	r.s.EnqueueTodo("q7", domain.AuthorUser, []todo.Op{opAdd})
	eventually(t, 2*time.Second, func() bool { return len(r.target.deliveries()) == 1 })
	recs := recordsFor(r.store, "q7")
	if len(recs) != 2 || !recs[0].Quiet || recs[1].Quiet {
		t.Fatalf("records = %+v, want [quiet, wake]", recs)
	}
	if got, want := r.target.deliveries()[0], recs[0].Text+"\n\n"+recs[1].Text; got != want {
		t.Fatalf("typed %q, want both notes in one batch %q", got, want)
	}
	eventually(t, 2*time.Second, func() bool { return r.s.Status("q7").Queued == 0 })
	if len(r.target.deliveries()) != 1 {
		t.Fatalf("typed %d times, want one batch", len(r.target.deliveries()))
	}
}

// deliver passes over quiet rows: a peer note queued behind one is typed
// alone, and the quiet row stays.
func TestSteerPeerTypedPastQuietRow(t *testing.T) {
	r := quietSteerer(t, claimAlways)
	r.s.EnqueueTodo("q8", domain.AuthorUser, []todo.Op{opDone})
	waitQueued(t, r.s, "q8", 1)
	stillNoDelivery(t, r)

	const peer = "[peer session p1 other] look at the API"
	if _, err := r.s.EnqueuePeer(SteerNote{SessionID: "q8", Author: domain.AuthorPeer, From: "p1", Text: peer}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Second, func() bool { return len(r.target.deliveries()) == 1 })
	if got := r.target.deliveries()[0]; got != peer {
		t.Fatalf("typed %q, want the peer note alone", got)
	}
	eventually(t, 2*time.Second, func() bool { return r.s.Status("q8").Queued == 1 })
	st := r.s.Status("q8")
	if len(st.Pending) != 1 || st.Pending[0].Author == domain.AuthorPeer {
		t.Fatalf("pending %+v, want the quiet to-do note left", st.Pending)
	}
}

// --- Server: hasClaimPath and SetSteerHooks ---

func claimPathServer(t *testing.T, id, agentName string) *Server {
	t.Helper()
	sess := hookedSession(id, domain.AgentStateIdle, agenthook.SourceLifecycle, time.Now())
	sess.AgentName = agentName
	return steerGateServer(t, sess)
}

func TestHasClaimPathByAgentAndHooks(t *testing.T) {
	for _, c := range []struct {
		agent string
		want  bool
	}{
		{"claude", true},
		{"grok", false},
		{"pi", false},
		{"codex", false},
		{"opencode", false},
		{"qwen", false},
		{"", false},
	} {
		t.Run(c.agent, func(t *testing.T) {
			srv := claimPathServer(t, "cp1", c.agent)
			if got := srv.hasClaimPath("cp1"); got != c.want {
				t.Fatalf("hasClaimPath(%q) = %v, want %v", c.agent, got, c.want)
			}
		})
	}
	srv := claimPathServer(t, "cp2", "claude")
	srv.SetSteerHooks(false)
	if srv.hasClaimPath("cp2") {
		t.Fatal("hasClaimPath true with steer hooks off")
	}
	srv.SetSteerHooks(true)
	if !srv.hasClaimPath("cp2") {
		t.Fatal("hasClaimPath false after steer hooks back on")
	}
	if srv.hasClaimPath("no-such-session") {
		t.Fatal("hasClaimPath true for an unknown session")
	}
}

// A quiet note held for a Claude session is typed once steer hooks go off:
// SetSteerHooks(false) Kicks delivery (the loop has an hour tick, so only a
// Kick delivers).
func TestSetSteerHooksOffTypesHeldQuietNotes(t *testing.T) {
	srv := claimPathServer(t, "cp3", "claude")
	r := quietSteerer(t, srv.hasClaimPath)
	srv.steer = r.s

	r.s.EnqueueTodo("cp3", domain.AuthorUser, []todo.Op{opDone})
	waitQueued(t, r.s, "cp3", 1)
	time.Sleep(6 * testSteerWindow)
	if got := r.target.deliveries(); len(got) != 0 {
		t.Fatalf("typed %q to a claude session with steer hooks on", got)
	}

	srv.SetSteerHooks(false)
	eventually(t, 2*time.Second, func() bool { return len(r.target.deliveries()) == 1 })
}

// The same quiet note is typed to a session whose agent has no claim path.
func TestQuietNoteTypedForGrokAndPi(t *testing.T) {
	for _, agent := range []string{"grok", "pi"} {
		t.Run(agent, func(t *testing.T) {
			srv := claimPathServer(t, "cp4", agent)
			r := quietSteerer(t, srv.hasClaimPath)
			srv.steer = r.s
			r.s.EnqueueTodo("cp4", domain.AuthorUser, []todo.Op{opDone})
			eventually(t, 2*time.Second, func() bool { return len(r.target.deliveries()) == 1 })
		})
	}
}

// --- sqlite: the quiet column ---

func TestSteerNoteQuietRoundTrip(t *testing.T) {
	repo, err := sqlite.NewRepository(filepath.Join(shortTempDir(t), "q.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	ctx := context.Background()
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)

	quiet := domain.SteerRecord{SessionID: "rq", Author: domain.AuthorUser, Text: "done t1", Quiet: true, CreatedAt: at}
	wake := domain.SteerRecord{SessionID: "rq", Author: domain.AuthorUser, Text: "added t2", CreatedAt: at}
	for _, n := range []*domain.SteerRecord{&quiet, &wake} {
		if err := repo.AddSteerNote(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	// A row written before the column existed carries no quiet value.
	if _, err := repo.DB().ExecContext(ctx,
		`INSERT INTO steer_notes (session_id, author, text, created_at) VALUES (?, ?, ?, ?)`,
		"rq", string(domain.AuthorUser), "old row", at); err != nil {
		t.Fatal(err)
	}

	recs, err := repo.ListUndeliveredSteerNotes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, r := range recs {
		got[r.Text] = r.Quiet
	}
	want := map[string]bool{"done t1": true, "added t2": false, "old row": false}
	for text, q := range want {
		v, ok := got[text]
		if !ok || v != q {
			t.Errorf("%q: quiet = %v (found %v), want %v", text, v, ok, q)
		}
	}
	if !slices.ContainsFunc(recs, func(r domain.SteerRecord) bool { return r.Text == "old row" }) {
		t.Fatal("old row not listed")
	}
}
