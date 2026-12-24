// Package awsconsole signs a host into AWS with console credentials: serve
// drives `aws login --remote` in a pty it owns, checks that the identity is an
// IAM user of the delegation's account, then mints its own region-locked
// credentials with assume-role and renews them until the login ends
// (docs/specs/aws-console-login.md, D1-D5).
//
// The sign-in code and the authorize URL are secrets in transit. Nothing here
// logs or records screen text, the code or the URL.
package awsconsole

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	pty "github.com/creack/pty/v2"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
)

// Login states.
const (
	StatePending      = "pending"
	StateAwaitingCode = "awaiting_code"
	StateVerifying    = "verifying"
	StateMinting      = "minting"
	StateDone         = "done"
	StateExpired      = "expired"
	StateFailed       = "failed"
)

// Failure codes, set only with StateFailed.
const (
	FailureIdentity = "aws_console_identity" // root, a role, or another account
	FailureCLI      = "cli_failed"           // aws login ended non-zero
	FailureMint     = "mint_failed"          // assume-role refused
	FailureWrite    = "write_failed"         // host credentials not written
)

const (
	// CodeTimeout is how long a login waits for the code.
	CodeTimeout = 10 * time.Minute
	// RefreshBefore is how long before expiry the refresher mints again.
	RefreshBefore = 10 * time.Minute
	// MaxMintSeconds caps assume-role's DurationSeconds (role chaining limit).
	MaxMintSeconds = 3600
	// SessionMax is a console session's longest life.
	SessionMax = 12 * time.Hour

	minMintSeconds = 900
	startURLWait   = 30 * time.Second
	identityWait   = 60 * time.Second
	logoutWait     = 30 * time.Second
	ptyCols        = 512
	ptyRows        = 50
	maxScreen      = 64 << 10
	loginPrefix    = "aiman-login-"
)

// Event kinds for Options.OnEvent.
const (
	EventMinted = "minted"
	EventEnded  = "ended"
)

// Ended reasons.
const (
	ReasonLogout      = "logout"
	ReasonMintFailed  = "mint_failed"
	ReasonWriteFailed = "write_failed"
	ReasonReplaced    = "replaced"
	ReasonExpired     = "expired"
)

var (
	// ErrCLI means the aws CLI could not be run or ended before the sign-in URL.
	ErrCLI = errors.New("awsconsole: aws login failed")
	// ErrNoSession means the profile has no live console session.
	ErrNoSession = errors.New("awsconsole: no live console session")
	// ErrNotFound means no login has that id.
	ErrNotFound = errors.New("awsconsole: login not found")
	// ErrNotAwaitingCode means the login is not waiting for its code.
	ErrNotAwaitingCode = errors.New("awsconsole: login is not waiting for a code")
	// ErrNoConsole means the delegation cannot sign in with console credentials.
	ErrNoConsole = errors.New("awsconsole: delegation has no account id")
	// ErrBadCode means the code is empty or spans lines.
	ErrBadCode = errors.New("awsconsole: the code is not one line")
)

// Delegation is one delegated profile as the console sign-in needs it.
type Delegation struct {
	Profile, AccountID, RoleName string
	Regions                      []string
	SessionPolicy, ConsoleRegion string
	// SessionPolicyARN is the customer managed session policy every mint
	// names; when set it replaces the inline and region policies.
	SessionPolicyARN string
	// ConsoleUser is the only IAM user a sign-in may use; empty means
	// awsdelegation.DefaultSigninUserName.
	ConsoleUser string
}

// Login is one sign-in, safe to show: it never holds the code.
type Login struct {
	ID, Profile, State, Failure string
	VerificationURI             string    // the authorize URL the CLI printed
	ExpiresAt                   time.Time // when awaiting_code ends
}

// Session is a signed-in console session whose host profile is being renewed.
type Session struct {
	Profile             string
	EndsAt              time.Time // console session end, at most SessionMax after sign-in
	CredentialsExpireAt time.Time // the host profile's current expiry
}

