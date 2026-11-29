package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/bouwerp/aiman/internal/usecase"
)

const (
	awsMethodSSO     = "sso"
	awsMethodConsole = "console"

	// awsCodeTimeout bounds one aws.login_code round trip.
	awsCodeTimeout = 30 * time.Second

	consoleStateAwaitingCode = "awaiting_code"
	consoleStateVerifying    = "verifying"
	consoleStateMinting      = "minting"
)

// awsCodeSentMsg is the answer to aws.login_code. It never carries the code.
type awsCodeSentMsg struct {
	key   string
	seq   int
	login awsLoginWire
	err   error
}

// consoleCapable reports whether the row's laptop delegation has an account id.
func (e awsHostEntry) consoleCapable() bool {
	return e.del != nil && strings.TrimSpace(e.del.AccountID) != ""
}

func (e awsHostEntry) ssoCapable() bool { return !ssoFactsMissing(e.del) }

// askingMethod reports whether the SSO or console question is open.
func (m AWSCredentialsModel) askingMethod() bool { return m.methodAskKey != "" }

// askingCode returns the console login whose code input is open.
func (m AWSCredentialsModel) askingCode() *awsSSOLogin {
	for _, l := range m.ssoLogins {
		if !l.done && l.method == awsMethodConsole && l.state == consoleStateAwaitingCode && !l.codeSent && l.loginID != "" {
			return l
		}
	}
	return nil
}

// startLogin is L: pick SSO or console from what the row supports.
func (m AWSCredentialsModel) startLogin() (AWSCredentialsModel, tea.Cmd) {
	if m.cursor >= len(m.entries) {
		return m, nil
	}
	e := m.entries[m.cursor]
	switch {
	case e.consoleCapable() && e.ssoCapable():
		if l, ok := m.ssoLogins[e.key]; ok && !l.done {
			return m.startSSOLogin()
		}
		m.methodAskKey = e.key
		return m, nil
	case e.consoleCapable():
		return m.startConsoleLogin()
	}
	return m.startSSOLogin()
}

// updateMethodAsk handles keys while the method question is open.
func (m AWSCredentialsModel) updateMethodAsk(msg tea.KeyMsg) (AWSCredentialsModel, tea.Cmd) {
	switch msg.String() {
	case "s":
		m.methodAskKey = ""
		return m.startSSOLogin()
	case "c":
		m.methodAskKey = ""
		return m.startConsoleLogin()
	case "u":
		m.methodAskKey = ""
		return m.startSetup()
	case "esc":
		m.methodAskKey = ""
	}
	return m, nil
}

// startConsoleLogin starts serve's console sign-in for the selected row.
func (m AWSCredentialsModel) startConsoleLogin() (AWSCredentialsModel, tea.Cmd) {
	e := m.entries[m.cursor]
	if l, ok := m.ssoLogins[e.key]; ok && !l.done {
		m.message = fmt.Sprintf("A sign-in for %s [%s] is already running.", e.userAtHost, e.remoteProfile)
		return m, nil
	}
	if m.ssoLogins == nil {
		m.ssoLogins = map[string]*awsSSOLogin{}
	}
	m.ssoSeq++
	seq := m.ssoSeq
	profile := ssoProfile(e)
	m.ssoLogins[e.key] = &awsSSOLogin{seq: seq, host: e.userAtHost, profile: profile, state: "starting", method: awsMethodConsole}
	key, remote := e.key, e.remote
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), awsSSOStartTimeout)
		defer cancel()
		login, err := callAWSLogin(ctx, remote, "aws.login_start", map[string]string{"profile": profile, "method": awsMethodConsole})
		if err == nil && safeSSOURL(login.VerificationURI) {
			_ = openSSOBrowser(login.VerificationURI)
		}
		return awsSSOStartedMsg{key: key, seq: seq, login: login, err: err}
	}
}

