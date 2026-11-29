package server

// Acceptance test for P1b of docs/specs/aws-console-login.md: serve's aws.*
// handlers drive the console sign-in engine (internal/awsconsole) next to the
// SSO device flow.
//
// API this test fixes (internal/server):
//
//	// AWSConsole is the console sign-in engine; *awsconsole.Manager implements it.
//	type AWSConsole interface {
//		Start(ctx context.Context, d awsconsole.Delegation) (awsconsole.Login, error)
//		SubmitCode(id, code string) (awsconsole.Login, error)
//		Status(id string) (awsconsole.Login, bool)
//		Logout(ctx context.Context, profile string) error
//		Sessions() []awsconsole.Session
//	}
//	// SetAWSConsole wires the engine and the host AWS CLI's state (P0's
//	// installer). Call it after SetAWS.
//	func (s *Server) SetAWSConsole(c AWSConsole, cli func() awscli.Info)
//
// Behaviour:
//   - aws.login_start {profile, method}: method defaults to sso. console needs
//     the delegation's account_id (else aws_no_console, also on
//     awsconsole.ErrNoConsole) and a cli state of ok (else aws_cli_old); the
//     answer carries method console and verification_uri, never user_code.
//   - aws.login_code {login_id, code}: operator only; answers the login view,
//     never the code. ErrNotFound is not_found, ErrNotAwaitingCode invalid_params.
//   - aws.logout {profile}: operator only; answers {"type":"aws_logout","profile"}.
//   - aws.login_status: carries method; never the code or verification_uri.
//   - while Sessions() lists a profile, method sso for it is invalid_params with
//     a message naming the console session (D5).
//   - aws.status rows add console_ready (account_id set and cli ok) and
//     console_session_ends_at (RFC3339, from Sessions()); the result adds
//     cli {version, path, state}.
//   - aws.login_started carries method; no row holds the code or the URL.

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/awscli"
	"github.com/bouwerp/aiman/internal/awsconsole"
	"github.com/bouwerp/aiman/internal/awslogin"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
)

const (
	consoleTestCode   = "c3RhdGU9NmYyYjFjNGUmY29kZT1BUUlEQkFVR0J3Z0o="
	consoleTestURL    = "https://us-east-2.signin.aws.amazon.com/v1/authorize?response_type=code&client_id=arn%3Aaws%3Asignin%3A%3A%3Adevtools%2Fcross-device&state=6f2b1c4e&code_challenge_method=SHA-256&scope=openid"
	consoleTestID     = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
	consoleTestCaller = "sess-aws-console"
	consoleTestPeer   = 7171
)

type fakeAWSConsole struct {
	mu        sync.Mutex
	starts    []awsconsole.Delegation
	startErr  error
	codes     []string // "id code"
	codeErr   error
	logouts   []string
	logoutErr error
	logins    map[string]awsconsole.Login
	sessions  []awsconsole.Session
	ends      []string // "profile reason", from EndSession (aws-phone-mint)
}

func (f *fakeAWSConsole) Start(_ context.Context, d awsconsole.Delegation) (awsconsole.Login, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, d)
	if f.startErr != nil {
		return awsconsole.Login{}, f.startErr
	}
	l := awsconsole.Login{
		ID: consoleTestID, Profile: d.Profile, State: awsconsole.StateAwaitingCode,
		VerificationURI: consoleTestURL, ExpiresAt: time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second),
	}
	f.logins[l.ID] = l
	return l, nil
}

func (f *fakeAWSConsole) SubmitCode(id, code string) (awsconsole.Login, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.codes = append(f.codes, id+" "+code)
	if f.codeErr != nil {
		return awsconsole.Login{}, f.codeErr
	}
	l := f.logins[id]
	l.State = awsconsole.StateVerifying
	f.logins[id] = l
	return l, nil
}

func (f *fakeAWSConsole) Status(id string) (awsconsole.Login, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l, ok := f.logins[id]
	return l, ok
}

func (f *fakeAWSConsole) Logout(_ context.Context, profile string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logouts = append(f.logouts, profile)
	return f.logoutErr
}

func (f *fakeAWSConsole) Sessions() []awsconsole.Session {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]awsconsole.Session(nil), f.sessions...)
}

// EndSession ends a profile's console session with reason, as a phone
// credentials put does (docs/specs/aws-phone-mint.md).
func (f *fakeAWSConsole) EndSession(profile, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ends = append(f.ends, profile+" "+reason)
	kept := f.sessions[:0]
	for _, s := range f.sessions {
		if s.Profile != profile {
			kept = append(kept, s)
		}
	}
	f.sessions = kept
}

