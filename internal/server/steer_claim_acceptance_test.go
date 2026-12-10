package server

// Acceptance tests for the steer-inject design (piece P1). Do not edit.
//
// Design: .aiman_design_steer.md rev 2 (Contract, Decisions 2-5, 9, 10, 14).
// The agent pulls its queued notes through a hook at each tool call:
// steer.claim leases a batch, steer.ack marks it delivered, an expired lease
// returns the notes, and a pending flag file keeps the hook free when nothing
// is queued. Typing stays the path at idle, for peer notes and for notes that
// do not fit.
//
// Contract assumed (identifiers P1 adds):
//
//	// steer.go / steer_claim.go
//	type SteerClaimRequest struct {
//		Vendor   string // claude, codex, copilot, grok, agy or text
//		Event    string // the hook event, e.g. PostToolUse
//		MaxBytes int    // cap on the vendor's whole stdout; 0 or >8000 is 8000
//	}
//	type SteerClaim struct {
//		Lease string  `json:"lease"`
//		IDs   []int64 `json:"ids"`
//		Text  string  `json:"text"`
//	}
//	func (s *steerer) Claim(sessionID string, req SteerClaimRequest) SteerClaim
//	func (s *steerer) Ack(lease string) bool   // false for an unknown or expired lease
//	func (s *steerer) expireLeases()           // run by Run's tick; returns expired leases to the queue
//	const steerLeaseTTL = 60 * time.Second     // measured on s.now (the existing clock field)
//	steerer.dir string                         // root of ~/.aiman/steer; flags at <dir>/pending/<id>; empty writes no flags
//	const steerClaimHeader = "[aiman] notes queued for you while you worked:"
//
//	// Server
//	func (s *Server) SetSteerDir(root string) // before EnableTodos; serve passes ~/.aiman/steer
//	func (s *Server) SetSteerHooks(on bool)   // from sessions.steer_hooks; on until called
//
//	// handlers_events.go
//	SessionEvent.Via string `json:"via,omitempty"` // steer: pty, hook or plugin
//
//	// RPC
//	steer.claim {session?, vendor, event, max_bytes?} -> {"type":"steer_claim","lease","ids","text"}
//	steer.ack   {lease}                               -> {"type":"steer_ack","acked":bool}
//
//	// internal/infra/config
//	SessionsConfig.SteerHooks *bool `yaml:"steer_hooks,omitempty"`
//	func (c SessionsConfig) SteerHooksOn() bool // unset is on
//
// The vendor shape for claude, codex and grok is
// {"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":text}};
// max_bytes is checked here against that shape built in the test.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/ptyruntime"
	"github.com/bouwerp/aiman/internal/todo"
)

const scHeader = "[aiman] notes queued for you while you worked:"

// scClock is a settable clock for the steerer's now field.
type scClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *scClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *scClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type scRig struct {
	s      *steerer
	store  *fakeSteerStore
	target *fakeSteerTarget
	events *eventLog
	clock  *scClock
	dir    string
}

// scSteerer is a steerer with a settable clock and a flag directory. It does
// not run the loop: tests drive deliverAll and expireLeases themselves.
func scSteerer(t *testing.T, store SteerStore, target steerTarget) *scRig {
	t.Helper()
	fs, _ := store.(*fakeSteerStore)
	ft, _ := target.(*fakeSteerTarget)
	events := &eventLog{}
	s := newSteerer(store, target, events.publish, testSteerWindow)
	clock := &scClock{t: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)}
	s.now = clock.Now
	dir := filepath.Join(t.TempDir(), "steer")
	s.dir = dir
	return &scRig{s: s, store: fs, target: ft, events: events, clock: clock, dir: dir}
}

func (r *scRig) flag(id string) string { return filepath.Join(r.dir, "pending", id) }

func (r *scRig) hasFlag(id string) bool {
	_, err := os.Stat(r.flag(id))
	return err == nil
}

