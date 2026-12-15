package server

// Acceptance tests for quiet-info piece Q2 (docs/specs/quiet-info.md rules
// 10 to 18). Do not edit these in the child session.
//
// Contract assumed:
//
//	SteerNote.Quiet bool // a text note the caller marks quiet
//
// flush writes at most three records per window: quiet text, to-do, wake
// text. A quiet text record is held like a quiet to-do record while the
// session has a claim path. Peer notes are never quiet. The feed push note is
// quiet. The landed note is quiet only while another visible child of the
// parent has the stored verdict working.
//
// Reuses the todo-steer harness (quietSteerer, claimPathServer,
// stillNoDelivery, recordsFor) and the land rig (newLandRig).

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/coordinator"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/todo"
)

func quietNote(id, text string) SteerNote {
	return SteerNote{SessionID: id, Author: domain.AuthorAiman, Text: text, Quiet: true}
}

func wakeNote(id, text string) SteerNote {
	return SteerNote{SessionID: id, Author: domain.AuthorAiman, Text: text}
}

// A quiet text alone for a Claude session is stored quiet, held, keeps the
// flag, and a claim takes it.
func TestSteerQuietTextHeldForClaude(t *testing.T) {
	srv := claimPathServer(t, "qt1", "claude")
	r := quietSteerer(t, srv.hasClaimPath)
	srv.steer = r.s

	const text = "[aiman] feed: PROJ-1 moved to Done."
	r.s.Enqueue(quietNote("qt1", text))
	waitQueued(t, r.s, "qt1", 1)

	recs := recordsFor(r.store, "qt1")
	if len(recs) != 1 || !recs[0].Quiet || recs[0].Text != text {
		t.Fatalf("records = %+v, want one quiet text record", recs)
	}
	stillNoDelivery(t, r)
	if !r.hasFlag("qt1") {
		t.Fatal("pending flag missing while a quiet text waits")
	}

	c := r.s.Claim("qt1", SteerClaimRequest{Vendor: "claude", Event: "UserPromptSubmit"})
	if c.Lease == "" || len(c.IDs) != 1 || c.IDs[0] != recs[0].ID || !strings.Contains(c.Text, text) {
		t.Fatalf("claim = %+v, want the quiet text", c)
	}
	if !r.s.Ack(c.Lease) {
		t.Fatal("ack refused")
	}
	if st := r.s.Status("qt1"); st.Queued != 0 {
		t.Fatalf("queued %d after the ack, want 0", st.Queued)
	}
}

// With no claim path (Grok) the quiet text is typed.
func TestSteerQuietTextTypedForGrok(t *testing.T) {
	srv := claimPathServer(t, "qt2", "grok")
	r := quietSteerer(t, srv.hasClaimPath)
	srv.steer = r.s

	const text = "[aiman] feed: PROJ-2 assigned to you."
	r.s.Enqueue(quietNote("qt2", text))
	eventually(t, 2*time.Second, func() bool { return len(r.target.deliveries()) == 1 })
	if got := r.target.deliveries()[0]; got != text {
		t.Fatalf("typed %q, want %q", got, text)
	}
	if recs := recordsFor(r.store, "qt2"); len(recs) != 1 || !recs[0].Quiet {
		t.Fatalf("records = %+v, want the text still stored quiet", recs)
	}
}

// A quiet text and a wake text of one window are typed in one batch, quiet
// text first, whatever order they arrived in.
func TestSteerQuietTextRidesWakeText(t *testing.T) {
	r := quietSteerer(t, claimAlways)
	r.s.Enqueue(wakeNote("qt3", "please rebase"))
	r.s.Enqueue(quietNote("qt3", "[aiman] child api landed on feat at abc1234. Run git pull --ff-only."))
	eventually(t, 2*time.Second, func() bool { return len(r.target.deliveries()) == 1 })

	recs := recordsFor(r.store, "qt3")
	if len(recs) != 2 || !recs[0].Quiet || recs[1].Quiet {
		t.Fatalf("records = %+v, want [quiet text, wake text]", recs)
	}
	if recs[1].Text != "please rebase" {
		t.Fatalf("wake record %q, want the wake text", recs[1].Text)
	}
	if got, want := r.target.deliveries()[0], recs[0].Text+"\n\n"+recs[1].Text; got != want {
		t.Fatalf("typed %q, want %q", got, want)
	}
	eventually(t, 2*time.Second, func() bool { return r.s.Status("qt3").Queued == 0 })
	if n := len(r.target.deliveries()); n != 1 {
		t.Fatalf("typed %d times, want one batch", n)
	}
}

