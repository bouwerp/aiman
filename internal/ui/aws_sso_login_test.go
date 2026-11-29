package ui

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/usecase"
)

// fakeAWSLoginRPC records aws.* calls and answers from a script.
type fakeAWSLoginRPC struct {
	mu       sync.Mutex
	calls    []string
	params   []any
	inFlight int
	maxIn    int
	answer   func(method string) (json.RawMessage, error)
}

func (f *fakeAWSLoginRPC) install(t *testing.T) {
	t.Helper()
	prev := awsLoginRPC
	awsLoginRPC = func(_ context.Context, _ config.Remote, method string, params any) (json.RawMessage, error) {
		f.mu.Lock()
		f.calls = append(f.calls, method)
		f.params = append(f.params, params)
		f.inFlight++
		if f.inFlight > f.maxIn {
			f.maxIn = f.inFlight
		}
		f.mu.Unlock()
		defer func() { f.mu.Lock(); f.inFlight--; f.mu.Unlock() }()
		return f.answer(method)
	}
	t.Cleanup(func() { awsLoginRPC = prev })
}

func stubBrowser(t *testing.T) *[]string {
	t.Helper()
	var opened []string
	prev := openSSOBrowser
	openSSOBrowser = func(u string) error { opened = append(opened, u); return nil }
	t.Cleanup(func() { openSSOBrowser = prev })
	return &opened
}

//nolint:unparam // failure stays a parameter so a case can set it
func loginJSON(state, failure string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"type": "aws_login", "login": map[string]any{
		"login_id": "l1", "profile": "lab", "state": state, "failure": failure,
		"expires_at": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
		"user_code":  "KQXW-RTZP", "verification_uri_complete": "https://d-1.awsapps.com/start/#/device?user_code=KQXW-RTZP",
	}})
	return b
}

func ssoModel() AWSCredentialsModel {
	del := &config.AWSDelegation{Profile: "lab", SourceProfile: "lab", SyncCredentials: true,
		SSOStartURL: "https://d-1.awsapps.com/start", SSORegion: "us-east-2", SSOAccountID: "120345345908"}
	m := NewAWSCredentialsModel(&config.Config{}, nil)
	m.localNames = nil
	m.entries = []awsHostEntry{{key: "k1", userAtHost: "code@regent0", remoteProfile: "lab", status: awsCredStatusExpired,
		del: del, remote: config.Remote{Name: "regent0", Host: "regent0", User: "code"}}}
	return m
}

// runSSOCmd runs a command and flattens batches, returning the messages it yields.
// Tick commands are run too, so the 2s pause is real; tests that poll keep the
// number of rounds small.
func runSSOCmd(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range batch {
			out = append(out, runSSOCmd(c)...)
		}
		return out
	}
	if msg == nil {
		return nil
	}
	return []tea.Msg{msg}
}

func feedSSO(t *testing.T, m AWSCredentialsModel, msg tea.Msg) (AWSCredentialsModel, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(msg)
	return next.(AWSCredentialsModel), cmd
}

func firstOf[T any](msgs []tea.Msg) (T, bool) {
	for _, m := range msgs {
		if v, ok := m.(T); ok {
			return v, true
		}
	}
	var zero T
	return zero, false
}