// scAdd stores an undelivered note directly, as a previous serve would have.
func scAdd(t *testing.T, store *fakeSteerStore, rec domain.SteerRecord) domain.SteerRecord {
	t.Helper()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Date(2026, 12, 10, 8, 59, 0, 0, time.UTC)
	}
	if err := store.AddSteerNote(context.Background(), &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func scLoad(t *testing.T, r *scRig) {
	t.Helper()
	if err := r.s.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func scClaim(r *scRig, id string) SteerClaim {
	return r.s.Claim(id, SteerClaimRequest{Vendor: "claude", Event: "PostToolUse"})
}

// claudeHookJSON is the Claude PostToolUse shape the hook prints.
func claudeHookJSON(t *testing.T, text string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PostToolUse", "additionalContext": text,
	}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func scRecord(store *fakeSteerStore, id int64) domain.SteerRecord {
	for _, r := range store.records() {
		if r.ID == id {
			return r
		}
	}
	return domain.SteerRecord{}
}

func TestSteerClaimReturnsHeaderAndNotes(t *testing.T) {
	r := scSteerer(t, &fakeSteerStore{}, &fakeSteerTarget{held: steerHeldWorking})
	a := scAdd(t, r.store, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: "please rebase on main"})
	b := scAdd(t, r.store, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorAiman, Text: "CI failed: unit tests"})
	scAdd(t, r.store, domain.SteerRecord{SessionID: "s2", Author: domain.AuthorUser, Text: "not yours"})
	scLoad(t, r)

	c := scClaim(r, "s1")
	if c.Lease == "" {
		t.Fatalf("claim without a lease: %+v", c)
	}
	if !strings.HasPrefix(c.Text, scHeader) {
		t.Fatalf("text %q does not start with %q", c.Text, scHeader)
	}
	for _, want := range []string{a.Text, b.Text} {
		if !strings.Contains(c.Text, want) {
			t.Errorf("text %q lacks note %q", c.Text, want)
		}
	}
	if strings.Contains(c.Text, "not yours") {
		t.Errorf("claim carried another session's note: %q", c.Text)
	}
	if strings.Index(c.Text, a.Text) > strings.Index(c.Text, b.Text) {
		t.Errorf("notes out of order: %q", c.Text)
	}
	ids := slices.Clone(c.IDs)
	slices.Sort(ids)
	if !slices.Equal(ids, []int64{a.ID, b.ID}) {
		t.Errorf("ids %v, want %v", c.IDs, []int64{a.ID, b.ID})
	}
}

func TestSteerClaimEmptyQueueIsEmpty(t *testing.T) {
	r := scSteerer(t, &fakeSteerStore{}, &fakeSteerTarget{})
	scLoad(t, r)
	if c := scClaim(r, "s1"); c.Text != "" || len(c.IDs) != 0 || c.Lease != "" {
		t.Fatalf("claim on an empty queue = %+v, want empty", c)
	}
}

// A leased note is invisible to a second claim and to the typed path until it
// is acked or its lease expires (Decision 3).
func TestSteerClaimLeasesNotes(t *testing.T) {
	r := scSteerer(t, &fakeSteerStore{}, &fakeSteerTarget{})
	scAdd(t, r.store, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: "leased note"})
	scLoad(t, r)

	if c := scClaim(r, "s1"); c.Text == "" {
		t.Fatal("first claim empty")
	}
	if c := scClaim(r, "s1"); c.Text != "" || len(c.IDs) != 0 {
		t.Fatalf("second claim = %+v, want empty while the lease holds", c)
	}
	r.target.setReady(true, "")
	r.s.deliverAll(context.Background())
	for _, d := range r.target.deliveries() {
		if strings.Contains(d, "leased note") {
			t.Fatalf("typed path delivered a leased note: %q", d)
		}
	}
}

func TestSteerClaimAckMarksDelivered(t *testing.T) {
	for _, c := range []struct {
		vendor, via string
	}{
		{"claude", "hook"},
		{"codex", "hook"},
		{"text", "plugin"},
	} {
		t.Run(c.vendor, func(t *testing.T) {
			r := scSteerer(t, &fakeSteerStore{}, &fakeSteerTarget{})
			rec := scAdd(t, r.store, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: "ack me"})
			scLoad(t, r)
			claim := r.s.Claim("s1", SteerClaimRequest{Vendor: c.vendor, Event: "PostToolUse"})
			if claim.Lease == "" {
				t.Fatal("no lease")
			}
			if !scRecord(r.store, rec.ID).DeliveredAt.IsZero() {
				t.Fatal("claim marked the note delivered before the ack")
			}
			if !r.s.Ack(claim.Lease) {
				t.Fatal("ack of a live lease = false")
			}
			if scRecord(r.store, rec.ID).DeliveredAt.IsZero() {
				t.Fatal("ack did not mark the note delivered in the store")
			}
			st := r.s.Status("s1")
			if st.Queued != 0 || st.LastDeliveredAt.IsZero() {
				t.Fatalf("status after ack = %+v, want empty queue and a delivery time", st)
			}
			var found bool
			for _, ev := range r.events.all() {
				if ev.Type == "steer" && ev.ID == "s1" && ev.DeliveredAt != "" {
					found = true
					if ev.Via != c.via {
						t.Errorf("steer event via %q, want %q", ev.Via, c.via)
					}
				}
			}
			if !found {
				t.Fatal("ack published no steer event with delivered_at")
			}
			if r.s.Ack(claim.Lease) {
				t.Fatal("a second ack of the same lease = true")
			}
			if r.s.Ack("no-such-lease") {
				t.Fatal("ack of an unknown lease = true")
			}
		})
	}
}