// AssumeRoleInput is one sts assume-role call made with the login profile.
type AssumeRoleInput struct {
	RoleARN, SessionName, Policy string
	// PolicyARNs are managed session policies; when set Policy is empty.
	PolicyARNs      []string
	DurationSeconds int
}

// Event reports a mint or the end of a console session. It holds no secret.
type Event struct {
	Kind, Profile, Reason string
	ExpiresAt             time.Time
}

// Writer stores minted credentials in the host credentials file.
type Writer interface {
	WriteHostCredentials(profile string, creds *awsdelegation.SessionCredentials) error
}

// Options wires a Manager. Only Writer is required.
type Options struct {
	Home       string        // serve's home; the login cache is <Home>/.aiman/aws-login-cache
	AWSPath    func() string // the aws binary (P0's installer)
	Identity   func(ctx context.Context, loginProfile string) (account, arn string, err error)
	AssumeRole func(ctx context.Context, loginProfile string, in AssumeRoleInput) (*awsdelegation.SessionCredentials, error)
	Writer     Writer
	OnEvent    func(Event)
	Now        func() time.Time
	// After waits for CodeTimeout and for the next refresh, nothing else.
	After func(time.Duration) <-chan time.Time
	// Replaced reports whether the host profile no longer holds the credentials
	// serve minted (a laptop push wrote it), given their expiry. Nil means never.
	Replaced func(profile string, minted time.Time) bool
	// PolicyARNs answers a profile's managed session policies at mint time.
	// Every mint asks it, so a policy serve adopts after Start or Resume
	// applies at the next mint. An empty answer, or a nil func, leaves the
	// delegation's own SessionPolicyARN.
	PolicyARNs func(profile string) []string
}

// Manager runs console sign-ins and their refreshers.
type Manager struct {
	opts   Options
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu       sync.Mutex
	closed   bool
	logins   map[string]*login
	active   map[string]*login // profile -> login not yet in an end state
	sessions map[string]*session
}

type login struct {
	id, profile  string
	loginProfile string
	d            Delegation

	// guarded by Manager.mu
	state, failure string
	uri            string
	expiresAt      time.Time
	signedIn       time.Time
	codeSent       bool

	cmd      *exec.Cmd
	ptmx     *os.File
	urlReady chan struct{} // closed once the URL is parsed or the login ended
	done     chan struct{} // closed on an end state
}

type session struct {
	d            Delegation
	loginProfile string
	endsAt       time.Time
	expires      time.Time
	stop         chan struct{}
	stopOnce     sync.Once
	ended        bool
}

// New returns a Manager. Close stops it.
func New(o Options) *Manager {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.After == nil {
		o.After = time.After
	}
	if o.AWSPath == nil {
		o.AWSPath = func() string { return "aws" }
	}
	m := &Manager{
		opts:     o,
		logins:   map[string]*login{},
		active:   map[string]*login{},
		sessions: map[string]*session{},
	}
	if o.Identity == nil || o.AssumeRole == nil {
		cli := CLI{Home: o.Home, AWSPath: o.AWSPath}
		if o.Identity == nil {
			m.opts.Identity = cli.Identity
		}
		if o.AssumeRole == nil {
			m.opts.AssumeRole = cli.AssumeRole
		}
	}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	return m
}

// LoginProfile is the AWS CLI profile the sign-in for a host profile uses.
func LoginProfile(profile string) string { return loginPrefix + profile }