func (f *fakeAWSConsole) counts() (starts, codes, logouts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.starts), len(f.codes), len(f.logouts)
}

type consoleFixture struct {
	srv     *Server
	sso     *fakeAWSLogin
	console *fakeAWSConsole
	cli     awscli.Info
	cliMu   sync.Mutex
}

func (f *consoleFixture) setCLI(i awscli.Info) {
	f.cliMu.Lock()
	f.cli = i
	f.cliMu.Unlock()
}

// newConsoleFixture: dev has an account id, a console region and SSO facts;
// nocon has SSO facts only; the CLI is ok.
func newConsoleFixture(t *testing.T) *consoleFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	srv, _, _ := ptyServer(t, todoSession(consoleTestCaller))
	srv.procInSession = func(pid int) bool { return pid == consoleTestPeer }
	f := &consoleFixture{
		srv:     srv,
		sso:     &fakeAWSLogin{logins: map[string]awslogin.Login{}, login: awslogin.Login{ID: "55555555555555555555555555555555", State: awslogin.StatePending}},
		console: &fakeAWSConsole{logins: map[string]awsconsole.Login{}},
		cli:     awscli.Info{Version: "2.33.1", Path: "/home/u/.local/aws-cli/v2/current/bin/aws", State: awscli.StateOK},
	}
	srv.SetAWS(config.ServeAWSConfig{Delegations: []config.ServeAWSDelegation{
		{
			Profile: "dev", AccountID: "420259807815", RoleName: "TemporaryDelegatedRole",
			Regions: []string{"us-east-2"}, SessionPolicy: "", ConsoleRegion: "us-east-2",
			SSOStartURL: "https://example.awsapps.com/start", SSORegion: "us-east-2", SSOAccountID: "420259807815",
		},
		{
			Profile:     "nocon",
			SSOStartURL: "https://example.awsapps.com/start", SSORegion: "us-east-2", SSOAccountID: "120345345908",
		},
	}}, filepath.Join(t.TempDir(), "credentials"), f.sso)
	srv.SetAWSConsole(f.console, func() awscli.Info {
		f.cliMu.Lock()
		defer f.cliMu.Unlock()
		return f.cli
	})
	return f
}

func loginField(t *testing.T, got awsLoginResult, key string) string {
	t.Helper()
	raw, ok := got.Login[key]
	if !ok {
		return ""
	}
	var v string
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("login.%s = %s: %v", key, raw, err)
	}
	return v
}