// The typed path still delivers, and says so.
func TestSteerClaimTypedDeliveryIsViaPTY(t *testing.T) {
	r := scSteerer(t, &fakeSteerStore{}, &fakeSteerTarget{ready: true})
	scAdd(t, r.store, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: "typed note"})
	scLoad(t, r)
	r.s.deliverAll(context.Background())
	if got := r.target.deliveries(); len(got) != 1 || !strings.Contains(got[0], "typed note") {
		t.Fatalf("deliveries %v, want the note typed", got)
	}
	var vias []string
	for _, ev := range r.events.all() {
		if ev.Type == "steer" && ev.DeliveredAt != "" {
			vias = append(vias, ev.Via)
		}
	}
	if len(vias) != 1 || vias[0] != "pty" {
		t.Fatalf("typed delivery events via %v, want [pty]", vias)
	}
}

func TestSteerClaimExpiredLeaseReturnsNotes(t *testing.T) {
	r := scSteerer(t, &fakeSteerStore{}, &fakeSteerTarget{})
	scAdd(t, r.store, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: "expire me"})
	scLoad(t, r)
	first := scClaim(r, "s1")
	if first.Text == "" {
		t.Fatal("first claim empty")
	}

	r.clock.Advance(steerLeaseTTL - time.Second)
	r.s.expireLeases()
	if c := scClaim(r, "s1"); c.Text != "" {
		t.Fatalf("claim before the lease expired = %+v, want empty", c)
	}

	r.clock.Advance(2 * time.Second)
	r.s.expireLeases()
	if !r.hasFlag("s1") {
		t.Error("lease expiry did not touch the pending flag again")
	}
	if r.s.Ack(first.Lease) {
		t.Fatal("ack of an expired lease = true")
	}
	again := scClaim(r, "s1")
	if !strings.Contains(again.Text, "expire me") {
		t.Fatalf("claim after expiry = %+v, want the note back", again)
	}
	if again.Lease == first.Lease {
		t.Error("the new claim reused the expired lease")
	}
}

// An expired lease's notes also go back to the typed path.
func TestSteerClaimExpiredLeaseIsTypedAtIdle(t *testing.T) {
	r := scSteerer(t, &fakeSteerStore{}, &fakeSteerTarget{})
	scAdd(t, r.store, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: "hook died"})
	scLoad(t, r)
	if c := scClaim(r, "s1"); c.Text == "" {
		t.Fatal("claim empty")
	}
	r.clock.Advance(steerLeaseTTL + time.Second)
	r.s.expireLeases()
	r.target.setReady(true, "")
	r.s.deliverAll(context.Background())
	if got := r.target.deliveries(); len(got) != 1 || !strings.Contains(got[0], "hook died") {
		t.Fatalf("deliveries %v, want the expired note typed", got)
	}
}