// Start signs in a delegation. It returns once the CLI has printed the sign-in
// URL. A second Start for a profile with a login in progress returns that login.
func (m *Manager) Start(ctx context.Context, d Delegation) (Login, error) {
	if _, err := awsdelegation.RoleARNFromParts(d.AccountID, d.RoleName); err != nil || d.Profile == "" {
		return Login{}, ErrNoConsole
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Login{}, fmt.Errorf("%w: closed", ErrCLI)
	}
	if l, ok := m.active[d.Profile]; ok {
		v := l.view()
		m.mu.Unlock()
		return v, nil
	}
	l := &login{
		id: newID(), profile: d.Profile, loginProfile: LoginProfile(d.Profile), d: d,
		state: StatePending, urlReady: make(chan struct{}), done: make(chan struct{}),
	}
	m.logins[l.id] = l
	m.active[d.Profile] = l
	m.mu.Unlock()

	if err := m.spawn(l); err != nil {
		m.mu.Lock()
		m.finishLocked(l, StateFailed, FailureCLI)
		delete(m.logins, l.id)
		m.mu.Unlock()
		return Login{}, fmt.Errorf("%w: %v", ErrCLI, err)
	}
	m.wg.Add(1)
	go m.run(l)

	timer := time.NewTimer(startURLWait)
	defer timer.Stop()
	select {
	case <-l.urlReady:
	case <-ctx.Done():
		m.kill(l)
		return Login{}, ctx.Err()
	case <-timer.C:
		m.kill(l)
		return Login{}, fmt.Errorf("%w: no sign-in URL", ErrCLI)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if l.uri == "" {
		delete(m.logins, l.id)
		return Login{}, ErrCLI
	}
	return l.view(), nil
}

// SubmitCode hands the sign-in code to the CLI once. The code is never stored.
func (m *Manager) SubmitCode(id, code string) (Login, error) {
	code = strings.TrimSpace(code)
	if code == "" || strings.ContainsAny(code, "\r\n") {
		return Login{}, ErrBadCode
	}
	m.mu.Lock()
	l, ok := m.logins[id]
	if !ok {
		m.mu.Unlock()
		return Login{}, ErrNotFound
	}
	if l.state != StateAwaitingCode || l.codeSent {
		m.mu.Unlock()
		return Login{}, ErrNotAwaitingCode
	}
	l.codeSent = true
	l.state = StateVerifying
	l.uri = ""
	ptmx := l.ptmx
	v := l.view()
	m.mu.Unlock()

	if _, err := ptmx.Write([]byte(code + "\n")); err != nil {
		m.mu.Lock()
		m.finishLocked(l, StateFailed, FailureCLI)
		v = l.view()
		m.mu.Unlock()
		m.kill(l)
	}
	return v, nil
}

// Status returns a login's current view.
func (m *Manager) Status(id string) (Login, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.logins[id]
	if !ok {
		return Login{}, false
	}
	return l.view(), true
}

// Sessions lists the signed-in console sessions, by profile.
func (m *Manager) Sessions() []Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Session, 0, len(m.sessions))
	for p, s := range m.sessions {
		out = append(out, Session{Profile: p, EndsAt: s.endsAt, CredentialsExpireAt: s.expires})
	}
	slices.SortFunc(out, func(a, b Session) int { return strings.Compare(a.Profile, b.Profile) })
	return out
}

// Logout ends a profile's console session or sign-in in progress and logs the
// CLI out. The host profile keeps its credentials until they expire.
func (m *Manager) Logout(ctx context.Context, profile string) error {
	m.mu.Lock()
	l := m.active[profile]
	s := m.sessions[profile]
	m.mu.Unlock()
	if l != nil {
		m.mu.Lock()
		m.finishLocked(l, StateFailed, FailureCLI)
		m.mu.Unlock()
		m.kill(l)
	}
	if s != nil {
		m.endSession(s, ReasonLogout)
	}
	return m.runLogout(ctx, LoginProfile(profile))
}

// Close stops every sign-in and refresher. Sessions stay recorded, so a later
// Resume can pick them up.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	var live []*login
	for _, l := range m.active {
		live = append(live, l)
	}
	m.mu.Unlock()
	m.cancel()
	for _, l := range live {
		m.kill(l)
	}
	m.wg.Wait()
}