func TestSSOLoginStartPollSucceedRechecksRow(t *testing.T) {
	opened := stubBrowser(t)
	f := &fakeAWSLoginRPC{answer: func(method string) (json.RawMessage, error) {
		if method == "aws.login_start" {
			return loginJSON("pending", ""), nil
		}
		return loginJSON("done", ""), nil
	}}
	f.install(t)

	m, cmd := feedSSO(t, ssoModel(), pressKey("L"))
	if !m.Busy() || !m.SSOPolling() {
		t.Fatal("a starting sign-in must count as busy and polling")
	}
	started, ok := firstOf[awsSSOStartedMsg](runSSOCmd(cmd))
	if !ok {
		t.Fatal("L did not start a sign-in")
	}
	if got := f.params[0].(map[string]string)["profile"]; got != "lab" {
		t.Fatalf("login_start profile = %q, want lab", got)
	}

	m, cmd = feedSSO(t, m, started)
	view := m.viewString()
	if !strings.Contains(view, "KQXW-RTZP") || !strings.Contains(view, "waiting for approval") || !strings.Contains(view, "https://d-1.awsapps.com") {
		t.Fatalf("the page must show the code, state and URL, got:\n%s", view)
	}
	if !strings.Contains(view, "AWS sign-in") || !strings.Contains(view, "in flight") {
		t.Fatalf("the in-flight line must count the sign-in, got:\n%s", view)
	}
	msgs := runSSOCmd(cmd) // one 2s pause, plus the browser open
	if len(*opened) != 1 || !strings.HasPrefix((*opened)[0], "https://") {
		t.Fatalf("browser opened %v, want the approval URL once", *opened)
	}
	poll, ok := firstOf[awsSSOPollMsg](msgs)
	if !ok {
		t.Fatal("no poll was scheduled after the start")
	}

	m, cmd = feedSSO(t, m, poll)
	status, ok := firstOf[awsSSOStatusMsg](runSSOCmd(cmd))
	if !ok {
		t.Fatal("the poll did not call aws.login_status")
	}
	if got := f.params[1].(map[string]string)["login_id"]; got != "l1" {
		t.Fatalf("login_status login_id = %q", got)
	}

	m, cmd = feedSSO(t, m, status)
	if m.SSOPolling() {
		t.Fatal("a done login must stop polling")
	}
	if m.entries[0].status != awsCredStatusChecking {
		t.Fatalf("row status = %v, want a re-check", m.entries[0].status)
	}
	if cmd == nil {
		t.Fatal("a done login must re-check the row")
	}
	if !strings.Contains(m.viewString(), "signed in") {
		t.Fatalf("the page must say signed in, got:\n%s", m.viewString())
	}
}

func TestSSOLoginFailedAndDeniedStopPolling(t *testing.T) {
	for _, tc := range []struct{ state, failure, want string }{
		{"failed", "sso_role_denied", "sso_role_denied"},
		{"denied", "", "denied"},
		{"expired", "", "expired"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			m := ssoModel()
			m, _ = m.startSSOLogin()
			m, _ = feedSSO(t, m, awsSSOStartedMsg{key: "k1", seq: m.ssoSeq, login: awsLoginWire{LoginID: "l1", State: "pending"}})
			m, cmd := feedSSO(t, m, awsSSOStatusMsg{key: "k1", seq: m.ssoSeq, login: awsLoginWire{LoginID: "l1", State: tc.state, Failure: tc.failure}})
			if cmd != nil {
				t.Fatal("an end state must schedule nothing")
			}
			if m.SSOPolling() || m.Busy() {
				t.Fatal("an ended login must not be busy")
			}
			if !strings.Contains(m.viewString(), tc.want) {
				t.Fatalf("view lacks %q:\n%s", tc.want, m.viewString())
			}
		})
	}
}

func TestSSOLoginNotFoundStopsPolling(t *testing.T) {
	m := ssoModel()
	m, _ = m.startSSOLogin()
	m, _ = feedSSO(t, m, awsSSOStartedMsg{key: "k1", seq: m.ssoSeq, login: awsLoginWire{LoginID: "l1", State: "pending"}})
	m, cmd := feedSSO(t, m, awsSSOStatusMsg{key: "k1", seq: m.ssoSeq, err: &usecase.RPCError{Code: "not_found", Message: "login not found"}})
	if cmd != nil || m.SSOPolling() {
		t.Fatal("not_found must end the login")
	}
}

func TestSSOLoginTransientErrorKeepsPolling(t *testing.T) {
	m := ssoModel()
	m, _ = m.startSSOLogin()
	m, _ = feedSSO(t, m, awsSSOStartedMsg{key: "k1", seq: m.ssoSeq, login: awsLoginWire{LoginID: "l1", State: "pending"}})
	m, cmd := feedSSO(t, m, awsSSOStatusMsg{key: "k1", seq: m.ssoSeq, err: errors.New("rpc stream down")})
	if cmd == nil || !m.SSOPolling() {
		t.Fatal("a transient error must schedule the next poll")
	}
	if !strings.Contains(m.viewString(), "rpc stream down") {
		t.Fatal("the transient error must be shown")
	}
}

