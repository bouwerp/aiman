package awsconsole

// Acceptance test for D3 of docs/specs/aws-signin-setup.md: console sign-in
// accepts only the dedicated IAM user, arn:aws:iam::<account>:user/aiman-signin
// (any IAM path), or the name Delegation.ConsoleUser sets. Another IAM user,
// an admin included, fails with FailureIdentity and is logged out, at login
// and when Resume finds a session a previous serve left.
//
// API this test fixes:
//
//	type Delegation struct {
//		...
//		ConsoleUser string // empty: awsdelegation.DefaultSigninUserName
//	}

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestConsoleIdentityOnlySigninUser(t *testing.T) {
	for _, tc := range []struct {
		name string
		user string // Delegation.ConsoleUser
		arn  string
		ok   bool
	}{
		{"signin user", "", "arn:aws:iam::420259807815:user/aiman-signin", true},
		{"signin user with path", "", "arn:aws:iam::420259807815:user/team/ops/aiman-signin", true},
		{"admin user", "", "arn:aws:iam::420259807815:user/lab-admin", false},
		{"name suffix", "", "arn:aws:iam::420259807815:user/aiman-signin-old", false},
		{"name prefix", "", "arn:aws:iam::420259807815:user/x-aiman-signin", false},
		{"path named like the user", "", "arn:aws:iam::420259807815:user/aiman-signin/lab-admin", false},
		{"override accepts its user", "ops-signin", "arn:aws:iam::420259807815:user/ops-signin", true},
		{"override refuses the default", "ops-signin", "arn:aws:iam::420259807815:user/aiman-signin", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
			h.identity = identityAnswer{account: consoleAccount, arn: tc.arn}
			d := devDelegation()
			d.ConsoleUser = tc.user
			l := h.start(d)
			if _, err := h.m.SubmitCode(l.ID, consoleCode); err != nil {
				t.Fatal(err)
			}
			if tc.ok {
				h.awaitState(l.ID, StateDone)
				if s := h.m.Sessions(); len(s) != 1 {
					t.Errorf("Sessions = %+v, want dev", s)
				}
				return
			}
			got := h.awaitState(l.ID, StateFailed)
			if got.Failure != FailureIdentity {
				t.Errorf("Failure = %q, want %q", got.Failure, FailureIdentity)
			}
			assumes, writes, _, _ := h.snapshot()
			if len(assumes) != 0 || len(writes) != 0 {
				t.Errorf("assume-role %d, writes %d; want none", len(assumes), len(writes))
			}
			waitLogout(t, h, 1)
		})
	}
}

func waitLogout(t *testing.T, h *harness, want int) {
	t.Helper()
	lp := LoginProfile("dev")
	deadline := time.Now().Add(waitLimit)
	for len(h.aws.callsOf(t, "logout")) < want && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	logouts := h.aws.callsOf(t, "logout")
	if len(logouts) != want {
		t.Fatalf("logouts = %v, want %d", logouts, want)
	}
	for _, c := range logouts {
		if argValue(c, "--profile") != lp {
			t.Errorf("logout %v, want --profile %s", c, lp)
		}
	}
}

// writeSaved records a session for dev as a previous serve would.
func writeSaved(t *testing.T, h *harness) {
	t.Helper()
	now := h.clock.Now()
	b, err := json.Marshal([]map[string]any{{
		"profile": "dev", "ends_at": now.Add(6 * time.Hour), "expires_at": now.Add(30 * time.Minute),
	}})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(h.home, ".aiman", "aws-console-sessions.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestConsoleResumeOnlySigninUser(t *testing.T) {
	t.Run("signin user resumes", func(t *testing.T) {
		h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
		writeSaved(t, h)
		h.identity = identityAnswer{account: consoleAccount, arn: "arn:aws:iam::420259807815:user/aiman-signin"}
		h.m.Resume(context.Background(), []Delegation{devDelegation()})
		if s := h.m.Sessions(); len(s) != 1 || s[0].Profile != "dev" {
			t.Fatalf("Sessions = %+v, want dev resumed", s)
		}
		if n := len(h.aws.callsOf(t, "logout")); n != 0 {
			t.Errorf("logout ran %d times for the sign-in user", n)
		}
	})
	t.Run("another user is dropped and logged out", func(t *testing.T) {
		h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
		writeSaved(t, h)
		h.identity = identityAnswer{account: consoleAccount, arn: "arn:aws:iam::420259807815:user/lab-admin"}
		h.m.Resume(context.Background(), []Delegation{devDelegation()})
		if s := h.m.Sessions(); len(s) != 0 {
			t.Fatalf("Sessions = %+v, want the admin's session dropped", s)
		}
		waitLogout(t, h, 1)
		if b, err := os.ReadFile(filepath.Join(h.home, ".aiman", "aws-console-sessions.json")); err == nil {
			var saved []map[string]any
			_ = json.Unmarshal(b, &saved)
			if len(saved) != 0 {
				t.Errorf("state still records %v", saved)
			}
		}
	})
	t.Run("override name resumes", func(t *testing.T) {
		h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
		writeSaved(t, h)
		h.identity = identityAnswer{account: consoleAccount, arn: "arn:aws:iam::420259807815:user/ops-signin"}
		d := devDelegation()
		d.ConsoleUser = "ops-signin"
		h.m.Resume(context.Background(), []Delegation{d})
		if s := h.m.Sessions(); len(s) != 1 {
			t.Fatalf("Sessions = %+v, want dev resumed for ops-signin", s)
		}
	})
}
