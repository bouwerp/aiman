package awsconsole

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// adoptResolver answers no ARN until on is set, then the managed policy.
type adoptResolver struct{ on atomic.Bool }

func (r *adoptResolver) arns(profile string) []string {
	if profile == "dev" && r.on.Load() {
		return []string{p2ConsolePolicyARN}
	}
	return nil
}

func awaitAssumes(t *testing.T, h *harness, want int) []assumeCall {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for {
		assumes, _, _, _ := h.snapshot()
		if len(assumes) >= want {
			return assumes
		}
		if time.Now().After(deadline) {
			t.Fatalf("assume-role calls = %d, want %d", len(assumes), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func checkInline(t *testing.T, what string, in AssumeRoleInput) {
	t.Helper()
	if len(in.PolicyARNs) != 0 || in.Policy == "" {
		t.Errorf("%s: PolicyARNs %v, Policy empty %v; want the inline policy", what, in.PolicyARNs, in.Policy == "")
	}
}

// A session started with no ARN mints with it in the refresh loop once the
// resolver answers it.
func TestLoopMintAdopted(t *testing.T) {
	h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
	r := &adoptResolver{}
	h.m.opts.PolicyARNs = r.arns
	l := h.start(devDelegation())
	if _, err := h.m.SubmitCode(l.ID, consoleCode); err != nil {
		t.Fatal(err)
	}
	h.awaitState(l.ID, StateDone)
	checkInline(t, "first mint", awaitAssumes(t, h, 1)[0].in)

	r.on.Store(true)
	h.clock.fire(h.clock.waitFor(t, time.Hour-RefreshBefore))
	p2CheckARNInput(t, "loop mint", awaitAssumes(t, h, 2)[1].in)
}

// A session Resume picks up mints with the ARN the resolver answers, on the
// loop and on Refresh.
func TestResumeAdopted(t *testing.T) {
	h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
	r := &adoptResolver{}
	h.m.opts.PolicyARNs = r.arns
	writeSaved(t, h)
	h.m.Resume(context.Background(), []Delegation{devDelegation()})
	if s := h.m.Sessions(); len(s) != 1 {
		t.Fatalf("Sessions = %+v, want dev resumed", s)
	}
	// writeSaved left credentials that expire in 30 minutes; the loop waits
	// for that before Refresh moves the expiry.
	loopWait := h.clock.waitFor(t, 30*time.Minute-RefreshBefore)
	if _, err := h.m.Refresh(context.Background(), "dev"); err != nil {
		t.Fatal(err)
	}
	checkInline(t, "refresh before", awaitAssumes(t, h, 1)[0].in)

	r.on.Store(true)
	h.clock.fire(loopWait)
	p2CheckARNInput(t, "loop after resume", awaitAssumes(t, h, 2)[1].in)

	if _, err := h.m.Refresh(context.Background(), "dev"); err != nil {
		t.Fatal(err)
	}
	p2CheckARNInput(t, "refresh after", awaitAssumes(t, h, 3)[2].in)
}

// With no resolver the Start copy decides, as before.
func TestResumeAdoptedNoResolverKeepsStartCopy(t *testing.T) {
	h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
	writeSaved(t, h)
	h.m.Resume(context.Background(), []Delegation{p2ARNDelegation()})
	if _, err := h.m.Refresh(context.Background(), "dev"); err != nil {
		t.Fatal(err)
	}
	if in := awaitAssumes(t, h, 1)[0].in; !slices.Equal(in.PolicyARNs, []string{p2ConsolePolicyARN}) {
		t.Errorf("PolicyARNs = %v, want the Start copy", in.PolicyARNs)
	}
}