func (l *login) view() Login {
	return Login{
		ID: l.id, Profile: l.profile, State: l.state, Failure: l.failure,
		VerificationURI: l.uri, ExpiresAt: l.expiresAt,
	}
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// finishLocked moves a login to an end state unless it already has one.
func (m *Manager) finishLocked(l *login, state, failure string) {
	switch l.state {
	case StateDone, StateExpired, StateFailed:
		return
	}
	l.state, l.failure = state, failure
	l.uri = ""
	if m.active[l.profile] == l {
		delete(m.active, l.profile)
	}
	select {
	case <-l.done:
	default:
		close(l.done)
	}
	select {
	case <-l.urlReady:
	default:
		close(l.urlReady)
	}
}

func (m *Manager) kill(l *login) {
	if l.cmd != nil && l.cmd.Process != nil {
		_ = l.cmd.Process.Kill()
	}
}

// ---- the child ----

var stripEnv = map[string]bool{
	"AWS_ACCESS_KEY_ID": true, "AWS_SECRET_ACCESS_KEY": true, "AWS_SESSION_TOKEN": true,
	"AWS_SECURITY_TOKEN": true, "AWS_PROFILE": true, "AWS_DEFAULT_PROFILE": true,
	"AWS_ROLE_ARN": true, "AWS_WEB_IDENTITY_TOKEN_FILE": true, "AWS_CREDENTIAL_EXPIRATION": true,
	"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI": true, "AWS_CONTAINER_CREDENTIALS_FULL_URI": true,
	"AWS_CONTAINER_AUTHORIZATION_TOKEN": true, "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE": true,
	"AWS_LOGIN_CACHE_DIRECTORY": true, "AWS_CLI_AGENT_TOOLKIT_HINT_DISABLED": true,
}

func cacheDir(home string) string { return filepath.Join(home, ".aiman", "aws-login-cache") }

// childEnv is the environment of every aws process serve starts for a console
// sign-in: no credential variables, its own login cache.
func childEnv(home string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if stripEnv[k] || k == "TERM" || k == "AWS_PAGER" {
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"TERM=dumb",
		"AWS_PAGER=",
		"AWS_LOGIN_CACHE_DIRECTORY="+cacheDir(home),
		"AWS_CLI_AGENT_TOOLKIT_HINT_DISABLED=true",
	)
}

func ensureCache(home string) error {
	dir := cacheDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700) //nolint:gosec // G302: a directory needs the search bit; 0700 is owner only
}

func signInRegion(d Delegation) string {
	if r := strings.TrimSpace(d.ConsoleRegion); r != "" {
		return r
	}
	for _, r := range d.Regions {
		if r = strings.TrimSpace(r); r != "" {
			return r
		}
	}
	return "us-east-1"
}

func (m *Manager) spawn(l *login) error {
	region := signInRegion(l.d)
	if err := ensureCache(m.opts.Home); err != nil {
		return fmt.Errorf("login cache: %w", err)
	}
	if err := ensureProfileRegion(configPath(m.opts.Home), l.loginProfile, region); err != nil {
		return fmt.Errorf("login profile: %w", err)
	}
	// AWSPath is the aws binary serve installed or found; the arguments are fixed flags and a profile name serve built.
	cmd := exec.Command(m.opts.AWSPath(), "login", "--remote", "--profile", l.loginProfile, //nolint:gosec // G204: binary and arguments are serve's own
		"--region", region, "--no-cli-pager", "--color", "off", "--no-cli-auto-prompt")
	cmd.Env = childEnv(m.opts.Home)
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: ptyCols, Rows: ptyRows})
	if err != nil {
		return err
	}
	l.cmd, l.ptmx = cmd, ptmx
	return nil
}

const codePromptMarker = "Enter the authorization code"

// run reads the child's screen until it ends, then verifies and mints.
func (m *Manager) run(l *login) {
	defer m.wg.Done()
	defer l.ptmx.Close()
	var screen, scan string
	buf := make([]byte, 4096)
	for {
		n, err := l.ptmx.Read(buf)
		if n > 0 {
			chunk := string(buf[:n])
			screen += chunk
			if len(screen) > maxScreen {
				screen = screen[len(screen)-maxScreen:]
			}
			scan += chunk
			if len(scan) > maxScreen {
				scan = scan[len(scan)-maxScreen:]
			}
			screen = m.parseURL(l, screen)
			if strings.Contains(scan, "(y/n):") {
				if m.urlParsed(l) {
					_, _ = l.ptmx.Write([]byte("y\n"))
				}
				scan = ""
			}
		}
		if err != nil {
			break
		}
	}
	status := 0
	if err := l.cmd.Wait(); err != nil {
		status = -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			status = ee.ExitCode()
		}
	}
	m.afterExit(l, status)
}

