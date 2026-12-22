package server

// Acceptance tests for docs/specs/aws-grants.md §4 (piece P4):
// aws.console_refresh. Children must not edit this file.
//
// API these tests fix (internal/server):
//
//	// AWSConsoleRefresher is the optional part of the wired console engine
//	// that mints again now. serve type-asserts the AWSConsole it was given;
//	// *awsconsole.Manager implements it. A console without it answers
//	// unavailable. (Kept apart from AWSConsole so existing fakes still build.)
//	type AWSConsoleRefresher interface {
//		Refresh(ctx context.Context, profile string) (time.Time, error)
//	}
//
// Behaviour:
//   - aws.console_refresh {profile} → {"type":"aws_console_refresh", profile,
//     expires_at} (expires_at RFC3339, the time Refresh returned).
//   - A session caller gets needs_operator before params are read.
//   - An unknown profile is invalid_params. A delegated profile that
//     Sessions() does not list is invalid_params and Refresh is never called
//     (the closest existing code: aws.login_code uses invalid_params for a
//     login in the wrong state; there is no aws-specific "no session" code).
//     Refresh returning awsconsole.ErrNoSession (the session ended between the
//     check and the call) is invalid_params too.
//   - Any other Refresh error is unavailable.
//   - The method is in openapi's RpcRequest.method enum with a result schema
//     of type const aws_console_refresh carrying profile and expires_at.

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/awscli"
	"github.com/bouwerp/aiman/internal/awsconsole"
)

// The real engine must satisfy the optional interface.
var _ AWSConsoleRefresher = (*awsconsole.Manager)(nil)

type refreshingConsole struct {
	*fakeAWSConsole
	rmu        sync.Mutex
	refreshes  []string
	refreshAt  time.Time
	refreshErr error
}

func (f *refreshingConsole) Refresh(_ context.Context, profile string) (time.Time, error) {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	f.refreshes = append(f.refreshes, profile)
	return f.refreshAt, f.refreshErr
}

func (f *refreshingConsole) calls() []string {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	return slices.Clone(f.refreshes)
}

// consoleRefreshFixture rewires newConsoleFixture's server with a console that
// can refresh; dev has a live session.
func consoleRefreshFixture(t *testing.T) (*consoleFixture, *refreshingConsole) {
	t.Helper()
	f := newConsoleFixture(t)
	rc := &refreshingConsole{
		fakeAWSConsole: f.console,
		refreshAt:      time.Date(2026, 12, 22, 15, 4, 5, 0, time.UTC),
	}
	f.console.sessions = []awsconsole.Session{{
		Profile:             "dev",
		EndsAt:              time.Date(2026, 12, 22, 23, 0, 0, 0, time.UTC),
		CredentialsExpireAt: time.Date(2026, 12, 22, 14, 30, 0, 0, time.UTC),
	}}
	f.srv.SetAWSConsole(rc, func() awscli.Info { return f.cli })
	return f, rc
}

func TestConsoleRefreshMintsNow(t *testing.T) {
	f, rc := consoleRefreshFixture(t)
	var got struct {
		Type      string `json:"type"`
		Profile   string `json:"profile"`
		ExpiresAt string `json:"expires_at"`
	}
	rpcOK(t, f.srv, "", "aws.console_refresh", map[string]any{"profile": "dev"}, &got)
	if got.Type != "aws_console_refresh" {
		t.Errorf("type = %q, want aws_console_refresh", got.Type)
	}
	if got.Profile != "dev" {
		t.Errorf("profile = %q, want dev", got.Profile)
	}
	at, err := time.Parse(time.RFC3339, got.ExpiresAt)
	if err != nil {
		t.Fatalf("expires_at %q is not RFC3339: %v", got.ExpiresAt, err)
	}
	if !at.Equal(rc.refreshAt) {
		t.Errorf("expires_at = %s, want %s", at, rc.refreshAt)
	}
	if c := rc.calls(); !slices.Equal(c, []string{"dev"}) {
		t.Errorf("Refresh calls = %v, want [dev]", c)
	}
}

func TestConsoleRefreshRefusesSessionCaller(t *testing.T) {
	f, rc := consoleRefreshFixture(t)
	for _, tc := range []struct {
		name   string
		caller string
		pid    int
	}{
		{name: "named caller", caller: consoleTestCaller, pid: scopeNoPID},
		{name: "peer in session", pid: consoleTestPeer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// profile of the wrong type: needs_operator comes before params.
			resp := scopeCall(t, f.srv, tc.caller, tc.pid, "aws.console_refresh", map[string]any{"profile": 12})
			if resp.Error == nil {
				t.Fatalf("want needs_operator, got result %+v", resp.Result)
			}
			if resp.Error.Code != CodeNeedsOperator {
				t.Fatalf("code = %s (%q), want %s", resp.Error.Code, resp.Error.Message, CodeNeedsOperator)
			}
		})
	}
	if c := rc.calls(); len(c) != 0 {
		t.Errorf("Refresh called by a refused session caller: %v", c)
	}
}

func TestConsoleRefreshRefusals(t *testing.T) {
	for _, tc := range []struct {
		name       string
		profile    string
		refreshErr error
		wantCode   string
		wantCalls  int
	}{
		{name: "unknown profile", profile: "nope", wantCode: CodeInvalidParams},
		{name: "no live session", profile: "nocon", wantCode: CodeInvalidParams},
		{name: "session ended meanwhile", profile: "dev", refreshErr: awsconsole.ErrNoSession, wantCode: CodeInvalidParams, wantCalls: 1},
		{name: "mint failed", profile: "dev", refreshErr: errors.New("AccessDenied: sts:AssumeRole"), wantCode: CodeUnavailable, wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, rc := consoleRefreshFixture(t)
			rc.refreshErr = tc.refreshErr
			resp := rpc(t, f.srv, "", "aws.console_refresh", map[string]any{"profile": tc.profile})
			if resp.Error == nil {
				t.Fatalf("want %s, got result %+v", tc.wantCode, resp.Result)
			}
			if resp.Error.Code != tc.wantCode {
				t.Errorf("code = %s (%q), want %s", resp.Error.Code, resp.Error.Message, tc.wantCode)
			}
			if n := len(rc.calls()); n != tc.wantCalls {
				t.Errorf("Refresh calls = %d, want %d", n, tc.wantCalls)
			}
		})
	}
}

// A console engine without Refresh answers unavailable, never panics.
func TestConsoleRefreshWithoutRefresher(t *testing.T) {
	f := newConsoleFixture(t)
	f.console.sessions = []awsconsole.Session{{Profile: "dev", EndsAt: time.Now().Add(time.Hour)}}
	resp := rpc(t, f.srv, "", "aws.console_refresh", map[string]any{"profile": "dev"})
	if resp.Error == nil || resp.Error.Code != CodeUnavailable {
		t.Fatalf("want unavailable, got %s", respJSON(t, resp))
	}
}

func TestConsoleRefreshInOpenAPI(t *testing.T) {
	spec := loadOpenAPI(t)
	methods := specEnum(t, spec, "RpcRequest", "properties", "method")
	if !slices.Contains(methods, "aws.console_refresh") {
		t.Error("RpcRequest.method lacks aws.console_refresh")
	}
	res, ok := resultSchemasByType(t, spec)["aws_console_refresh"]
	if !ok {
		t.Fatal("RpcResponse.result has no schema with type const aws_console_refresh")
	}
	assertProps(t, "aws_console_refresh", res, "profile", "expires_at")
}
