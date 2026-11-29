package ui

// Acceptance test for P2 of docs/specs/aws-console-login.md: L on the AWS
// credentials page signs a host profile in with AWS console credentials
// (aws login --remote on the host), next to the SSO device flow.
//
// Behaviour this test fixes:
//   - A row is console-capable when its laptop delegation has account_id.
//   - L on a row with both account_id and the SSO facts asks for the method:
//     the page shows "s" for SSO and "c" for console; esc drops the question.
//     L on a console-only row starts the console sign-in at once; L on an
//     SSO-only row keeps today's SSO flow.
//   - Console: aws.login_start {profile, method:"console"}; the
//     verification_uri opens through openSSOBrowser (https only); the page
//     shows a code input that takes typed keys and a paste, and names the
//     SignInLocalDevelopmentAccess permission the sign-in user needs (D7).
//     enter sends aws.login_code {login_id, code} once; the page then polls
//     aws.login_status every awsSSOPollEvery until an end state, and done
//     re-checks the row as the SSO flow does. The code never shows on the page
//     after it is sent. esc while the code is asked for stops the sign-in
//     without sending anything.
//   - Errors read as sentences: aws_cli_old names the AWS CLI, aws_no_console
//     names account_id, a failure of aws_console_identity names the IAM user.

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/usecase"
)

const (
	tuiConsoleURL  = "https://us-east-2.signin.aws.amazon.com/v1/authorize?response_type=code&client_id=arn%3Aaws%3Asignin%3A%3A%3Adevtools%2Fcross-device&state=6f2b1c4e&scope=openid"
	tuiConsoleCode = "c3RhdGU9cXJMcyZjb2RlPUFRSURCQVVHQndnSg=="
)

// consoleModel is one row for profile dev on regent0. sso adds the SSO facts.
func consoleModel(sso bool) AWSCredentialsModel {
	del := &config.AWSDelegation{Profile: "dev", SourceProfile: "dev", SyncCredentials: true, AccountID: "420259807815",
		Regions: []string{"us-east-2"}}
	if sso {
		del.SSOStartURL, del.SSORegion, del.SSOAccountID = "https://d-1.awsapps.com/start", "us-east-2", "420259807815"
	}
	m := NewAWSCredentialsModel(&config.Config{}, nil)
	m.localNames = nil
	m.entries = []awsHostEntry{{key: "k1", userAtHost: "code@regent0", remoteProfile: "dev", status: awsCredStatusExpired,
		del: del, remote: config.Remote{Name: "regent0", Host: "regent0", User: "code"}}}
	return m
}

func consoleLoginJSON(state, failure string) json.RawMessage {
	login := map[string]any{"login_id": "c1", "profile": "dev", "method": "console", "state": state, "failure": failure}
	if state == "awaiting_code" {
		login["verification_uri"] = tuiConsoleURL
		login["expires_at"] = "2099-01-01T00:00:00Z"
	}
	b, _ := json.Marshal(map[string]any{"type": "aws_login", "login": login})
	return b
}

// consoleServe answers like serve: awaiting_code until the code arrives, then
// verifying, then the given end state.
type consoleServe struct {
	f        *fakeAWSLoginRPC
	end      string
	failure  string
	startErr error
}

func newConsoleServe(t *testing.T, end, failure string) *consoleServe {
	t.Helper()
	s := &consoleServe{end: end, failure: failure}
	codeSent := false
	s.f = &fakeAWSLoginRPC{answer: func(method string) (json.RawMessage, error) {
		switch method {
		case "aws.login_start":
			if s.startErr != nil {
				return nil, s.startErr
			}
			return consoleLoginJSON("awaiting_code", ""), nil
		case "aws.login_code":
			codeSent = true
			return consoleLoginJSON("verifying", ""), nil
		case "aws.login_status":
			if codeSent {
				return consoleLoginJSON(s.end, s.failure), nil
			}
			return consoleLoginJSON("awaiting_code", ""), nil
		}
		return nil, errors.New("unexpected " + method)
	}}
	s.f.install(t)
	return s
}

func (s *consoleServe) callsOf(method string) []map[string]string {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	var out []map[string]string
	for i, c := range s.f.calls {
		if c != method {
			continue
		}
		b, _ := json.Marshal(s.f.params[i])
		var p map[string]string
		_ = json.Unmarshal(b, &p)
		out = append(out, p)
	}
	return out
}

// driveConsole runs cmd, feeds every message it yields back to the model, and repeats
// with the commands those produce until done(m) holds or rounds run out. It
// stops before running the commands that follow done, so a finished sign-in's
// row re-check never reaches ssh.
func driveConsole(t *testing.T, m AWSCredentialsModel, cmd tea.Cmd, rounds int, done func(AWSCredentialsModel) bool) AWSCredentialsModel {
	t.Helper()
	for i := 0; i < rounds && cmd != nil && !done(m); i++ {
		var next []tea.Cmd
		for _, msg := range runSSOCmd(cmd) {
			var c tea.Cmd
			m, c = feedSSO(t, m, msg)
			if c != nil {
				next = append(next, c)
			}
		}
		cmd = tea.Batch(next...)
	}
	if !done(m) {
		t.Fatalf("condition not reached after %d rounds; view:\n%s", rounds, m.viewString())
	}
	return m
}