func respJSON(t *testing.T, resp Response) string {
	t.Helper()
	b, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAWSConsoleLoginStart(t *testing.T) {
	f := newConsoleFixture(t)
	resp := rpc(t, f.srv, "", "aws.login_start", map[string]any{"profile": "dev", "method": "console"})
	var got awsLoginResult
	decodeResult(t, resp, &got)
	if got.Type != "aws_login" {
		t.Fatalf("type = %q, want aws_login", got.Type)
	}
	for k, want := range map[string]string{
		"login_id":         consoleTestID,
		"profile":          "dev",
		"method":           "console",
		"state":            awsconsole.StateAwaitingCode,
		"verification_uri": consoleTestURL,
	} {
		if v := loginField(t, got, k); v != want {
			t.Errorf("login.%s = %q, want %q", k, v, want)
		}
	}
	if loginField(t, got, "expires_at") == "" {
		t.Error("login.expires_at is empty")
	}
	if _, ok := got.Login["user_code"]; ok {
		t.Errorf("a console login has no user_code: %s", respJSON(t, resp))
	}
	starts, _, _ := f.console.counts()
	if starts != 1 {
		t.Fatalf("console Start called %d times, want 1", starts)
	}
	d := f.console.starts[0]
	if d.Profile != "dev" || d.AccountID != "420259807815" || d.RoleName != "TemporaryDelegatedRole" ||
		d.ConsoleRegion != "us-east-2" || len(d.Regions) != 1 || d.Regions[0] != "us-east-2" {
		t.Errorf("Start delegation = %+v", d)
	}
	if n := len(f.sso.startCalls()); n != 0 {
		t.Errorf("SSO engine started %d times for a console login", n)
	}

	// The ledger names the method and never the URL.
	var started *domain.SessionEvent
	for _, row := range awsLedgerRows(t, f.srv) {
		if row.Kind == domain.EventAWSLoginStarted {
			started = &row
		}
		if strings.Contains(string(row.Payload), "signin.aws.amazon.com") {
			t.Errorf("ledger row carries the URL: %s", row.Payload)
		}
	}
	if started == nil {
		t.Fatal("no aws.login_started row")
	}
	var payload map[string]any
	_ = json.Unmarshal(started.Payload, &payload)
	if payload["method"] != "console" || payload["profile"] != "dev" {
		t.Errorf("aws.login_started payload = %s, want profile dev and method console", started.Payload)
	}

	// The SSO path still works and says so.
	resp = rpc(t, f.srv, "", "aws.login_start", map[string]any{"profile": "nocon"})
	decodeResult(t, resp, &got)
	if m := loginField(t, got, "method"); m != "sso" {
		t.Errorf("default method = %q, want sso", m)
	}
}

func TestAWSConsoleLoginStartRefusals(t *testing.T) {
	cases := []struct {
		name     string
		caller   string
		pid      int
		params   map[string]any
		cli      *awscli.Info
		startErr error
		code     string
		reaches  bool
	}{
		{name: "no account id", params: map[string]any{"profile": "nocon", "method": "console"}, code: CodeAWSNoConsole},
		{name: "engine no console", params: map[string]any{"profile": "dev", "method": "console"}, startErr: awsconsole.ErrNoConsole, code: CodeAWSNoConsole, reaches: true},
		{name: "cli missing", params: map[string]any{"profile": "dev", "method": "console"}, cli: &awscli.Info{State: awscli.StateMissing}, code: CodeAWSCLIOld},
		{name: "cli installing", params: map[string]any{"profile": "dev", "method": "console"}, cli: &awscli.Info{State: awscli.StateInstalling}, code: CodeAWSCLIOld},
		{name: "cli failed", params: map[string]any{"profile": "dev", "method": "console"}, cli: &awscli.Info{Version: "2.31.0", Path: "/usr/bin/aws", State: awscli.StateFailed}, code: CodeAWSCLIOld},
		{name: "unknown method", params: map[string]any{"profile": "dev", "method": "password"}, code: CodeInvalidParams},
		{name: "undelegated", params: map[string]any{"profile": "stray", "method": "console"}, code: CodeInvalidParams},
		{name: "session caller", caller: consoleTestCaller, params: map[string]any{"profile": "dev", "method": "console"}, code: CodeNeedsOperator},
		{name: "session peer", pid: consoleTestPeer, params: map[string]any{"profile": "dev", "method": "console"}, code: CodeNeedsOperator},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newConsoleFixture(t)
			if tc.cli != nil {
				f.setCLI(*tc.cli)
			}
			f.console.startErr = tc.startErr
			resp := scopeCall(t, f.srv, tc.caller, tc.pid, "aws.login_start", tc.params)
			if resp.Error == nil {
				t.Fatalf("want %s, got %+v", tc.code, resp.Result)
			}
			if resp.Error.Code != tc.code {
				t.Fatalf("code = %s (%q), want %s", resp.Error.Code, resp.Error.Message, tc.code)
			}
			if starts, _, _ := f.console.counts(); tc.reaches != (starts > 0) {
				t.Errorf("console Start called %d times; want reached=%v", starts, tc.reaches)
			}
			if n := len(f.sso.startCalls()); n != 0 {
				t.Errorf("SSO engine started %d times", n)
			}
		})
	}
}