// updateCodeInput handles keys while the code input is open.
func (m AWSCredentialsModel) updateCodeInput(l *awsSSOLogin, msg tea.KeyMsg) (AWSCredentialsModel, tea.Cmd) {
	switch msg.String() {
	case "esc":
		return m.stopSSOPolling(), nil
	case "enter":
		code := strings.TrimSpace(l.code)
		if code == "" {
			return m, nil
		}
		e := m.entryByKey(m.keyOf(l))
		if e == nil {
			return m.finishSSO(l, "AWS sign-in stopped: the row is gone.")
		}
		l.code, l.codeSent = "", true
		l.state = consoleStateVerifying
		key, seq, remote, id := e.key, l.seq, e.remote, l.loginID
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), awsCodeTimeout)
			defer cancel()
			login, err := callAWSLogin(ctx, remote, "aws.login_code", map[string]string{"login_id": id, "code": code})
			return awsCodeSentMsg{key: key, seq: seq, login: login, err: err}
		}
	case "backspace":
		if r := []rune(l.code); len(r) > 0 {
			l.code = string(r[:len(r)-1])
		}
		return m, nil
	}
	if t := msg.Key().Text; t != "" {
		l.code += t
	}
	return m, nil
}

// pasteCode appends a paste to the open code input.
func (m AWSCredentialsModel) pasteCode(l *awsSSOLogin, content string) AWSCredentialsModel {
	l.code += strings.Join(strings.Fields(content), "")
	return m
}

func (m AWSCredentialsModel) keyOf(l *awsSSOLogin) string {
	for k, v := range m.ssoLogins {
		if v == l {
			return k
		}
	}
	return ""
}

// updateCodeSent handles the answer to aws.login_code.
func (m AWSCredentialsModel) updateCodeSent(msg awsCodeSentMsg) (AWSCredentialsModel, tea.Cmd) {
	l := m.liveSSOLogin(msg.key, msg.seq)
	if l == nil {
		return m, nil
	}
	if msg.err != nil {
		return m.finishSSO(l, fmt.Sprintf("✗ AWS sign-in for %s [%s]: the code was not accepted: %s", l.host, l.profile, ssoErrText(msg.err)))
	}
	if msg.login.State != "" {
		l.state = msg.login.State
	}
	if ssoTerminal(l.state) {
		return m.endSSO(msg.key, l, msg.login)
	}
	return m, ssoPollAfter(msg.key, msg.seq)
}

// consoleFailureText turns a console failure code into a sentence.
func consoleFailureText(code string) string {
	if code == "aws_console_identity" {
		return "the code signed in as someone other than the dedicated IAM user for this account; only that IAM user may sign in"
	}
	return code
}

// consoleErrText maps console-specific start errors; ok is false for others.
func consoleErrText(err error) (string, bool) {
	var rpcErr *usecase.RPCError
	if !errors.As(err, &rpcErr) {
		return "", false
	}
	switch rpcErr.Code {
	case "aws_cli_old":
		return "the AWS CLI on the host is missing or too old for console sign-in; serve installs it, so retry shortly (" + rpcErr.Message + ")", true
	case "aws_no_console":
		return "this profile has no account_id, which console sign-in needs; add account_id to the delegation", true
	}
	return "", false
}

// consoleLines renders the console sign-in under the table.
func (l *awsSSOLogin) consoleLines() []string {
	line := fmt.Sprintf("AWS console sign-in %s [%s]: %s", l.host, l.profile, consoleStateText(l.state))
	out := []string{line}
	if l.url != "" && !l.codeSent {
		out = append(out, "  "+l.url)
	}
	if l.state == consoleStateAwaitingCode && !l.codeSent {
		out = append(out,
			"  Sign in in the browser as the IAM user (it needs the SignInLocalDevelopmentAccess permission), then paste the authorization code:",
			"  authorization code: "+strings.Repeat("•", len([]rune(l.code)))+"▏",
			"  enter sends the code  •  esc stops")
	}
	if l.lastErr != "" {
		out = append(out, "  last check failed: "+l.lastErr)
	}
	return out
}

func consoleStateText(state string) string {
	switch state {
	case consoleStateAwaitingCode:
		return "waiting for the authorization code"
	case consoleStateVerifying:
		return "verifying the code"
	case consoleStateMinting:
		return "writing credentials"
	}
	return state
}