func TestSSOLoginPastExpiryStops(t *testing.T) {
	m := ssoModel()
	m, _ = m.startSSOLogin()
	past := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	m, _ = feedSSO(t, m, awsSSOStartedMsg{key: "k1", seq: m.ssoSeq, login: awsLoginWire{LoginID: "l1", State: "pending", ExpiresAt: past}})
	m, cmd := feedSSO(t, m, awsSSOPollMsg{key: "k1", seq: m.ssoSeq})
	if cmd != nil || m.SSOPolling() {
		t.Fatal("a poll past expires_at must end the login without a call")
	}
}

func TestSSOLoginOneStatusCallInFlight(t *testing.T) {
	f := &fakeAWSLoginRPC{answer: func(string) (json.RawMessage, error) { return loginJSON("pending", ""), nil }}
	f.install(t)
	m := ssoModel()
	m, _ = m.startSSOLogin()
	m, _ = feedSSO(t, m, awsSSOStartedMsg{key: "k1", seq: m.ssoSeq, login: awsLoginWire{LoginID: "l1", State: "pending"}})

	// A status answer schedules a pause, never a second call alongside it.
	m, cmd := feedSSO(t, m, awsSSOStatusMsg{key: "k1", seq: m.ssoSeq, login: awsLoginWire{LoginID: "l1", State: "pending"}})
	if _, ok := firstOf[awsSSOPollMsg](runSSOCmd(cmd)); !ok {
		t.Fatal("a pending answer must schedule a poll")
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls = %v, want none until the pause ends", f.calls)
	}
	// A duplicate L does not start a second login.
	m, cmd = feedSSO(t, m, pressKey("L"))
	if cmd != nil || len(m.ssoLogins) != 1 {
		t.Fatal("a second L while a login runs must not start another")
	}
	// A poll issues exactly one call.
	_, cmd = feedSSO(t, m, awsSSOPollMsg{key: "k1", seq: m.ssoSeq})
	runSSOCmd(cmd)
	if len(f.calls) != 1 || f.maxIn != 1 {
		t.Fatalf("calls = %v, max in flight %d, want one", f.calls, f.maxIn)
	}
}

func TestSSOLoginEscStopsPollingAndStaleAnswersAreIgnored(t *testing.T) {
	m := ssoModel()
	m, _ = m.startSSOLogin()
	seq := m.ssoSeq
	m, _ = feedSSO(t, m, awsSSOStartedMsg{key: "k1", seq: seq, login: awsLoginWire{LoginID: "l1", State: "pending"}})
	m, _ = feedSSO(t, m, pressKey("esc"))
	if m.SSOPolling() || m.Busy() {
		t.Fatal("esc must stop polling")
	}
	m, cmd := feedSSO(t, m, awsSSOPollMsg{key: "k1", seq: seq})
	if cmd != nil {
		t.Fatal("a poll for a stopped login must do nothing")
	}
	m, cmd = feedSSO(t, m, awsSSOStatusMsg{key: "k1", seq: seq, login: awsLoginWire{State: "done"}})
	if cmd != nil || m.entries[0].status != awsCredStatusExpired {
		t.Fatal("an answer for a stopped login must change nothing")
	}
}

func TestSSOLoginNeedsSSOFacts(t *testing.T) {
	m := ssoModel()
	m.entries[0].del = &config.AWSDelegation{Profile: "lab", SourceProfile: "lab", SyncCredentials: true}
	m, cmd := feedSSO(t, m, pressKey("L"))
	if cmd != nil || m.SSOPolling() {
		t.Fatal("a row without SSO facts must not start a sign-in")
	}
	if !strings.Contains(m.message, "no SSO facts") || !strings.Contains(m.message, "--remote regent0") {
		t.Fatalf("message = %q", m.message)
	}
}