// asksForCode reports whether the page shows the code input, which names the
// CLI's own term, "authorization code".
func asksForCode(m AWSCredentialsModel) bool {
	return strings.Contains(strings.ToLower(m.viewString()), "authorization code")
}

// startConsole presses L (and c when the row also has SSO facts) and drives
// the start until the page asks for the code.
func startConsole(t *testing.T, m AWSCredentialsModel, sso bool) AWSCredentialsModel {
	t.Helper()
	m, cmd := feedSSO(t, m, pressKey("L"))
	if sso {
		if cmd != nil {
			t.Fatal("L on a row with both methods must ask first, not start")
		}
		view := strings.ToLower(m.viewString())
		if !strings.Contains(view, "console") || !strings.Contains(view, "sso") {
			t.Fatalf("the method question must name SSO and console:\n%s", m.viewString())
		}
		m, cmd = feedSSO(t, m, pressKey("c"))
	}
	if cmd == nil {
		t.Fatal("no console sign-in started")
	}
	return driveConsole(t, m, cmd, 3, func(m AWSCredentialsModel) bool { return asksForCode(m) && m.Busy() })
}

func TestConsoleLoginTypedCodeFlow(t *testing.T) {
	opened := stubBrowser(t)
	s := newConsoleServe(t, "done", "")
	m := startConsole(t, consoleModel(true), true)

	starts := s.callsOf("aws.login_start")
	if len(starts) != 1 || starts[0]["profile"] != "dev" || starts[0]["method"] != "console" {
		t.Fatalf("login_start params = %v, want profile dev method console", starts)
	}
	if len(*opened) != 1 || (*opened)[0] != tuiConsoleURL {
		t.Fatalf("browser opened %v, want the verification_uri once", *opened)
	}
	view := m.viewString()
	if !strings.Contains(view, "SignInLocalDevelopmentAccess") {
		t.Errorf("the code step must name SignInLocalDevelopmentAccess:\n%s", view)
	}
	if !m.SSOPolling() {
		t.Error("a sign-in waiting for its code must count as running, so esc reaches the page")
	}

	// Every key goes to the input, including page keys such as r, c, s and L.
	for _, r := range tuiConsoleCode {
		m, _ = feedSSO(t, m, pressRune(r))
	}
	if n := len(s.callsOf("aws.login_code")); n != 0 {
		t.Fatalf("login_code sent %d times before enter", n)
	}
	if n := len(s.callsOf("aws.login_start")); n != 1 {
		t.Fatalf("typing started %d more sign-ins", n-1)
	}

	m, cmd := feedSSO(t, m, pressKey("enter"))
	if cmd == nil {
		t.Fatal("enter did not send the code")
	}
	m = driveConsole(t, m, cmd, 6, func(m AWSCredentialsModel) bool { return m.entries[0].status == awsCredStatusChecking })
	if m.SSOPolling() {
		t.Error("a done sign-in must stop polling")
	}
	codes := s.callsOf("aws.login_code")
	if len(codes) != 1 || codes[0]["login_id"] != "c1" || codes[0]["code"] != tuiConsoleCode {
		t.Fatalf("login_code params = %v, want login_id c1 and the typed code once", codes)
	}
	if len(s.callsOf("aws.login_status")) == 0 {
		t.Fatal("the page never polled aws.login_status after the code")
	}
	if m.entries[0].status != awsCredStatusChecking {
		t.Errorf("row status = %v, want a re-check after done", m.entries[0].status)
	}
	view = m.viewString()
	if strings.Contains(view, tuiConsoleCode) || strings.Contains(m.message, tuiConsoleCode) {
		t.Fatalf("the code shows after it was sent:\n%s", view)
	}
	if !strings.Contains(view, "signed in") {
		t.Errorf("the page must say signed in:\n%s", view)
	}

	// A second enter sends nothing.
	_, cmd = feedSSO(t, m, pressKey("enter"))
	runSSOCmd(cmd)
	if n := len(s.callsOf("aws.login_code")); n != 1 {
		t.Errorf("login_code sent %d times, want 1", n)
	}
}

func TestConsoleLoginPastedCode(t *testing.T) {
	stubBrowser(t)
	s := newConsoleServe(t, "done", "")
	m := startConsole(t, consoleModel(false), false)
	m, _ = feedSSO(t, m, tea.PasteMsg{Content: tuiConsoleCode + "\n"})
	m, cmd := feedSSO(t, m, pressKey("enter"))
	if cmd == nil {
		t.Fatal("enter after a paste did not send the code")
	}
	m = driveConsole(t, m, cmd, 6, func(m AWSCredentialsModel) bool { return m.entries[0].status == awsCredStatusChecking })
	codes := s.callsOf("aws.login_code")
	if len(codes) != 1 || codes[0]["code"] != tuiConsoleCode {
		t.Fatalf("login_code params = %v, want the pasted code without the newline", codes)
	}
	if strings.Contains(m.viewString(), tuiConsoleCode) {
		t.Fatal("the pasted code shows after it was sent")
	}
}

