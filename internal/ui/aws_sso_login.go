package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/bouwerp/aiman/internal/awslogin"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/server"
	"github.com/bouwerp/aiman/internal/usecase"
)

const (
	// awsSSOStartTimeout outlasts serve's own limit on aws.login_start, so the
	// laptop never gives up on a start serve is still finishing.
	awsSSOStartTimeout = server.AWSLoginStartTimeout + 15*time.Second
	// awsSSOStatusTimeout bounds one aws.login_status round trip.
	awsSSOStatusTimeout = 30 * time.Second
	// awsSSOPollEvery is the pause between one status answer and the next call.
	awsSSOPollEvery = 2 * time.Second
)

// awsLoginRPC calls one aws.* method on a remote's agent API. Tests replace it.
var awsLoginRPC = func(ctx context.Context, r config.Remote, method string, params any) (json.RawMessage, error) {
	return usecase.ServeRPC(ctx, dialRemoteSSH(r), method, params)
}

// openSSOBrowser opens the Identity Center approval page. Tests replace it.
var openSSOBrowser = func(u string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	cmd := exec.Command(name, u) //nolint:gosec // G204: an https URL serve returned, checked by safeSSOURL
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// awsLoginWire is serve's aws_login result. Only aws.login_start fills the
// user code and the approval URL.
type awsLoginWire struct {
	LoginID                 string `json:"login_id"`
	Profile                 string `json:"profile"`
	State                   string `json:"state"`
	Failure                 string `json:"failure"`
	ExpiresAt               string `json:"expires_at"`
	UserCode                string `json:"user_code"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	VerificationURI         string `json:"verification_uri"`
	ExpiresIn               int    `json:"expires_in"`
}

// awsSSOLogin is one device sign-in on one row. A finished one stays only to
// show its outcome until the next L on that row.
type awsSSOLogin struct {
	seq       int
	host      string
	profile   string
	loginID   string
	userCode  string
	url       string
	state     string
	expiresAt time.Time
	// lastErr is a transient status error; polling goes on.
	lastErr string
	done    bool
	note    string
	// method is awsMethodConsole for a console sign-in, else SSO. code is the
	// typed authorization code until it is sent; it is never logged or shown.
	method   string
	code     string
	codeSent bool
}

// awsSSOStartedMsg is the answer to aws.login_start.
type awsSSOStartedMsg struct {
	key   string
	seq   int
	login awsLoginWire
	err   error
}

// awsSSOPollMsg says the pause before the next status call is over.
type awsSSOPollMsg struct {
	key string
	seq int
}

// awsSSOStatusMsg is the answer to aws.login_status.
type awsSSOStatusMsg struct {
	key   string
	seq   int
	login awsLoginWire
	err   error
}

// ssoFactsMissing reports whether the laptop entry lacks an SSO fact serve
// needs for a device sign-in.
func ssoFactsMissing(d *config.AWSDelegation) bool {
	return d == nil || strings.TrimSpace(d.SSOStartURL) == "" ||
		strings.TrimSpace(d.SSORegion) == "" || strings.TrimSpace(d.SSOAccountID) == ""
}

// ssoProfile is the profile name serve knows the delegation by.
func ssoProfile(e awsHostEntry) string {
	if e.del != nil && strings.TrimSpace(e.del.Profile) != "" {
		return strings.TrimSpace(e.del.Profile)
	}
	return e.remoteProfile
}

// ssoRunning counts sign-ins still starting or polling.
func (m AWSCredentialsModel) ssoRunning() int {
	n := 0
	for _, l := range m.ssoLogins {
		if !l.done {
			n++
		}
	}
	return n
}

// SSOPolling reports whether a sign-in is running, so the dashboard hands esc
// to this page to stop it instead of leaving.
func (m AWSCredentialsModel) SSOPolling() bool { return m.ssoRunning() > 0 }

// startSSOLogin starts serve's device sign-in for the selected row.
func (m AWSCredentialsModel) startSSOLogin() (AWSCredentialsModel, tea.Cmd) {
	if m.cursor >= len(m.entries) {
		return m, nil
	}
	e := m.entries[m.cursor]
	if ssoFactsMissing(e.del) {
		host := e.remote.Name
		if host == "" {
			host = e.userAtHost
		}
		m.message = fmt.Sprintf("no SSO facts: add sso_start_url, sso_region, sso_account_id to this delegation (or run aiman aws permission-set-apply --remote %s)", host)
		return m, nil
	}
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
	m.ssoLogins[e.key] = &awsSSOLogin{seq: seq, host: e.userAtHost, profile: profile, state: "starting"}
	key, remote := e.key, e.remote
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), awsSSOStartTimeout)
		defer cancel()
		login, err := callAWSLogin(ctx, remote, "aws.login_start", map[string]string{"profile": profile})
		return awsSSOStartedMsg{key: key, seq: seq, login: login, err: err}
	}
}

// callAWSLogin calls one aws.login_* method and decodes its aws_login answer.
func callAWSLogin(ctx context.Context, remote config.Remote, method string, params any) (awsLoginWire, error) {
	raw, err := awsLoginRPC(ctx, remote, method, params)
	if err != nil {
		return awsLoginWire{}, err
	}
	var out struct {
		Login awsLoginWire `json:"login"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return awsLoginWire{}, fmt.Errorf("%s: decode: %w", method, err)
	}
	return out.Login, nil
}