// A quiet text and a waking to-do change of one window are both typed.
func TestSteerQuietTextRidesWakeTodo(t *testing.T) {
	r := quietSteerer(t, claimAlways)
	r.s.Enqueue(quietNote("qt4", "[aiman] feed: build green."))
	r.s.EnqueueTodo("qt4", domain.AuthorUser, []todo.Op{opAdd})
	eventually(t, 2*time.Second, func() bool { return len(r.target.deliveries()) == 1 })

	recs := recordsFor(r.store, "qt4")
	if len(recs) != 2 || !recs[0].Quiet || recs[1].Quiet {
		t.Fatalf("records = %+v, want [quiet text, wake to-do]", recs)
	}
	if got, want := r.target.deliveries()[0], recs[0].Text+"\n\n"+recs[1].Text; got != want {
		t.Fatalf("typed %q, want %q", got, want)
	}
	eventually(t, 2*time.Second, func() bool { return r.s.Status("qt4").Queued == 0 })
}

// A quiet text and a quiet to-do change of one window are both held.
func TestSteerQuietTextAndQuietTodoHeld(t *testing.T) {
	r := quietSteerer(t, claimAlways)
	r.s.Enqueue(quietNote("qt5", "[aiman] feed: build green."))
	r.s.EnqueueTodo("qt5", domain.AuthorUser, []todo.Op{opDone})
	waitQueued(t, r.s, "qt5", 2)

	recs := recordsFor(r.store, "qt5")
	if len(recs) != 2 || !recs[0].Quiet || !recs[1].Quiet {
		t.Fatalf("records = %+v, want two quiet records", recs)
	}
	stillNoDelivery(t, r)
	if !r.hasFlag("qt5") {
		t.Fatal("pending flag missing while quiet notes wait")
	}
}

// One flush writes at most three records: quiet text, to-do, wake text.
// Texts of one kind are joined in one record.
func TestSteerFlushRecordOrder(t *testing.T) {
	r := quietSteerer(t, claimAlways)
	r.s.Enqueue(wakeNote("qt6", "wake one"))
	r.s.Enqueue(quietNote("qt6", "quiet one"))
	r.s.EnqueueTodo("qt6", domain.AuthorUser, []todo.Op{opAdd})
	r.s.Enqueue(wakeNote("qt6", "wake two"))
	r.s.Enqueue(quietNote("qt6", "quiet two"))
	eventually(t, 2*time.Second, func() bool { return len(r.target.deliveries()) == 1 })

	recs := recordsFor(r.store, "qt6")
	if len(recs) != 3 {
		t.Fatalf("records = %+v, want three", recs)
	}
	if recs[0].Text != "quiet one\n\nquiet two" || !recs[0].Quiet {
		t.Fatalf("first record %+v, want the joined quiet texts", recs[0])
	}
	if !strings.Contains(recs[1].Text, "ship it") || recs[1].Quiet {
		t.Fatalf("second record %+v, want the waking to-do note", recs[1])
	}
	if recs[2].Text != "wake one\n\nwake two" || recs[2].Quiet {
		t.Fatalf("third record %+v, want the joined wake texts", recs[2])
	}
	want := recs[0].Text + "\n\n" + recs[1].Text + "\n\n" + recs[2].Text
	if got := r.target.deliveries()[0]; got != want {
		t.Fatalf("typed %q, want %q", got, want)
	}
}

// A peer note is never quiet, even when the sender's note says so.
func TestSteerPeerIgnoresQuiet(t *testing.T) {
	r := quietSteerer(t, claimAlways)
	const peer = "[peer session p1 other] look at the API"
	if _, err := r.s.EnqueuePeer(SteerNote{SessionID: "qt7", Author: domain.AuthorPeer, From: "p1", Text: peer, Quiet: true}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Second, func() bool { return len(r.target.deliveries()) == 1 })
	if got := r.target.deliveries()[0]; got != peer {
		t.Fatalf("typed %q, want the peer note", got)
	}
	if recs := recordsFor(r.store, "qt7"); len(recs) != 1 || recs[0].Quiet {
		t.Fatalf("records = %+v, want one wake peer record", recs)
	}
}