func TestAWSConsoleLoginCode(t *testing.T) {
	f := newConsoleFixture(t)
	rpcOK(t, f.srv, "", "aws.login_start", map[string]any{"profile": "dev", "method": "console"}, nil)

	for _, c := range []struct {
		name   string
		caller string
		pid    int
	}{
		{"session caller", consoleTestCaller, scopeNoPID},
		{"session peer", "", consoleTestPeer},
	} {
		resp := scopeCall(t, f.srv, c.caller, c.pid, "aws.login_code", map[string]any{"login_id": consoleTestID, "code": consoleTestCode})
		if resp.Error == nil || resp.Error.Code != CodeNeedsOperator {
			t.Errorf("%s: want %s, got %+v / %+v", c.name, CodeNeedsOperator, resp.Error, resp.Result)
		}
	}
	for _, p := range []map[string]any{
		{"login_id": consoleTestID},
		{"login_id": consoleTestID, "code": ""},
		{"code": consoleTestCode},
	} {
		resp := rpc(t, f.srv, "", "aws.login_code", p)
		if resp.Error == nil || resp.Error.Code != CodeInvalidParams {
			t.Errorf("params %v: want %s, got %+v", p, CodeInvalidParams, resp.Error)
		}
	}
	if _, codes, _ := f.console.counts(); codes != 0 {
		t.Fatalf("SubmitCode called %d times before a valid operator call", codes)
	}

	resp := rpc(t, f.srv, "", "aws.login_code", map[string]any{"login_id": consoleTestID, "code": consoleTestCode})
	if body := respJSON(t, resp); strings.Contains(body, consoleTestCode) {
		t.Fatalf("login_code answer carries the code: %s", body)
	}
	var got awsLoginResult
	decodeResult(t, resp, &got)
	if got.Type != "aws_login" || loginField(t, got, "state") != awsconsole.StateVerifying || loginField(t, got, "method") != "console" {
		t.Errorf("login_code answer = %+v", got)
	}
	if v := loginField(t, got, "verification_uri"); v != "" {
		t.Errorf("login_code answer carries verification_uri %q", v)
	}
	f.console.mu.Lock()
	codes := append([]string(nil), f.console.codes...)
	f.console.mu.Unlock()
	if len(codes) != 1 || codes[0] != consoleTestID+" "+consoleTestCode {
		t.Fatalf("SubmitCode calls = %q, want one with the id and code", codes)
	}

	for _, ec := range []struct {
		err  error
		code string
	}{
		{awsconsole.ErrNotFound, CodeNotFound},
		{awsconsole.ErrNotAwaitingCode, CodeInvalidParams},
	} {
		f.console.codeErr = ec.err
		resp := rpc(t, f.srv, "", "aws.login_code", map[string]any{"login_id": consoleTestID, "code": consoleTestCode})
		if resp.Error == nil || resp.Error.Code != ec.code {
			t.Errorf("%v: want %s, got %+v", ec.err, ec.code, resp.Error)
		}
		if resp.Error != nil && strings.Contains(resp.Error.Message, consoleTestCode) {
			t.Errorf("error message carries the code: %q", resp.Error.Message)
		}
	}

	for _, row := range awsLedgerRows(t, f.srv) {
		if strings.Contains(string(row.Payload), consoleTestCode) {
			t.Errorf("ledger row %s carries the code", row.Kind)
		}
	}
}

func TestAWSConsoleLoginStatusHidesURL(t *testing.T) {
	f := newConsoleFixture(t)
	rpcOK(t, f.srv, "", "aws.login_start", map[string]any{"profile": "dev", "method": "console"}, nil)
	for _, caller := range []string{"", consoleTestCaller} {
		resp := rpc(t, f.srv, caller, "aws.login_status", map[string]any{"login_id": consoleTestID})
		body := respJSON(t, resp)
		for _, leak := range []string{"verification_uri", "signin.aws.amazon.com", consoleTestCode, "user_code"} {
			if strings.Contains(body, leak) {
				t.Errorf("caller %q: login_status leaks %q: %s", caller, leak, body)
			}
		}
		var got awsLoginResult
		decodeResult(t, resp, &got)
		if loginField(t, got, "method") != "console" || loginField(t, got, "state") != awsconsole.StateAwaitingCode || loginField(t, got, "profile") != "dev" {
			t.Errorf("caller %q: login_status = %s", caller, body)
		}
	}

	// An SSO login's status names its method too.
	f.sso.logins["ssoid"] = awslogin.Login{ID: "ssoid", Profile: "nocon", State: awslogin.StatePending}
	var got awsLoginResult
	rpcOK(t, f.srv, "", "aws.login_status", map[string]any{"login_id": "ssoid"}, &got)
	if m := loginField(t, got, "method"); m != "sso" {
		t.Errorf("SSO login_status method = %q, want sso", m)
	}
}

func TestAWSConsoleLogout(t *testing.T) {
	f := newConsoleFixture(t)
	for _, c := range []struct {
		caller string
		pid    int
	}{{consoleTestCaller, scopeNoPID}, {"", consoleTestPeer}} {
		resp := scopeCall(t, f.srv, c.caller, c.pid, "aws.logout", map[string]any{"profile": "dev"})
		if resp.Error == nil || resp.Error.Code != CodeNeedsOperator {
			t.Errorf("caller %q pid %d: want %s, got %+v", c.caller, c.pid, CodeNeedsOperator, resp.Error)
		}
	}
	for _, p := range []string{"", "stray"} {
		resp := rpc(t, f.srv, "", "aws.logout", map[string]any{"profile": p})
		if resp.Error == nil || resp.Error.Code != CodeInvalidParams {
			t.Errorf("profile %q: want %s, got %+v", p, CodeInvalidParams, resp.Error)
		}
	}
	if _, _, logouts := f.console.counts(); logouts != 0 {
		t.Fatalf("Logout called %d times before a valid operator call", logouts)
	}
	var got struct {
		Type    string `json:"type"`
		Profile string `json:"profile"`
	}
	rpcOK(t, f.srv, "", "aws.logout", map[string]any{"profile": "dev"}, &got)
	if got.Type != "aws_logout" || got.Profile != "dev" {
		t.Errorf("aws.logout = %+v, want type aws_logout profile dev", got)
	}
	if len(f.console.logouts) != 1 || f.console.logouts[0] != "dev" {
		t.Errorf("Logout calls = %v, want [dev]", f.console.logouts)
	}
}