func (m *Manager) urlParsed(l *login) bool {
	select {
	case <-l.urlReady:
		return true
	default:
		return false
	}
}

// parseURL looks for the URL between the CLI's "visit" line and the code
// prompt. Whitespace inside it is a terminal wrap and is dropped.
func (m *Manager) parseURL(l *login, screen string) string {
	if m.urlParsed(l) {
		return ""
	}
	end := strings.Index(screen, codePromptMarker)
	if end < 0 {
		return screen
	}
	start := strings.Index(screen, "https://")
	if start < 0 || start > end {
		return screen
	}
	uri := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, screen[start:end])
	m.mu.Lock()
	if l.state != StatePending {
		m.mu.Unlock()
		return ""
	}
	l.uri = uri
	l.state = StateAwaitingCode
	l.expiresAt = m.opts.Now().Add(CodeTimeout)
	wait := m.opts.After(CodeTimeout)
	close(l.urlReady)
	m.mu.Unlock()
	m.wg.Add(1)
	go m.codeTimeout(l, wait)
	return ""
}

func (m *Manager) codeTimeout(l *login, wait <-chan time.Time) {
	defer m.wg.Done()
	select {
	case <-wait:
	case <-l.done:
		return
	case <-m.ctx.Done():
		return
	}
	m.mu.Lock()
	expired := l.state == StateAwaitingCode
	if expired {
		m.finishLocked(l, StateExpired, "")
	}
	m.mu.Unlock()
	if expired {
		m.kill(l)
	}
}

func (m *Manager) afterExit(l *login, status int) {
	m.mu.Lock()
	state := l.state
	if state == StatePending || state == StateAwaitingCode {
		m.finishLocked(l, StateFailed, FailureCLI)
	} else if state == StateVerifying && status != 0 {
		m.finishLocked(l, StateFailed, FailureCLI)
	}
	cont := state == StateVerifying && status == 0
	if cont {
		l.signedIn = m.opts.Now()
	}
	m.mu.Unlock()
	if !cont {
		return
	}
	m.verifyAndMint(l)
}

func (m *Manager) fail(l *login, failure string) {
	m.mu.Lock()
	m.finishLocked(l, StateFailed, failure)
	m.mu.Unlock()
}

func (m *Manager) verifyAndMint(l *login) {
	ctx, cancel := context.WithTimeout(m.ctx, identityWait)
	account, arn, err := m.opts.Identity(ctx, l.loginProfile)
	cancel()
	if m.ctx.Err() != nil {
		return
	}
	if err != nil || !identityOK(l.d, account, arn) {
		m.fail(l, FailureIdentity)
		lctx, lcancel := context.WithTimeout(m.ctx, logoutWait)
		_ = m.runLogout(lctx, l.loginProfile)
		lcancel()
		return
	}
	m.mu.Lock()
	if l.state != StateVerifying {
		m.mu.Unlock()
		return
	}
	l.state = StateMinting
	endsAt := l.signedIn.Add(SessionMax)
	m.mu.Unlock()

	creds, failure := m.mint(m.ctx, l.d, l.loginProfile, endsAt)
	if failure != "" {
		m.fail(l, failure)
		return
	}
	s := &session{d: l.d, loginProfile: l.loginProfile, endsAt: endsAt, expires: creds.Expiration, stop: make(chan struct{})}
	m.mu.Lock()
	if l.state != StateMinting || m.closed {
		m.mu.Unlock()
		return
	}
	old := m.sessions[l.profile]
	m.sessions[l.profile] = s
	m.finishLocked(l, StateDone, "")
	m.persistLocked()
	m.wg.Add(1)
	m.mu.Unlock()
	if old != nil {
		m.endSession(old, ReasonReplaced)
	}
	m.emit(Event{Kind: EventMinted, Profile: l.profile, ExpiresAt: creds.Expiration})
	go m.refresh(s)
}