func TestSSOLoginStartErrorsShowOnTheRow(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{usecase.ErrRPCUnsupported, "update the host"},
		{&usecase.RPCError{Code: "aws_no_sso"}, "SSO facts"},
		{&usecase.RPCError{Code: "aws_rate_limited"}, "too many"},
		{&usecase.RPCError{Code: "unavailable", Message: "aws: no delegations on this host"}, "no delegations"},
		{&usecase.RPCError{Code: "invalid_params", Message: "profile is not delegated on this host"}, "not delegated"},
	} {
		m := ssoModel()
		m, _ = m.startSSOLogin()
		m, _ = feedSSO(t, m, awsSSOStartedMsg{key: "k1", seq: m.ssoSeq, err: tc.err})
		if m.SSOPolling() {
			t.Fatalf("%v: a failed start must not poll", tc.err)
		}
		if !strings.Contains(m.viewString(), tc.want) {
			t.Fatalf("%v: view lacks %q:\n%s", tc.err, tc.want, m.viewString())
		}
	}
}

func TestSSOLoginOpensOnlyHTTPS(t *testing.T) {
	opened := stubBrowser(t)
	m := ssoModel()
	m, _ = m.startSSOLogin()
	_, cmd := feedSSO(t, m, awsSSOStartedMsg{key: "k1", seq: m.ssoSeq, login: awsLoginWire{LoginID: "l1", State: "pending", VerificationURIComplete: "file:///etc/passwd"}})
	if batch, ok := cmd().(tea.BatchMsg); ok && len(batch) != 1 {
		t.Fatalf("a non-https URL must not be opened; got %d commands", len(batch))
	}
	if len(*opened) != 0 {
		t.Fatalf("opened %v", *opened)
	}
}

// The login keeps polling while the user is on another screen: its messages
// must reach the credentials model, and a re-entry must keep it.
func TestSSOLoginMessagesRoutedWhileOffPage(t *testing.T) {
	creds := ssoModel()
	creds, _ = creds.startSSOLogin()
	creds, _ = feedSSO(t, creds, awsSSOStartedMsg{key: "k1", seq: creds.ssoSeq, login: awsLoginWire{LoginID: "l1", State: "pending"}})
	m := &Model{state: viewStateMain, cfg: &config.Config{}, awsCredentials: creds}

	updated, cmd := m.Update(awsSSOStatusMsg{key: "k1", seq: creds.ssoSeq, login: awsLoginWire{LoginID: "l1", State: "done"}})
	model := updated.(*Model)
	if model.state != viewStateMain {
		t.Fatalf("routing must not change the view, got %v", model.state)
	}
	if model.awsCredentials.SSOPolling() {
		t.Fatal("the done answer did not reach the model off-page")
	}
	if cmd == nil || !strings.Contains(model.snapshotToast, "signed in") {
		t.Fatalf("an off-page sign-in must toast, got %q", model.snapshotToast)
	}
}

func TestEnterAWSCredentialsKeepsRunningSignIn(t *testing.T) {
	creds := ssoModel()
	creds.entries[0].status = awsCredStatusValid
	creds, _ = creds.startSSOLogin()
	m := &Model{cfg: &config.Config{}, state: viewStateMenu, awsCredentials: creds}
	if cmd := m.enterAWSCredentials(); cmd != nil {
		t.Fatal("re-entry while a sign-in runs must not rescan")
	}
	if !m.awsCredentials.SSOPolling() {
		t.Fatal("re-entry dropped the running sign-in")
	}
}

func TestDashboardEscGoesToPageWhileSignInPolls(t *testing.T) {
	creds := ssoModel()
	creds, _ = creds.startSSOLogin()
	m := &Model{cfg: &config.Config{}, state: viewStateAWSCredentials, awsCredentials: creds}
	updated, _ := m.Update(pressKey("esc"))
	model := updated.(*Model)
	if model.state != viewStateAWSCredentials {
		t.Fatalf("esc while polling must stay on the page, got %v", model.state)
	}
	if model.awsCredentials.SSOPolling() {
		t.Fatal("esc must stop the polling")
	}
	updated, _ = model.Update(pressKey("esc"))
	if updated.(*Model).state != viewStateMenu {
		t.Fatal("esc with nothing polling must leave the page as before")
	}
}