// One owner per profile (D5): a live console session blocks an SSO sign-in.
func TestAWSConsoleSessionBlocksSSO(t *testing.T) {
	f := newConsoleFixture(t)
	f.console.sessions = []awsconsole.Session{{Profile: "dev", EndsAt: time.Now().Add(11 * time.Hour)}}
	for _, p := range []map[string]any{
		{"profile": "dev", "method": "sso"},
		{"profile": "dev"},
	} {
		resp := rpc(t, f.srv, "", "aws.login_start", p)
		if resp.Error == nil || resp.Error.Code != CodeInvalidParams {
			t.Fatalf("params %v: want %s, got %+v / %+v", p, CodeInvalidParams, resp.Error, resp.Result)
		}
		if !strings.Contains(strings.ToLower(resp.Error.Message), "console") {
			t.Errorf("message %q must name the console session", resp.Error.Message)
		}
	}
	if n := len(f.sso.startCalls()); n != 0 {
		t.Errorf("SSO engine started %d times", n)
	}
	// Another profile is not blocked.
	rpcOK(t, f.srv, "", "aws.login_start", map[string]any{"profile": "nocon", "method": "sso"}, nil)
}

func TestAWSConsoleStatusFields(t *testing.T) {
	f := newConsoleFixture(t)
	ends := time.Now().Add(9 * time.Hour).UTC().Truncate(time.Second)
	f.console.sessions = []awsconsole.Session{{Profile: "dev", EndsAt: ends, CredentialsExpireAt: time.Now().Add(40 * time.Minute)}}

	type row struct {
		Profile              string `json:"profile"`
		SSOReady             bool   `json:"sso_ready"`
		ConsoleReady         bool   `json:"console_ready"`
		ConsoleSessionEndsAt string `json:"console_session_ends_at"`
	}
	type result struct {
		Type     string `json:"type"`
		Profiles []row  `json:"profiles"`
		CLI      *struct {
			Version string `json:"version"`
			Path    string `json:"path"`
			State   string `json:"state"`
		} `json:"cli"`
	}
	read := func() (result, map[string]row) {
		var got result
		rpcOK(t, f.srv, "", "aws.status", map[string]any{}, &got)
		rows := map[string]row{}
		for _, r := range got.Profiles {
			rows[r.Profile] = r
		}
		return got, rows
	}

	got, rows := read()
	if got.CLI == nil || got.CLI.State != awscli.StateOK || got.CLI.Version != "2.33.1" || got.CLI.Path != f.cli.Path {
		t.Fatalf("cli = %+v, want the installer's info", got.CLI)
	}
	if !rows["dev"].ConsoleReady || !rows["dev"].SSOReady {
		t.Errorf("dev = %+v, want console_ready and sso_ready", rows["dev"])
	}
	if rows["nocon"].ConsoleReady {
		t.Errorf("nocon has no account id; console_ready = true")
	}
	if at, err := time.Parse(time.RFC3339, rows["dev"].ConsoleSessionEndsAt); err != nil || !at.Equal(ends) {
		t.Errorf("dev console_session_ends_at = %q, want %s", rows["dev"].ConsoleSessionEndsAt, ends.Format(time.RFC3339))
	}
	if rows["nocon"].ConsoleSessionEndsAt != "" {
		t.Errorf("nocon console_session_ends_at = %q, want empty", rows["nocon"].ConsoleSessionEndsAt)
	}

	// A session caller reads the same fields.
	resp := rpc(t, f.srv, consoleTestCaller, "aws.status", map[string]any{})
	if resp.Error != nil {
		t.Fatalf("session caller aws.status: %+v", resp.Error)
	}

	// No usable CLI: nothing is console ready.
	f.setCLI(awscli.Info{State: awscli.StateMissing})
	got, rows = read()
	if got.CLI == nil || got.CLI.State != awscli.StateMissing {
		t.Errorf("cli = %+v, want state missing", got.CLI)
	}
	if rows["dev"].ConsoleReady {
		t.Error("dev console_ready with no CLI")
	}
}