// Peer notes are never injected (Decision 4): they stay typed, and a queue of
// only peer notes keeps no flag.
func TestSteerClaimNeverClaimsPeerNotes(t *testing.T) {
	r := scSteerer(t, &fakeSteerStore{}, &fakeSteerTarget{})
	scLoad(t, r)
	if _, err := r.s.EnqueuePeer(SteerNote{SessionID: "s1", From: "s9", Text: "[peer session s9 s9] do X"}); err != nil {
		t.Fatal(err)
	}
	if r.hasFlag("s1") {
		t.Error("a peer note touched the pending flag")
	}
	if c := scClaim(r, "s1"); c.Text != "" || len(c.IDs) != 0 {
		t.Fatalf("claim of a peer-only queue = %+v, want empty", c)
	}

	user := scAdd(t, r.store, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: "from the operator"})
	scLoad(t, r)
	c := scClaim(r, "s1")
	if !strings.Contains(c.Text, "from the operator") || strings.Contains(c.Text, "do X") {
		t.Fatalf("claim = %q, want the operator note only", c.Text)
	}
	if !slices.Equal(c.IDs, []int64{user.ID}) {
		t.Fatalf("ids %v, want [%d]", c.IDs, user.ID)
	}
	if !r.s.Ack(c.Lease) {
		t.Fatal("ack failed")
	}
	if st := r.s.Status("s1"); st.Queued != 1 || st.Pending[0].Author != domain.AuthorPeer {
		t.Fatalf("status after ack = %+v, want the peer note still queued", st)
	}
	r.target.setReady(true, "")
	r.s.deliverAll(context.Background())
	if got := r.target.deliveries(); len(got) != 1 || !strings.Contains(got[0], "do X") {
		t.Fatalf("deliveries %v, want the peer note typed", got)
	}
}

// scMarkFailStore fails MarkSteerNotesDelivered while fail is set, so a typed
// note keeps submittedAt.
type scMarkFailStore struct {
	*fakeSteerStore
	mu   sync.Mutex
	fail bool
}

func (s *scMarkFailStore) MarkSteerNotesDelivered(ctx context.Context, ids []int64, at time.Time) error {
	s.mu.Lock()
	fail := s.fail
	s.mu.Unlock()
	if fail {
		return errors.New("disk full")
	}
	return s.fakeSteerStore.MarkSteerNotesDelivered(ctx, ids, at)
}

// A note typed but not yet marked is never sent again (Decision 5).
func TestSteerClaimSkipsSubmittedNotes(t *testing.T) {
	inner := &fakeSteerStore{}
	store := &scMarkFailStore{fakeSteerStore: inner, fail: true}
	target := &fakeSteerTarget{ready: true}
	r := scSteerer(t, store, target)
	scAdd(t, inner, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: "typed once"})
	scLoad(t, r)
	r.s.deliverAll(context.Background())
	if got := target.deliveries(); len(got) != 1 {
		t.Fatalf("deliveries %v, want one typed submit", got)
	}
	if st := r.s.Status("s1"); st.Queued != 1 {
		t.Fatalf("queued %d, want the note kept for the mark retry", st.Queued)
	}
	if c := scClaim(r, "s1"); c.Text != "" || len(c.IDs) != 0 {
		t.Fatalf("claim of a submitted note = %+v, want empty", c)
	}
}

// scBlockingTarget blocks deliverSteer until release is closed.
type scBlockingTarget struct {
	*fakeSteerTarget
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *scBlockingTarget) deliverSteer(ctx context.Context, id, text string) (time.Time, error) {
	b.once.Do(func() { close(b.entered) })
	select {
	case <-b.release:
	case <-ctx.Done():
		return time.Time{}, ctx.Err()
	}
	return b.fakeSteerTarget.deliverSteer(ctx, id, text)
}

// A claim never waits behind a typed delivery of the same session: the
// session lock is taken with TryLock and a busy lock answers empty
// (Decision 2).
func TestSteerClaimDoesNotWaitForTypedDelivery(t *testing.T) {
	inner := &fakeSteerTarget{ready: true}
	target := &scBlockingTarget{fakeSteerTarget: inner, entered: make(chan struct{}), release: make(chan struct{})}
	r := scSteerer(t, &fakeSteerStore{}, target)
	scAdd(t, r.store, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: "being typed"})
	scLoad(t, r)

	done := make(chan struct{})
	go func() {
		defer close(done)
		r.s.deliverAll(context.Background())
	}()
	select {
	case <-target.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("typed delivery did not start")
	}
	t.Cleanup(func() {
		select {
		case <-target.release:
		default:
			close(target.release)
		}
		<-done
	})

	// A second note arrives while the first is being typed.
	r.s.Enqueue(SteerNote{SessionID: "s1", Author: domain.AuthorUser, Text: "arrived meanwhile"})
	waitQueued(t, r.s, "s1", 2)
	// The flush kicked another delivery pass; keep it from typing the new
	// note once the first submit returns.
	inner.setReady(false, steerHeldWorking)

	start := time.Now()
	c := scClaim(r, "s1")
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("claim waited %v behind the typed delivery", elapsed)
	}
	if c.Text != "" || len(c.IDs) != 0 {
		t.Fatalf("claim while the session lock is held = %+v, want empty", c)
	}

	close(target.release)
	<-done
	got := scClaim(r, "s1")
	if !strings.Contains(got.Text, "arrived meanwhile") || strings.Contains(got.Text, "being typed") {
		t.Fatalf("claim after the typed delivery = %q, want only the new note", got.Text)
	}
}