// mint assumes the delegation's role from the login profile and writes the
// credentials to the host file. The failure is one of the Failure constants.
func (m *Manager) mint(ctx context.Context, d Delegation, loginProfile string, endsAt time.Time) (*awsdelegation.SessionCredentials, string) {
	arn, err := awsdelegation.RoleARNFromParts(d.AccountID, d.RoleName)
	if err != nil {
		return nil, FailureMint
	}
	var policy string
	policyARNs := m.policyARNs(d)
	if len(policyARNs) == 0 {
		if policy = d.SessionPolicy; policy == "" {
			policy = awsdelegation.BuildRegionPolicy(d.Regions)
		}
	}
	if policy == "" && len(policyARNs) == 0 {
		// Without a policy the minted profile would not be region-locked.
		return nil, FailureMint
	}
	dur := MaxMintSeconds
	if rem := int(endsAt.Sub(m.opts.Now()).Seconds()); rem < dur {
		dur = rem
	}
	if dur < minMintSeconds {
		return nil, FailureMint
	}
	in := AssumeRoleInput{RoleARN: arn, SessionName: sessionName(d.Profile), Policy: policy, PolicyARNs: policyARNs, DurationSeconds: dur}
	creds, err := m.opts.AssumeRole(ctx, loginProfile, in)
	if err != nil && strings.Contains(err.Error(), "DurationSeconds") && dur > minMintSeconds {
		in.DurationSeconds = minMintSeconds
		creds, err = m.opts.AssumeRole(ctx, loginProfile, in)
	}
	if err != nil || creds == nil || creds.AccessKeyID == "" {
		return nil, FailureMint
	}
	if creds.Expiration.IsZero() {
		creds.Expiration = m.opts.Now().Add(time.Duration(in.DurationSeconds) * time.Second)
	}
	if err := m.opts.Writer.WriteHostCredentials(d.Profile, creds); err != nil {
		return nil, FailureWrite
	}
	return creds, ""
}

// policyARNs is the managed session policy one mint names: the resolver's
// answer, else the delegation's own ARN, else none.
func (m *Manager) policyARNs(d Delegation) []string {
	if m.opts.PolicyARNs != nil {
		if arns := m.opts.PolicyARNs(d.Profile); len(arns) > 0 {
			return arns
		}
	}
	if a := strings.TrimSpace(d.SessionPolicyARN); a != "" {
		return []string{a}
	}
	return nil
}

var badSessionChars = regexp.MustCompile(`[^\w+=,.@-]`)

func sessionName(profile string) string {
	n := "aiman-console-" + badSessionChars.ReplaceAllString(profile, "_")
	if len(n) > 64 {
		n = n[:64]
	}
	return n
}

// refresh mints again RefreshBefore the credentials expire until the session
// ends, a mint fails, or the host profile is replaced.
func (m *Manager) refresh(s *session) {
	defer m.wg.Done()
	for {
		m.mu.Lock()
		wait := s.expires.Sub(m.opts.Now()) - RefreshBefore
		m.mu.Unlock()
		if wait < 0 {
			wait = 0
		}
		select {
		case <-m.ctx.Done():
			return
		case <-s.stop:
			return
		case <-m.opts.After(wait):
		}
		select {
		case <-s.stop:
			return
		case <-m.ctx.Done():
			return
		default:
		}
		m.mu.Lock()
		minted := s.expires
		m.mu.Unlock()
		if m.opts.Replaced != nil && m.opts.Replaced(s.d.Profile, minted) {
			m.endSession(s, ReasonReplaced)
			return
		}
		creds, failure := m.mint(m.ctx, s.d, s.loginProfile, s.endsAt)
		if m.ctx.Err() != nil {
			return
		}
		switch failure {
		case "":
		case FailureWrite:
			m.endSession(s, ReasonWriteFailed)
			return
		default:
			if !s.endsAt.After(m.opts.Now().Add(minMintSeconds * time.Second)) {
				m.endSession(s, ReasonExpired)
			} else {
				m.endSession(s, ReasonMintFailed)
			}
			return
		}
		m.mu.Lock()
		if s.ended {
			m.mu.Unlock()
			return
		}
		s.expires = creds.Expiration
		m.persistLocked()
		m.mu.Unlock()
		m.emit(Event{Kind: EventMinted, Profile: s.d.Profile, ExpiresAt: creds.Expiration})
	}
}