func TestConsoleOnlyRowStartsConsoleAtOnce(t *testing.T) {
	stubBrowser(t)
	s := newConsoleServe(t, "done", "")
	startConsole(t, consoleModel(false), false)
	if starts := s.callsOf("aws.login_start"); len(starts) != 1 || starts[0]["method"] != "console" {
		t.Fatalf("login_start params = %v, want method console", starts)
	}
}

func TestConsoleMethodChoiceSSO(t *testing.T) {
	stubBrowser(t)
	f := &fakeAWSLoginRPC{answer: func(string) (json.RawMessage, error) { return loginJSON("pending", ""), nil }}
	f.install(t)
	m, cmd := feedSSO(t, consoleModel(true), pressKey("L"))
	if cmd != nil {
		t.Fatal("L with both methods must ask first")
	}
	_, cmd = feedSSO(t, m, pressKey("s"))
	if _, ok := firstOf[awsSSOStartedMsg](runSSOCmd(cmd)); !ok {
		t.Fatal("s did not start the SSO sign-in")
	}
	b, _ := json.Marshal(f.params[0])
	var p map[string]string
	_ = json.Unmarshal(b, &p)
	if p["profile"] != "dev" || (p["method"] != "" && p["method"] != "sso") {
		t.Fatalf("SSO login_start params = %v", p)
	}
}

func TestConsoleMethodChoiceEsc(t *testing.T) {
	f := &fakeAWSLoginRPC{answer: func(string) (json.RawMessage, error) { return nil, errors.New("no call expected") }}
	f.install(t)
	m, cmd := feedSSO(t, consoleModel(true), pressKey("L"))
	if cmd != nil {
		t.Fatal("L with both methods must ask first")
	}
	m, cmd = feedSSO(t, m, pressKey("esc"))
	if cmd != nil || m.Busy() {
		t.Fatal("esc on the method question must start nothing")
	}
	// The question is gone: c no longer answers it.
	if _, cmd = feedSSO(t, m, pressKey("c")); cmd != nil {
		runSSOCmd(cmd)
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls = %v, want none", f.calls)
	}
}

func TestConsoleEscWhileAskingForCode(t *testing.T) {
	stubBrowser(t)
	s := newConsoleServe(t, "done", "")
	m := startConsole(t, consoleModel(false), false)
	for _, r := range tuiConsoleCode[:6] {
		m, _ = feedSSO(t, m, pressRune(r))
	}
	m, _ = feedSSO(t, m, pressKey("esc"))
	if m.Busy() || m.SSOPolling() {
		t.Fatal("esc must stop the console sign-in")
	}
	m, cmd := feedSSO(t, m, pressKey("enter"))
	runSSOCmd(cmd)
	if n := len(s.callsOf("aws.login_code")); n != 0 {
		t.Fatalf("login_code sent %d times after esc", n)
	}
	if strings.Contains(m.viewString(), tuiConsoleCode[:6]) {
		t.Errorf("the partial code still shows after esc:\n%s", m.viewString())
	}
}

func TestConsoleLoginErrorsAreReadable(t *testing.T) {
	stubBrowser(t)
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"cli old", &usecase.RPCError{Code: "aws_cli_old", Message: "aws cli 2.31.0 is older than 2.32.0"}, "AWS CLI"},
		{"no console", &usecase.RPCError{Code: "aws_no_console", Message: "profile has no account_id"}, "account_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newConsoleServe(t, "done", "")
			s.startErr = tc.err
			m, cmd := feedSSO(t, consoleModel(false), pressKey("L"))
			m = driveConsole(t, m, cmd, 2, func(m AWSCredentialsModel) bool {
				return len(s.callsOf("aws.login_start")) == 1 && !m.Busy()
			})
			if !strings.Contains(m.viewString(), tc.want) {
				t.Fatalf("view lacks %q:\n%s", tc.want, m.viewString())
			}
		})
	}
	t.Run("identity refused", func(t *testing.T) {
		s := newConsoleServe(t, "failed", "aws_console_identity")
		m := startConsole(t, consoleModel(false), false)
		m, _ = feedSSO(t, m, tea.PasteMsg{Content: tuiConsoleCode})
		m, cmd := feedSSO(t, m, pressKey("enter"))
		m = driveConsole(t, m, cmd, 6, func(m AWSCredentialsModel) bool {
			return len(s.callsOf("aws.login_status")) > 0 && !m.SSOPolling()
		})
		if len(s.callsOf("aws.login_code")) != 1 {
			t.Fatal("the code was not sent")
		}
		if !strings.Contains(m.viewString(), "IAM user") {
			t.Fatalf("an identity failure must name the IAM user:\n%s", m.viewString())
		}
	})
}