func scLetters(n int, c byte) string { return strings.Repeat(string(c), n) }

// max_bytes caps the vendor's whole stdout JSON; notes are never split.
func TestSteerClaimMaxBytesCapsWholeOutput(t *testing.T) {
	r := scSteerer(t, &fakeSteerStore{}, &fakeSteerTarget{})
	var texts []string
	for i := range 5 {
		text := scLetters(300, byte('a'+i))
		texts = append(texts, text)
		scAdd(t, r.store, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: text})
	}
	scLoad(t, r)
	const maxBytes = 1000
	c := r.s.Claim("s1", SteerClaimRequest{Vendor: "claude", Event: "PostToolUse", MaxBytes: maxBytes})
	if c.Text == "" {
		t.Fatal("nothing claimed although the first note fits")
	}
	if n := len(claudeHookJSON(t, c.Text)); n > maxBytes {
		t.Fatalf("claude output %d bytes, over max_bytes %d", n, maxBytes)
	}
	var whole int
	for _, text := range texts {
		if strings.Contains(c.Text, text) {
			whole++
		} else if strings.Contains(c.Text, text[:20]) {
			t.Fatalf("note %c split across the cap: %q", text[0], c.Text)
		}
	}
	if whole != len(c.IDs) || whole == 0 || whole == len(texts) {
		t.Fatalf("claimed %d whole notes, ids %v; want some but not all", whole, c.IDs)
	}
	// Leased notes may or may not count as queued; the unclaimed ones must.
	if st := r.s.Status("s1"); st.Queued < len(texts)-whole {
		t.Fatalf("queued %d after claiming %d of %d", st.Queued, whole, len(texts))
	}
}

// A note that cannot fit in the cap stays for the typed path, and a cap over
// 8000 is clamped to 8000.
func TestSteerClaimOversizeNoteStaysQueued(t *testing.T) {
	r := scSteerer(t, &fakeSteerStore{}, &fakeSteerTarget{})
	big := scLetters(9000, 'z')
	scAdd(t, r.store, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: big})
	scAdd(t, r.store, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: "small one"})
	scLoad(t, r)

	c := r.s.Claim("s1", SteerClaimRequest{Vendor: "claude", Event: "PostToolUse", MaxBytes: 100000})
	if strings.Contains(c.Text, big[:100]) {
		t.Fatalf("an oversize note was claimed (%d bytes of text)", len(c.Text))
	}
	if n := len(claudeHookJSON(t, c.Text)); c.Text != "" && n > 8000 {
		t.Fatalf("output %d bytes, over the 8000 ceiling", n)
	}
	if c.Lease != "" && !r.s.Ack(c.Lease) {
		t.Fatal("ack failed")
	}
	var bigQueued bool
	for _, p := range r.s.Status("s1").Pending {
		if p.Text == big {
			bigQueued = true
		}
	}
	if !bigQueued {
		t.Fatal("the oversize note left the queue")
	}
	r.target.setReady(true, "")
	r.s.deliverAll(context.Background())
	var typed bool
	for _, d := range r.target.deliveries() {
		if strings.Contains(d, big) {
			typed = true
		}
	}
	if !typed {
		t.Fatal("the oversize note was not typed")
	}
}

func TestSteerClaimDefaultCapIs8000(t *testing.T) {
	r := scSteerer(t, &fakeSteerStore{}, &fakeSteerTarget{})
	for i := range 30 {
		scAdd(t, r.store, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: scLetters(500, byte('a'+i%26))})
	}
	scLoad(t, r)
	for _, maxBytes := range []int{0, 100000} {
		c := r.s.Claim("s1", SteerClaimRequest{Vendor: "claude", Event: "PostToolUse", MaxBytes: maxBytes})
		if c.Text == "" {
			t.Fatalf("max_bytes %d: nothing claimed", maxBytes)
		}
		if n := len(claudeHookJSON(t, c.Text)); n > 8000 {
			t.Fatalf("max_bytes %d: output %d bytes, over 8000", maxBytes, n)
		}
	}
}