// Refresh mints profile's credentials again now with the refresh loop's
// request, writes them and returns the new expiry.
func (m *Manager) Refresh(ctx context.Context, profile string) (time.Time, error) {
	m.mu.Lock()
	s := m.sessions[profile]
	m.mu.Unlock()
	if s == nil {
		return time.Time{}, ErrNoSession
	}
	creds, failure := m.mint(ctx, s.d, s.loginProfile, s.endsAt)
	if failure != "" {
		return time.Time{}, fmt.Errorf("awsconsole: refresh %s: %s", profile, failure)
	}
	m.mu.Lock()
	if s.ended {
		m.mu.Unlock()
		return time.Time{}, ErrNoSession
	}
	s.expires = creds.Expiration
	m.persistLocked()
	m.mu.Unlock()
	m.emit(Event{Kind: EventMinted, Profile: profile, ExpiresAt: creds.Expiration})
	return creds.Expiration, nil
}

// endSession stops a session's refresher and reports why.
// EndSession ends profile's session with reason. A profile with no session is
// left alone.
func (m *Manager) EndSession(profile, reason string) {
	m.mu.Lock()
	s := m.sessions[profile]
	m.mu.Unlock()
	if s != nil {
		m.endSession(s, reason)
	}
}

func (m *Manager) endSession(s *session, reason string) {
	m.mu.Lock()
	if s.ended {
		m.mu.Unlock()
		return
	}
	s.ended = true
	if m.sessions[s.d.Profile] == s {
		delete(m.sessions, s.d.Profile)
	}
	s.stopOnce.Do(func() { close(s.stop) })
	m.persistLocked()
	m.mu.Unlock()
	m.emit(Event{Kind: EventEnded, Profile: s.d.Profile, Reason: reason})
}

func (m *Manager) emit(e Event) {
	if m.opts.OnEvent != nil {
		m.opts.OnEvent(e)
	}
}

func (m *Manager) runLogout(ctx context.Context, loginProfile string) error {
	ctx, cancel := context.WithTimeout(ctx, logoutWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.opts.AWSPath(), "logout", "--profile", loginProfile, "--no-cli-pager") //nolint:gosec // G204: binary and arguments are serve's own
	cmd.Env = childEnv(m.opts.Home)
	if err := cmd.Run(); err != nil {
		log.Printf("aws console: aws logout failed")
		return fmt.Errorf("%w: logout", ErrCLI)
	}
	return nil
}

// identityOK reports whether account and arn name the dedicated sign-in user
// of d: arn:aws:iam::<account>:user/[path/]<name>. Any other IAM user, an admin
// included, may not hold a host session.
func identityOK(d Delegation, account, arn string) bool {
	if account != d.AccountID {
		return false
	}
	name := strings.TrimSpace(d.ConsoleUser)
	if name == "" {
		name = awsdelegation.DefaultSigninUserName
	}
	rest, ok := strings.CutPrefix(arn, "arn:aws:iam::"+d.AccountID+":user/")
	if !ok || rest == "" {
		return false
	}
	return rest[strings.LastIndex(rest, "/")+1:] == name
}

// logoutQuietly ends a login profile's CLI session; a failure is only logged
// by runLogout.
func (m *Manager) logoutQuietly(loginProfile string) {
	ctx, cancel := context.WithTimeout(m.ctx, logoutWait)
	defer cancel()
	_ = m.runLogout(ctx, loginProfile)
}
