package awsconsole

// Acceptance tests for docs/specs/aws-grants.md §4 (piece P4): the engine
// side of aws.console_refresh. Children must not edit this file.
//
// API these tests fix:
//
//	// ErrNoSession: the profile has no live console session.
//	var ErrNoSession = errors.New(...)
//
//	// Refresh mints the profile's credentials again now, with the same
//	// request the refresh loop makes (same delegation, login profile and
//	// session end), writes them, records them on the session and emits
//	// EventMinted. It returns the new expiry. A profile with no live session
//	// is ErrNoSession and mints nothing; a failed mint is an error.
//	func (m *Manager) Refresh(ctx context.Context, profile string) (time.Time, error)

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestConsoleRefreshMintsAgainNow(t *testing.T) {
	h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
	l := h.start(devDelegation())
	if _, err := h.m.SubmitCode(l.ID, consoleCode); err != nil {
		t.Fatal(err)
	}
	h.awaitState(l.ID, StateDone)

	// Ten minutes later the operator changed the grants and refreshes.
	h.clock.mu.Lock()
	h.clock.now = h.clock.now.Add(10 * time.Minute)
	h.clock.mu.Unlock()
	want := h.clock.Now().Add(time.Hour)

	ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
	defer cancel()
	got, err := h.m.Refresh(ctx, "dev")
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if !got.Equal(want) {
		t.Errorf("Refresh = %s, want %s", got, want)
	}
	assumes, writes, events, _ := h.snapshot()
	if len(assumes) != 2 || len(writes) != 2 {
		t.Fatalf("assume-role %d, writes %d; want 2 and 2", len(assumes), len(writes))
	}
	first, second := assumes[0], assumes[1]
	if second.loginProfile != first.loginProfile || second.in.RoleARN != first.in.RoleARN ||
		second.in.Policy != first.in.Policy || second.in.SessionName != first.in.SessionName {
		t.Errorf("refresh request %+v differs from the sign-in mint %+v", second, first)
	}
	if writes[1].profile != "dev" || !writes[1].creds.Expiration.Equal(want) {
		t.Errorf("second write = %s expiring %s, want dev expiring %s", writes[1].profile, writes[1].creds.Expiration, want)
	}
	if n := countKind(events, EventMinted); n != 2 {
		t.Errorf("minted events = %d, want 2", n)
	}
	if s := h.m.Sessions(); len(s) != 1 || !s[0].CredentialsExpireAt.Equal(want) {
		t.Errorf("Sessions after refresh = %+v, want dev expiring %s", s, want)
	}
}

func TestConsoleRefreshWithoutSession(t *testing.T) {
	h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
	ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
	defer cancel()
	if _, err := h.m.Refresh(ctx, "dev"); !errors.Is(err, ErrNoSession) {
		t.Fatalf("Refresh with no session = %v, want ErrNoSession", err)
	}
	if assumes, writes, _, _ := h.snapshot(); len(assumes) != 0 || len(writes) != 0 {
		t.Errorf("assume-role %d, writes %d; want none", len(assumes), len(writes))
	}
}

func TestConsoleRefreshMintFailure(t *testing.T) {
	h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
	l := h.start(devDelegation())
	if _, err := h.m.SubmitCode(l.ID, consoleCode); err != nil {
		t.Fatal(err)
	}
	h.awaitState(l.ID, StateDone)
	h.mu.Lock()
	h.assumeErr = errors.New("AccessDenied: not authorized to perform sts:AssumeRole")
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
	defer cancel()
	if _, err := h.m.Refresh(ctx, "dev"); err == nil || errors.Is(err, ErrNoSession) {
		t.Fatalf("Refresh with a refused mint = %v, want a mint error", err)
	}
	if _, writes, _, _ := h.snapshot(); len(writes) != 1 {
		t.Errorf("writes = %d, want only the sign-in write", len(writes))
	}
}