func ssoStatusCmd(key string, seq int, remote config.Remote, loginID string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), awsSSOStatusTimeout)
		defer cancel()
		login, err := callAWSLogin(ctx, remote, "aws.login_status", map[string]string{"login_id": loginID})
		return awsSSOStatusMsg{key: key, seq: seq, login: login, err: err}
	}
}

func ssoPollAfter(key string, seq int) tea.Cmd {
	return tea.Tick(awsSSOPollEvery, func(time.Time) tea.Msg { return awsSSOPollMsg{key: key, seq: seq} })
}

// safeSSOURL accepts only an absolute https URL.
func safeSSOURL(u string) bool {
	p, err := url.Parse(u)
	return err == nil && p.Scheme == "https" && p.Host != ""
}

// ssoErrText turns a start error into the line the row shows.
func ssoErrText(err error) string {
	if errors.Is(err, usecase.ErrRPCUnsupported) {
		return "this host's aiman cannot start an AWS sign-in; update the host from the Agent API page"
	}
	var rpcErr *usecase.RPCError
	if errors.As(err, &rpcErr) {
		switch rpcErr.Code {
		case server.CodeAWSNoSSO:
			return "serve has no SSO facts for this profile; press c on the Agent API page to push the config"
		case server.CodeAWSRateLimited:
			return "too many AWS sign-ins; try again in a few minutes"
		case server.CodeUnavailable:
			return "serve cannot sign in: " + rpcErr.Message
		case server.CodeInvalidParams:
			return "serve refused the sign-in: " + rpcErr.Message
		case server.CodeNotFound:
			return "serve no longer knows this sign-in"
		}
	}
	return err.Error()
}

// ssoTerminal reports whether a login state is an end state.
func ssoTerminal(state string) bool {
	switch state {
	case awslogin.StateDone, awslogin.StateDenied, awslogin.StateExpired, awslogin.StateFailed:
		return true
	}
	return false
}

// liveSSOLogin returns the running login a message belongs to, or nil for a
// stale message (a login stopped, finished or replaced since).
func (m AWSCredentialsModel) liveSSOLogin(key string, seq int) *awsSSOLogin {
	l, ok := m.ssoLogins[key]
	if !ok || l.seq != seq || l.done {
		return nil
	}
	return l
}

// updateSSO handles the sign-in messages.
func (m AWSCredentialsModel) updateSSO(msg tea.Msg) (AWSCredentialsModel, tea.Cmd) {
	switch msg := msg.(type) {
	case awsSSOStartedMsg:
		l := m.liveSSOLogin(msg.key, msg.seq)
		if l == nil {
			return m, nil
		}
		if msg.err != nil {
			if t, ok := consoleErrText(msg.err); ok {
				return m.finishSSO(l, "✗ AWS sign-in did not start: "+t)
			}
			return m.finishSSO(l, "✗ AWS sign-in did not start: "+ssoErrText(msg.err))
		}
		l.loginID = msg.login.LoginID
		l.userCode = msg.login.UserCode
		l.url = msg.login.VerificationURIComplete
		if l.method == awsMethodConsole {
			l.url = msg.login.VerificationURI
		}
		l.state = msg.login.State
		l.expiresAt = ssoExpiry(msg.login, time.Now())
		if ssoTerminal(l.state) {
			return m.endSSO(msg.key, l, msg.login)
		}
		cmds := []tea.Cmd{ssoPollAfter(msg.key, msg.seq)}
		if l.method != awsMethodConsole && safeSSOURL(l.url) {
			u := l.url
			cmds = append(cmds, func() tea.Msg { _ = openSSOBrowser(u); return nil })
		}
		return m, tea.Batch(cmds...)

	case awsSSOPollMsg:
		l := m.liveSSOLogin(msg.key, msg.seq)
		if l == nil {
			return m, nil
		}
		if !l.expiresAt.IsZero() && time.Now().After(l.expiresAt) {
			return m.finishSSO(l, fmt.Sprintf("✗ AWS sign-in for %s [%s] expired before it was approved.", l.host, l.profile))
		}
		e := m.entryByKey(msg.key)
		if e == nil {
			return m.finishSSO(l, "AWS sign-in stopped: the row is gone.")
		}
		return m, ssoStatusCmd(msg.key, msg.seq, e.remote, l.loginID)

	case awsSSOStatusMsg:
		l := m.liveSSOLogin(msg.key, msg.seq)
		if l == nil {
			return m, nil
		}
		if msg.err != nil {
			var rpcErr *usecase.RPCError
			if errors.As(msg.err, &rpcErr) && rpcErr.Code == server.CodeNotFound {
				return m.finishSSO(l, fmt.Sprintf("AWS sign-in for %s [%s] is no longer on the host; press L to start again.", l.host, l.profile))
			}
			l.lastErr = msg.err.Error()
			return m, ssoPollAfter(msg.key, msg.seq)
		}
		l.lastErr = ""
		l.state = msg.login.State
		if ssoTerminal(l.state) {
			return m.endSSO(msg.key, l, msg.login)
		}
		return m, ssoPollAfter(msg.key, msg.seq)
	}
	return m, nil
}