// The feed push note is stored quiet.
func TestFeedPushNoteIsQuiet(t *testing.T) {
	srv, _, notes := todoServer(t, todoSession("fp1"))
	p := srv.FeedPusher(filepath.Join(t.TempDir(), "push.json"), 0)
	const text = "[aiman] feed: PROJ-1 moved to Done. Details: aiman feed show 912."
	if err := p.Send(context.Background(), "fp1", text); err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*time.Second, func() bool { return len(recordsFor(notes, "fp1")) == 1 })
	recs := recordsFor(notes, "fp1")
	if recs[0].Text != text || !recs[0].Quiet {
		t.Fatalf("records = %+v, want the feed note stored quiet", recs)
	}
}

// --- landed note ---

// landedRecord lands c on p and returns the stored landed note to p.
func landedRecord(t *testing.T, r landRig) domain.SteerRecord {
	t.Helper()
	var res struct {
		Type string `json:"type"`
	}
	rpcOK(t, r.srv, "c", "session.land", map[string]any{}, &res)
	if res.Type != "landed" {
		t.Fatalf("land result %+v", res)
	}
	r.steeredWith(t, "[aiman] child api landed on feat at ")
	for _, n := range r.notes.records() {
		if n.SessionID == "p" && strings.Contains(n.Text, "[aiman] child api landed on feat at ") {
			return n
		}
	}
	t.Fatal("no landed note")
	return domain.SteerRecord{}
}

// The landed note is quiet only while another visible child of the parent
// has the stored verdict working. The landing child, hidden children,
// children of other parents and children with no verdict do not count.
func TestLandedNoteQuietOnlyWithWorkingSibling(t *testing.T) {
	type sib struct {
		id, parent string
		role       domain.SessionRole
		verdict    coordinator.Verdict // empty: no stored verdict
	}
	cases := []struct {
		name      string
		sibs      []sib
		wantQuiet bool
	}{
		{"working sibling", []sib{{"s2", "p", "", coordinator.VerdictWorking}}, true},
		{"working beside blocked", []sib{{"s2", "p", "", coordinator.VerdictBlocked}, {"s3", "p", "", coordinator.VerdictWorking}}, true},
		{"no siblings", nil, false},
		{"blocked sibling", []sib{{"s2", "p", "", coordinator.VerdictBlocked}}, false},
		{"stalled sibling", []sib{{"s2", "p", "", coordinator.VerdictStalled}}, false},
		{"finished? sibling", []sib{{"s2", "p", "", coordinator.VerdictFinishedGuess}}, false},
		{"sibling with no verdict", []sib{{"s2", "p", "", ""}}, false},
		{"hidden working child", []sib{{"s2", "p", domain.SessionRoleConsult, coordinator.VerdictWorking}}, false},
		{"working child of another parent", []sib{{"q", "", "", ""}, {"s2", "q", "", coordinator.VerdictWorking}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newLandRig(t)
			ctx := context.Background()
			// The landing child itself is working; it never counts.
			verdicts := map[string]coordinator.ChildVerdict{"c": {Verdict: coordinator.VerdictWorking}}
			for _, s := range c.sibs {
				sess := todoSession(s.id)
				sess.Name, sess.Group, sess.Status = s.id, "g", domain.SessionStatusActive
				sess.ParentID, sess.Role = s.parent, s.role
				if err := r.srv.repo.Save(ctx, &sess); err != nil {
					t.Fatal(err)
				}
				if s.verdict != "" {
					verdicts[s.id] = coordinator.ChildVerdict{Verdict: s.verdict}
				}
			}
			r.srv.SetChildVerdicts(verdicts)

			n := landedRecord(t, r)
			if n.Quiet != c.wantQuiet {
				t.Fatalf("landed note quiet = %v, want %v", n.Quiet, c.wantQuiet)
			}
		})
	}
}
