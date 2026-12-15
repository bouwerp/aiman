package todo

// Acceptance tests for the todo-steer design (piece P1). Do not edit.
//
// Design: .aiman_design_todo_steer.md rev 3, spec docs/specs/todo-steer.md.
// Contract assumed:
//
//	Op.From domain.TodoState // the old state of an OpState, set by Diff
//	func (c Change) Wakes() bool
//	    // true for OpAdd, OpState to active, OpState to pending from done or dropped

import (
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

func wakeList(states ...domain.TodoState) domain.TodoList {
	var l domain.TodoList
	for i, s := range states {
		id := "t" + string(rune('1'+i))
		l.Items = append(l.Items, domain.TodoItem{ID: id, Text: id, State: s})
	}
	return l
}

// stateOp is the one OpState that Diff returns for a single state change.
func stateOp(t *testing.T, from, to domain.TodoState) Op {
	t.Helper()
	ops := Diff(wakeList(from), wakeList(to))
	if len(ops) != 1 || ops[0].Kind != OpState {
		t.Fatalf("Diff %s -> %s = %+v, want one OpState", from, to, ops)
	}
	return ops[0]
}

func TestDiffSetsOpFrom(t *testing.T) {
	for _, c := range []struct{ from, to domain.TodoState }{
		{domain.TodoPending, domain.TodoActive},
		{domain.TodoActive, domain.TodoDone},
		{domain.TodoDone, domain.TodoPending},
		{domain.TodoDropped, domain.TodoPending},
		{domain.TodoActive, domain.TodoPending},
	} {
		op := stateOp(t, c.from, c.to)
		if op.From != c.from || op.State != c.to {
			t.Errorf("Diff %s -> %s: From %q State %q", c.from, c.to, op.From, op.State)
		}
	}
}

func TestChangeWakesFromDiff(t *testing.T) {
	cases := []struct {
		name     string
		from, to domain.TodoState
		want     bool
	}{
		{"pending to active", domain.TodoPending, domain.TodoActive, true},
		{"done to pending (reopen)", domain.TodoDone, domain.TodoPending, true},
		{"dropped to pending (reopen)", domain.TodoDropped, domain.TodoPending, true},
		{"done to active", domain.TodoDone, domain.TodoActive, true},
		{"active to done", domain.TodoActive, domain.TodoDone, false},
		{"pending to done", domain.TodoPending, domain.TodoDone, false},
		{"active to dropped", domain.TodoActive, domain.TodoDropped, false},
		{"active to pending", domain.TodoActive, domain.TodoPending, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ch := Change{Author: domain.AuthorUser, Ops: []Op{stateOp(t, c.from, c.to)}}
			if got := ch.Wakes(); got != c.want {
				t.Fatalf("Wakes() = %v, want %v", got, c.want)
			}
		})
	}
}

func TestChangeWakesOnAdd(t *testing.T) {
	ops := Diff(wakeList(domain.TodoPending), wakeList(domain.TodoPending, domain.TodoPending))
	if len(ops) != 1 || ops[0].Kind != OpAdd {
		t.Fatalf("Diff = %+v, want one OpAdd", ops)
	}
	if !(Change{Author: domain.AuthorUser, Ops: ops}).Wakes() {
		t.Fatal("an add does not wake")
	}
}

func TestChangeQuietKinds(t *testing.T) {
	before := wakeList(domain.TodoPending, domain.TodoPending, domain.TodoPending)

	edited := wakeList(domain.TodoPending, domain.TodoPending, domain.TodoPending)
	edited.Items[0].Text = "new text"
	moved := domain.TodoList{Items: []domain.TodoItem{before.Items[2], before.Items[0], before.Items[1]}}
	removed := domain.TodoList{Items: before.Items[:2]}
	reffed := wakeList(domain.TodoPending, domain.TodoPending, domain.TodoPending)
	reffed.Items[1].Ref = "check:unit"

	for _, c := range []struct {
		name  string
		after domain.TodoList
		kind  OpKind
	}{
		{"edit", edited, OpEdit},
		{"move", moved, OpMove},
		{"remove", removed, OpRemove},
		{"ref only", reffed, OpRef},
	} {
		t.Run(c.name, func(t *testing.T) {
			ops := Diff(before, c.after)
			if len(ops) != 1 || ops[0].Kind != c.kind {
				t.Fatalf("Diff = %+v, want one %s", ops, c.kind)
			}
			if (Change{Author: domain.AuthorUser, Ops: ops}).Wakes() {
				t.Fatalf("%s wakes, want quiet", c.name)
			}
		})
	}
}

func TestChangeOneWakingOpWakes(t *testing.T) {
	quiet := []Op{
		{Kind: OpState, ID: "t1", From: domain.TodoActive, State: domain.TodoDone},
		{Kind: OpEdit, ID: "t2", Text: "renamed"},
		{Kind: OpMove, ID: "t3", ToIndex: 0},
		{Kind: OpRemove, ID: "t4"},
		{Kind: OpRef, ID: "t5", Ref: "check:x"},
	}
	if (Change{Author: domain.AuthorUser, Ops: quiet}).Wakes() {
		t.Fatal("only quiet ops, but the change wakes")
	}
	for _, w := range []Op{
		{Kind: OpAdd, ID: "t6", Text: "new", State: domain.TodoPending},
		{Kind: OpState, ID: "t7", From: domain.TodoPending, State: domain.TodoActive},
		{Kind: OpState, ID: "t8", From: domain.TodoDone, State: domain.TodoPending},
	} {
		ops := append(append([]Op{}, quiet...), w)
		if !(Change{Author: domain.AuthorUser, Ops: ops}).Wakes() {
			t.Errorf("quiet ops plus %+v do not wake", w)
		}
	}
}

func TestChangeEmptyDoesNotWake(t *testing.T) {
	if (Change{Author: domain.AuthorUser}).Wakes() {
		t.Fatal("an empty change wakes")
	}
}