// endSSO settles a login serve reported in an end state. A finished sign-in
// re-checks the row, so it shows the new credentials.
func (m AWSCredentialsModel) endSSO(key string, l *awsSSOLogin, login awsLoginWire) (AWSCredentialsModel, tea.Cmd) {
	switch login.State {
	case awslogin.StateDone:
		m, _ = m.finishSSO(l, fmt.Sprintf("✓ signed in: %s [%s] — verifying…", l.host, l.profile))
		var recheck []awsHostEntry
		for i := range m.entries {
			if m.entries[i].key == key {
				m.entries[i].status = awsCredStatusChecking
				m.entries[i].err = nil
				recheck = append(recheck, m.entries[i])
			}
		}
		return m, m.checkEntriesCmd(recheck)
	case awslogin.StateDenied:
		return m.finishSSO(l, fmt.Sprintf("✗ AWS sign-in for %s [%s] was denied in the browser.", l.host, l.profile))
	case awslogin.StateExpired:
		return m.finishSSO(l, fmt.Sprintf("✗ AWS sign-in for %s [%s] expired before it was approved.", l.host, l.profile))
	default:
		why := consoleFailureText(login.Failure)
		if why == "" {
			why = "see the serve log"
		}
		return m.finishSSO(l, fmt.Sprintf("✗ AWS sign-in for %s [%s] failed: %s", l.host, l.profile, why))
	}
}

// finishSSO ends polling for a login and records its outcome, which the page
// shows under the table until the next L on that row.
func (m AWSCredentialsModel) finishSSO(l *awsSSOLogin, note string) (AWSCredentialsModel, tea.Cmd) {
	l.done = true
	l.note = note
	return m, nil
}

// stopSSOPolling stops every running sign-in on the laptop side. serve's own
// login runs on until its code expires, so an approval still writes credentials.
func (m AWSCredentialsModel) stopSSOPolling() AWSCredentialsModel {
	for _, l := range m.ssoLogins {
		if !l.done {
			m, _ = m.finishSSO(l, fmt.Sprintf("Stopped watching the AWS sign-in for %s [%s]; an approval still lands on the host — press c to re-check.", l.host, l.profile))
		}
	}
	return m
}

// ssoExpiry is when the user code stops working.
func ssoExpiry(l awsLoginWire, now time.Time) time.Time {
	if t, err := time.Parse(time.RFC3339, l.ExpiresAt); err == nil {
		return t
	}
	if l.ExpiresIn > 0 {
		return now.Add(time.Duration(l.ExpiresIn) * time.Second)
	}
	return time.Time{}
}

// ssoLines renders the sign-in lines under the table.
func (m AWSCredentialsModel) ssoLines() []string {
	var out []string
	for _, e := range m.entries {
		l, ok := m.ssoLogins[e.key]
		if !ok {
			continue
		}
		if l.done {
			out = append(out, l.note)
			continue
		}
		if l.loginID == "" {
			out = append(out, fmt.Sprintf("AWS sign-in %s [%s]: starting…", l.host, l.profile))
			continue
		}
		if l.method == awsMethodConsole {
			out = append(out, l.consoleLines()...)
			continue
		}
		line := fmt.Sprintf("AWS sign-in %s [%s]: Code %s · %s", l.host, l.profile, l.userCode, ssoStateText(l.state))
		if !l.expiresAt.IsZero() {
			line += fmt.Sprintf(" · code expires in %s", time.Until(l.expiresAt).Round(time.Second))
		}
		out = append(out, line)
		if l.url != "" {
			out = append(out, "  "+l.url)
		}
		if l.lastErr != "" {
			out = append(out, "  last check failed: "+l.lastErr)
		}
	}
	return out
}

func ssoStateText(state string) string {
	switch state {
	case awslogin.StatePending:
		return "waiting for approval"
	case awslogin.StateApproved, awslogin.StateMinting:
		return "approved, writing credentials"
	}
	return state
}

// lastSSONote is the newest finished sign-in's outcome, for a toast when it
// ended while the page was closed.
func (m AWSCredentialsModel) lastSSONote() string {
	best := -1
	note := ""
	for _, l := range m.ssoLogins {
		if l.done && l.seq > best {
			best, note = l.seq, l.note
		}
	}
	return note
}