// A claim on a forgotten session is empty, and Forget removes the flag
// (Decision 10).
func TestSteerClaimForgottenSessionIsEmpty(t *testing.T) {
	r := scSteerer(t, &fakeSteerStore{}, &fakeSteerTarget{})
	scAdd(t, r.store, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: "gone"})
	scLoad(t, r)
	if !r.hasFlag("s1") {
		t.Fatal("Load did not create the flag for a claimable queue")
	}
	r.s.Forget("s1")
	if r.hasFlag("s1") {
		t.Error("Forget left the pending flag")
	}
	if c := scClaim(r, "s1"); c.Text != "" || len(c.IDs) != 0 {
		t.Fatalf("claim after Forget = %+v, want empty", c)
	}
}

// The flag exists while the session has undelivered, unleased, non-peer
// notes: touched on flush, removed by a claim that takes the last one.
func TestSteerClaimPendingFlagFollowsTheQueue(t *testing.T) {
	r := scSteerer(t, &fakeSteerStore{}, &fakeSteerTarget{})
	scLoad(t, r)
	if r.hasFlag("s1") {
		t.Fatal("flag before any note")
	}
	r.s.Enqueue(SteerNote{SessionID: "s1", Author: domain.AuthorUser, Text: "flush me"})
	waitQueued(t, r.s, "s1", 1)
	eventually(t, 2*time.Second, func() bool { return r.hasFlag("s1") })
	if fi, err := os.Stat(r.flag("s1")); err != nil || fi.Size() != 0 {
		t.Errorf("flag = %v %v, want an empty file", fi, err)
	}

	c := scClaim(r, "s1")
	if c.Text == "" {
		t.Fatal("claim empty")
	}
	if r.hasFlag("s1") {
		t.Error("flag still set with nothing claimable")
	}
	if !r.s.Ack(c.Lease) {
		t.Fatal("ack failed")
	}
	if r.hasFlag("s1") {
		t.Error("ack brought the flag back with an empty queue")
	}
}

// Load rebuilds the flag directory from the store: it creates the flags that
// must exist and removes stale ones.
func TestSteerClaimLoadRebuildsFlagDir(t *testing.T) {
	r := scSteerer(t, &fakeSteerStore{}, &fakeSteerTarget{})
	if err := os.MkdirAll(filepath.Join(r.dir, "pending"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, stale := range []string{"ghost", "s2"} {
		if err := os.WriteFile(r.flag(stale), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	scAdd(t, r.store, domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: "restored"})
	scAdd(t, r.store, domain.SteerRecord{SessionID: "s2", Author: domain.AuthorPeer, From: "s9", Text: "[peer session s9 s9] hi"})
	scLoad(t, r)
	if !r.hasFlag("s1") {
		t.Error("Load did not create the flag for s1")
	}
	if r.hasFlag("ghost") {
		t.Error("Load kept a flag for a session with no notes")
	}
	if r.hasFlag("s2") {
		t.Error("Load kept a flag for a peer-only queue")
	}
}

// --- RPC ---

// scServer is the peer family's server (pids bound to holders) with the
// steering directory set before the steerer starts.
func scServer(t *testing.T) (*Server, *fakeSteerStore, string) {
	t.Helper()
	old := steerCoalesceWindow
	steerCoalesceWindow = testSteerWindow
	t.Cleanup(func() { steerCoalesceWindow = old })
	srv, pty, _ := ptyServer(t, scopeRow(scopeA, ""), scopeRow(scopeB, ""), scopeRow(scopeC, scopeA))
	for _, id := range []string{scopeA, scopeB, scopeC} {
		pty.Add(ptyruntime.SessionInfo{ID: id, Name: id, Dir: "/w/" + id})
	}
	pids := map[int]string{pidA: scopeA, pidB: scopeB, pidC: scopeC}
	srv.procInSession = func(pid int) bool { _, ok := pids[pid]; return ok }
	srv.sessionOfPID = func(pid int) (string, bool) { id, ok := pids[pid]; return id, ok }
	srv.target = &fakeSteerTarget{held: steerHeldWorking}
	dir := filepath.Join(t.TempDir(), "steer")
	srv.SetSteerDir(dir)
	store := &fakeSteerStore{}
	srv.EnableTodos(todo.NewFiles(t.TempDir()), store)
	return srv, store, dir
}

func scQueue(t *testing.T, srv *Server, id, text string) {
	t.Helper()
	resp := scopeCall(t, srv, "", scopeNoPID, "steer.send", map[string]any{"session": id, "text": text})
	if resp.Error != nil {
		t.Fatalf("steer.send: %+v", resp.Error)
	}
	eventually(t, 2*time.Second, func() bool { return srv.Steerer().Status(id).Queued > 0 })
}

type scClaimResult struct {
	Type  string  `json:"type"`
	Lease string  `json:"lease"`
	IDs   []int64 `json:"ids"`
	Text  string  `json:"text"`
}

func scDecode[T any](t *testing.T, resp Response) T {
	t.Helper()
	var out T
	if resp.Error != nil {
		t.Fatalf("error = %+v, want a result", resp.Error)
	}
	b, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSteerClaimRPCClaimAndAck(t *testing.T) {
	srv, store, dir := scServer(t)
	scQueue(t, srv, scopeA, "operator says rebase now")
	eventually(t, 2*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(dir, "pending", scopeA))
		return err == nil
	})

	claim := scDecode[scClaimResult](t, scopeCall(t, srv, scopeA, pidA, "steer.claim",
		map[string]any{"vendor": "claude", "event": "PostToolUse"}))
	if claim.Type != "steer_claim" || claim.Lease == "" || len(claim.IDs) != 1 {
		t.Fatalf("claim = %+v", claim)
	}
	if !strings.HasPrefix(claim.Text, scHeader) || !strings.Contains(claim.Text, "operator says rebase now") {
		t.Fatalf("claim text %q", claim.Text)
	}

	ack := scDecode[struct {
		Type  string `json:"type"`
		Acked bool   `json:"acked"`
	}](t, scopeCall(t, srv, scopeA, pidA, "steer.ack", map[string]any{"lease": claim.Lease}))
	if ack.Type != "steer_ack" || !ack.Acked {
		t.Fatalf("ack = %+v, want acked", ack)
	}
	for _, rec := range store.records() {
		if rec.SessionID == scopeA && rec.DeliveredAt.IsZero() {
			t.Fatalf("note %d not marked delivered after the ack", rec.ID)
		}
	}
	again := scDecode[struct {
		Acked bool `json:"acked"`
	}](t, scopeCall(t, srv, scopeA, pidA, "steer.ack", map[string]any{"lease": claim.Lease}))
	if again.Acked {
		t.Fatal("a second ack of the same lease answered acked:true")
	}
}

func TestSteerClaimRPCEmptyWhenNothingQueued(t *testing.T) {
	srv, _, _ := scServer(t)
	claim := scDecode[scClaimResult](t, scopeCall(t, srv, scopeA, pidA, "steer.claim",
		map[string]any{"vendor": "claude", "event": "PostToolUse"}))
	if claim.Type != "steer_claim" || claim.Text != "" || len(claim.IDs) != 0 {
		t.Fatalf("claim = %+v, want an empty steer_claim", claim)
	}
}

// Only the session itself may claim its notes (peerIdentity binds the caller
// to the holder that owns the connection).
func TestSteerClaimRPCOnlyTheSessionItself(t *testing.T) {
	srv, _, _ := scServer(t)
	scQueue(t, srv, scopeA, "for a only")
	for _, c := range []struct {
		name   string
		caller string
		pid    int
	}{
		{"operator", "", scopeNoPID},
		{"unrelated session", scopeB, pidB},
		{"child of the target", scopeC, pidC},
		{"a's name from another holder", scopeA, pidB},
	} {
		t.Run(c.name, func(t *testing.T) {
			resp := scopeCall(t, srv, c.caller, c.pid, "steer.claim",
				map[string]any{"session": scopeA, "vendor": "claude", "event": "PostToolUse"})
			if resp.Error == nil || resp.Error.Code != CodeSessionScope {
				t.Fatalf("error = %+v, want %s", resp.Error, CodeSessionScope)
			}
		})
	}
	if st := srv.Steerer().Status(scopeA); st.Queued != 1 {
		t.Fatalf("queued %d after refused claims, want 1", st.Queued)
	}
}

// sessions.steer_hooks off makes steer.claim refuse, so a leftover hook or
// plugin is a no-op (Decision 14).
func TestSteerClaimRPCRefusedWhenHooksOff(t *testing.T) {
	srv, _, _ := scServer(t)
	scQueue(t, srv, scopeA, "stay typed")
	srv.SetSteerHooks(false)
	resp := scopeCall(t, srv, scopeA, pidA, "steer.claim", map[string]any{"vendor": "claude", "event": "PostToolUse"})
	if resp.Error == nil || resp.Error.Code != CodeInvalidParams {
		t.Fatalf("error = %+v, want %s", resp.Error, CodeInvalidParams)
	}
	if st := srv.Steerer().Status(scopeA); st.Queued != 1 {
		t.Fatalf("queued %d, want the note kept", st.Queued)
	}
	srv.SetSteerHooks(true)
	claim := scDecode[scClaimResult](t, scopeCall(t, srv, scopeA, pidA, "steer.claim",
		map[string]any{"vendor": "claude", "event": "PostToolUse"}))
	if !strings.Contains(claim.Text, "stay typed") {
		t.Fatalf("claim after turning hooks on = %+v", claim)
	}
}

// The ack writes one steer.delivered ledger row with ids, via, event and
// bytes, never the note text.
func TestSteerClaimRPCAckRecordsLedger(t *testing.T) {
	srv, _, _ := scServer(t)
	const secret = "the-note-body-xyzzy"
	scQueue(t, srv, scopeA, secret)
	claim := scDecode[scClaimResult](t, scopeCall(t, srv, scopeA, pidA, "steer.claim",
		map[string]any{"vendor": "codex", "event": "PostToolUse"}))
	if claim.Lease == "" {
		t.Fatal("no lease")
	}
	if resp := scopeCall(t, srv, scopeA, pidA, "steer.ack", map[string]any{"lease": claim.Lease}); resp.Error != nil {
		t.Fatal(resp.Error)
	}
	lister, ok := srv.repo.(interface {
		ListSessionEvents(ctx context.Context, sessionID string, sinceSeq int64, limit int) ([]domain.SessionEvent, error)
	})
	if !ok {
		t.Fatal("test repo cannot list session events")
	}
	var rows []domain.SessionEvent
	eventually(t, 2*time.Second, func() bool {
		events, err := lister.ListSessionEvents(context.Background(), scopeA, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		rows = rows[:0]
		for _, ev := range events {
			if ev.Kind == domain.EventSteerDelivered {
				rows = append(rows, ev)
			}
		}
		return len(rows) > 0
	})
	if len(rows) != 1 {
		t.Fatalf("steer.delivered rows = %d, want 1", len(rows))
	}
	if strings.Contains(string(rows[0].Payload), secret) {
		t.Fatalf("ledger row carries the note text: %s", rows[0].Payload)
	}
	var p struct {
		IDs   []int64 `json:"ids"`
		Via   string  `json:"via"`
		Event string  `json:"event"`
		Bytes int     `json:"bytes"`
	}
	if err := json.Unmarshal(rows[0].Payload, &p); err != nil {
		t.Fatal(err)
	}
	if p.Via != "hook" || p.Event != "PostToolUse" || p.Bytes <= 0 || !slices.Equal(p.IDs, claim.IDs) {
		t.Fatalf("ledger payload %s, want ids %v, via hook, event PostToolUse, bytes > 0", rows[0].Payload, claim.IDs)
	}
}

func TestSteerClaimOpenAPIListsMethods(t *testing.T) {
	methods := specEnum(t, loadOpenAPI(t), "RpcRequest", "properties", "method")
	for _, m := range []string{"steer.claim", "steer.ack"} {
		if !slices.Contains(methods, m) {
			t.Errorf("api/openapi.yaml RpcRequest.method lacks %q", m)
		}
	}
}

func TestSteerClaimConfigDefaultsOn(t *testing.T) {
	if !(config.SessionsConfig{}).SteerHooksOn() {
		t.Fatal("sessions.steer_hooks unset must be on")
	}
	on, off := true, false
	if !(config.SessionsConfig{SteerHooks: &on}).SteerHooksOn() || (config.SessionsConfig{SteerHooks: &off}).SteerHooksOn() {
		t.Fatal("sessions.steer_hooks does not follow its value")
	}
}
