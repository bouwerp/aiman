package awsconsole

// Acceptance test for P1b of docs/specs/aws-console-login.md: serve drives
// `aws login --remote` as a state machine pinned to a real transcript (D1),
// accepts only an IAM user in the delegation's account (D2), mints its own
// region-locked profile with assume-role for at most an hour (D3), never shows
// the sign-in code (D4) and renews the profile 10 minutes before it expires.
//
// The fake aws is a bash script built from testdata/*.transcript, which records
// the CLI's real output and prompts (see the header of
// testdata/aws-login-remote-reauth.transcript for the sources).
//
// API this test fixes:
//
//	const (
//		StatePending      = "pending"
//		StateAwaitingCode = "awaiting_code"
//		StateVerifying    = "verifying"
//		StateMinting      = "minting"
//		StateDone         = "done"
//		StateExpired      = "expired"
//		StateFailed       = "failed"
//	)
//	// Failure codes, set only with StateFailed.
//	const (
//		FailureIdentity = "aws_console_identity" // root, a role, or another account
//		FailureCLI      = "cli_failed"           // aws login ended non-zero
//		FailureMint     = "mint_failed"          // assume-role refused
//		FailureWrite    = "write_failed"         // host credentials not written
//	)
//	const CodeTimeout = 10 * time.Minute    // awaiting_code -> expired
//	const RefreshBefore = 10 * time.Minute  // re-mint this long before expiry
//	const MaxMintSeconds = 3600             // assume-role DurationSeconds cap
//	const SessionMax = 12 * time.Hour       // a console session's longest life
//	// Event kinds for Options.OnEvent.
//	const (EventMinted = "minted"; EventEnded = "ended")
//	// Ended reasons.
//	const (ReasonLogout = "logout"; ReasonMintFailed = "mint_failed")
//	var ErrCLI, ErrNotFound, ErrNotAwaitingCode, ErrNoConsole error
//
//	type Delegation struct {
//		Profile, AccountID, RoleName string
//		Regions                      []string
//		SessionPolicy, ConsoleRegion string
//	}
//	type Login struct {
//		ID, Profile, State, Failure string
//		VerificationURI             string    // the authorize URL the CLI printed
//		ExpiresAt                   time.Time // when awaiting_code ends
//	}
//	type Session struct {
//		Profile             string
//		EndsAt              time.Time // console session end, at most SessionMax after sign-in
//		CredentialsExpireAt time.Time // the host profile's current expiry
//	}
//	type AssumeRoleInput struct {
//		RoleARN, SessionName, Policy string
//		DurationSeconds              int
//	}
//	type Event struct {
//		Kind, Profile, Reason string
//		ExpiresAt             time.Time
//	}
//	type Writer interface {
//		WriteHostCredentials(profile string, creds *awsdelegation.SessionCredentials) error
//	}
//	type Options struct {
//		Home       string        // serve's home; the login cache is <Home>/.aiman/aws-login-cache
//		AWSPath    func() string // the aws binary (P0's installer)
//		Identity   func(ctx context.Context, loginProfile string) (account, arn string, err error)
//		AssumeRole func(ctx context.Context, loginProfile string, in AssumeRoleInput) (*awsdelegation.SessionCredentials, error)
//		Writer     Writer
//		OnEvent    func(Event)
//		Now        func() time.Time
//		// After waits for CodeTimeout and for the next refresh, nothing else.
//		After func(time.Duration) <-chan time.Time
//	}
//	func New(Options) *Manager
//	func (*Manager) Start(ctx context.Context, d Delegation) (Login, error) // returns once the URL is parsed
//	func (*Manager) SubmitCode(id, code string) (Login, error)
//	func (*Manager) Status(id string) (Login, bool)
//	func (*Manager) Logout(ctx context.Context, profile string) error
//	func (*Manager) Sessions() []Session
//	func (*Manager) Close()
//
// The engine runs `<aws> login --remote --profile <login profile> --region
// <console region>` with no AWS credential variables in its environment,
// AWS_LOGIN_CACHE_DIRECTORY=<Home>/.aiman/aws-login-cache and
// AWS_CLI_AGENT_TOOLKIT_HINT_DISABLED=true, writes the code line once, answers
// the y/n prompts, and on logout runs `<aws> logout --profile <login profile>`.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
)

const (
	consoleAccount = "420259807815"
	consoleRegion  = "us-east-2"
	// consoleURL is what aws-login-remote-*.transcript prints.
	consoleURL = "https://us-east-2.signin.aws.amazon.com/v1/authorize?response_type=code&client_id=arn%3Aaws%3Asignin%3A%3A%3Adevtools%2Fcross-device&state=6f2b1c4e-8d3a-4f5e-9b7a-2c1d0e9f8a7b&code_challenge_method=SHA-256&scope=openid&redirect_uri=https%3A%2F%2Fus-east-2.signin.aws.amazon.com%2Fv1%2Fsessions%2Fconfirmation&code_challenge=qJgOOfaIJd0Isk9Ld3raVdLTLmg8iMxdvbFHBPmBxp4"
	// consoleCode is base64("state=<the URL's state>&code=<auth code>"), the
	// only code the transcripts accept.
	consoleCode = "c3RhdGU9NmYyYjFjNGUtOGQzYS00ZjVlLTliN2EtMmMxZDBlOWY4YTdiJmNvZGU9QVFJREJBVUdCd2dKQ2dzTURRNFBFQkVTRXhRVkZoY1lHUm9iSEIwZUh5QQ=="
	userARN     = "arn:aws:iam::420259807815:user/aiman-signin"
	waitLimit   = 10 * time.Second
)

// ---- transcript and fake aws ----

type step struct {
	op   string // print, input, expect, ask, exit
	text string // print text, prompt, expected value
	name string // input/ask/expect variable
	err  string // expect: error output
	code int    // expect/exit status
}

// readTranscript parses testdata/<name>.
func readTranscript(t *testing.T, name string) []step {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var steps []step
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		op, rest, _ := strings.Cut(line, " ")
		fields := splitFields(t, rest)
		s := step{op: op}
		switch op {
		case "print":
			s.text = fields[0]
		case "input", "ask":
			s.text, s.name = fields[0], fields[1]
		case "expect":
			s.name, s.text, s.err = fields[0], fields[1], fields[2]
			s.code, _ = strconv.Atoi(fields[3])
		case "exit":
			s.code, _ = strconv.Atoi(fields[0])
		default:
			t.Fatalf("%s: unknown directive %q", name, op)
		}
		steps = append(steps, s)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return steps
}

// splitFields splits Go-quoted strings and bare words.
func splitFields(t *testing.T, s string) []string {
	t.Helper()
	var out []string
	for s = strings.TrimSpace(s); s != ""; s = strings.TrimSpace(s) {
		if s[0] == '"' {
			q, err := strconv.QuotedPrefix(s)
			if err != nil {
				t.Fatalf("bad quoted field in %q: %v", s, err)
			}
			v, _ := strconv.Unquote(q)
			out = append(out, v)
			s = s[len(q):]
			continue
		}
		w, rest, _ := strings.Cut(s, " ")
		out = append(out, w)
		s = rest
	}
	return out
}

// wrapURL splits the URL print at column 80, as a CLI writing to a narrow
// terminal would: the URL runs on until the blank line after it.
func wrapURL(steps []step) []step {
	out := slices.Clone(steps)
	for i, s := range out {
		if s.op == "print" && strings.HasPrefix(s.text, "https://") {
			out[i].text = s.text[:80] + "\n" + s.text[80:]
		}
	}
	return out
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

type fakeAWS struct {
	dir  string // records
	path string // the script
}

// newFakeAWS writes a bash script that replays steps for `aws login` and
// answers `aws logout`. It uses only bash builtins, so it runs with any PATH.
// Records under dir: call.* (argv, one per line), env.<sub>.* (export -p),
// pid.<sub>, stdin (name=value per line read).
func newFakeAWS(t *testing.T, steps []step) *fakeAWS {
	t.Helper()
	root := t.TempDir()
	f := &fakeAWS{dir: filepath.Join(root, "rec"), path: filepath.Join(root, "bin", "aws")}
	for _, d := range []string{f.dir, filepath.Dir(f.path)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "#!/bin/bash\nREC=%s\n", shq(f.dir))
	b.WriteString(`printf '%s\n' "$@" > "$REC/call.$$.$RANDOM"
export -p > "$REC/env.$1.$$"
printf '%s' "$$" > "$REC/pid.$1"
rd() { IFS= read -r v || exit 1; v=${v%$'\r'}; }
case "$1" in
logout)
  printf '%s\n' "Removed cached login credentials for profile '$3'. Note, any local developer tools that have already loaded the access token may continue to use it until its expiration. Access tokens expire in 15 minutes."
  exit 0;;
login) ;;
*) printf 'unexpected aws %s\n' "$1" >&2; exit 2;;
esac
`)
	for _, s := range steps {
		switch s.op {
		case "print":
			fmt.Fprintf(&b, "printf '%%s' %s\n", shq(s.text))
		case "input":
			fmt.Fprintf(&b, "printf '%%s' %s; rd; %s=$v; printf '%%s=%%s\\n' %s \"$v\" >> \"$REC/stdin\"\n", shq(s.text), s.name, s.name)
		case "expect":
			fmt.Fprintf(&b, "if [ \"$%s\" != %s ]; then printf '%%s' %s; exit %d; fi\n", s.name, shq(s.text), shq(s.err), s.code)
		case "ask":
			fmt.Fprintf(&b, "while :; do printf '%%s' %s; rd; case \"$v\" in y|Y|yes|YES|n|N|no|NO) break;; esac; done; printf '%%s=%%s\\n' %s \"$v\" >> \"$REC/stdin\"\n", shq(s.text), s.name)
		case "exit":
			fmt.Fprintf(&b, "exit %d\n", s.code)
		}
	}
	if err := os.WriteFile(f.path, []byte(b.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

// stdin is every line the script read, as name=value.
func (f *fakeAWS) stdin() []string {
	b, err := os.ReadFile(filepath.Join(f.dir, "stdin"))
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

// calls lists the argv of every invocation.
func (f *fakeAWS) calls(t *testing.T) [][]string {
	t.Helper()
	names, _ := filepath.Glob(filepath.Join(f.dir, "call.*"))
	var out [][]string
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.Split(strings.TrimRight(string(b), "\n"), "\n"))
	}
	return out
}

func (f *fakeAWS) callsOf(t *testing.T, sub string) [][]string {
	t.Helper()
	var out [][]string
	for _, c := range f.calls(t) {
		if len(c) > 0 && c[0] == sub {
			out = append(out, c)
		}
	}
	return out
}

// env reads the environment of the first <sub> invocation. A variable that is
// exported with no value maps to "".
func (f *fakeAWS) env(t *testing.T, sub string) map[string]string {
	t.Helper()
	names, _ := filepath.Glob(filepath.Join(f.dir, "env."+sub+".*"))
	if len(names) == 0 {
		t.Fatalf("aws %s was never run", sub)
	}
	b, err := os.ReadFile(names[0])
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		rest, ok := strings.CutPrefix(line, "declare -x ")
		if !ok {
			continue
		}
		name, val, hasVal := strings.Cut(rest, "=")
		if hasVal {
			if u, err := strconv.Unquote(val); err == nil {
				val = u
			} else {
				val = strings.Trim(val, `"`)
			}
		}
		env[name] = val
	}
	return env
}

func (f *fakeAWS) pid(t *testing.T, sub string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.dir, "pid."+sub))
	if err != nil {
		t.Fatalf("no pid for aws %s: %v", sub, err)
	}
	p, _ := strconv.Atoi(string(b))
	return p
}

func argValue(argv []string, flag string) string {
	for i, a := range argv {
		if a == flag && i+1 < len(argv) {
			return argv[i+1]
		}
		if v, ok := strings.CutPrefix(a, flag+"="); ok {
			return v
		}
	}
	return ""
}

// ---- clock, identity, mint, writer ----

type wait struct {
	d     time.Duration
	ch    chan time.Time
	fired bool
}

type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	waits []*wait
}

func newClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := &wait{d: d, ch: make(chan time.Time, 1)}
	c.waits = append(c.waits, w)
	return w.ch
}

// pending returns the unfired waits of duration d.
func (c *fakeClock) pending(d time.Duration) []*wait {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*wait
	for _, w := range c.waits {
		if !w.fired && w.d == d {
			out = append(out, w)
		}
	}
	return out
}

func (c *fakeClock) count(d time.Duration) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, w := range c.waits {
		if w.d == d {
			n++
		}
	}
	return n
}

// waitFor returns the first unfired wait of duration d, waiting for the engine
// to ask for it.
func (c *fakeClock) waitFor(t *testing.T, d time.Duration) *wait {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for time.Now().Before(deadline) {
		if ws := c.pending(d); len(ws) > 0 {
			return ws[0]
		}
		time.Sleep(5 * time.Millisecond)
	}
	c.mu.Lock()
	var have []time.Duration
	for _, w := range c.waits {
		have = append(have, w.d)
	}
	c.mu.Unlock()
	t.Fatalf("engine never waited %s (waits: %v)", d, have)
	return nil
}

// fire moves the clock past the wait and releases it.
func (c *fakeClock) fire(w *wait) {
	c.mu.Lock()
	c.now = c.now.Add(w.d)
	w.fired = true
	now := c.now
	c.mu.Unlock()
	w.ch <- now
}

type identityAnswer struct {
	account, arn string
	err          error
}

type assumeCall struct {
	loginProfile string
	in           AssumeRoleInput
}

type writeCall struct {
	profile string
	creds   awsdelegation.SessionCredentials
}

// harness holds the fakes around one Manager.
type harness struct {
	t     *testing.T
	home  string
	aws   *fakeAWS
	clock *fakeClock
	m     *Manager

	mu             sync.Mutex
	identityGate   chan identityAnswer // nil answers identity at once
	identity       identityAnswer
	identityCalls  []string
	identityCalled chan struct{}
	assumeGate     chan struct{} // nil mints at once
	assumeErr      error
	assumeCalls    []assumeCall
	assumeCalled   chan struct{}
	writeErr       error
	writes         []writeCall
	events         []Event
}

func newHarness(t *testing.T, transcript []step) *harness {
	t.Helper()
	h := &harness{
		t:              t,
		home:           t.TempDir(),
		aws:            newFakeAWS(t, transcript),
		clock:          newClock(),
		identity:       identityAnswer{account: consoleAccount, arn: userARN},
		identityCalled: make(chan struct{}, 8),
		assumeCalled:   make(chan struct{}, 8),
	}
	h.m = New(Options{
		Home:    h.home,
		AWSPath: func() string { return h.aws.path },
		Identity: func(ctx context.Context, loginProfile string) (string, string, error) {
			h.mu.Lock()
			h.identityCalls = append(h.identityCalls, loginProfile)
			gate, ans := h.identityGate, h.identity
			h.mu.Unlock()
			h.identityCalled <- struct{}{}
			if gate != nil {
				select {
				case ans = <-gate:
				case <-ctx.Done():
					return "", "", ctx.Err()
				}
			}
			return ans.account, ans.arn, ans.err
		},
		AssumeRole: func(ctx context.Context, loginProfile string, in AssumeRoleInput) (*awsdelegation.SessionCredentials, error) {
			h.mu.Lock()
			h.assumeCalls = append(h.assumeCalls, assumeCall{loginProfile, in})
			gate, err := h.assumeGate, h.assumeErr
			h.mu.Unlock()
			h.assumeCalled <- struct{}{}
			if gate != nil {
				select {
				case <-gate:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if err != nil {
				return nil, err
			}
			return &awsdelegation.SessionCredentials{
				AccessKeyID: "ASIAFAKEMINTED000001", SecretAccessKey: "mintedSecret", SessionToken: "mintedToken",
				Expiration: h.clock.Now().Add(time.Hour),
			}, nil
		},
		Writer:  writerFunc(h.write),
		OnEvent: func(e Event) { h.mu.Lock(); h.events = append(h.events, e); h.mu.Unlock() },
		Now:     h.clock.Now,
		After:   h.clock.After,
	})
	t.Cleanup(h.m.Close)
	return h
}

type writerFunc func(profile string, creds *awsdelegation.SessionCredentials) error

func (f writerFunc) WriteHostCredentials(profile string, creds *awsdelegation.SessionCredentials) error {
	return f(profile, creds)
}

func (h *harness) write(profile string, creds *awsdelegation.SessionCredentials) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.writeErr != nil {
		return h.writeErr
	}
	h.writes = append(h.writes, writeCall{profile, *creds})
	return nil
}

func (h *harness) snapshot() (assumes []assumeCall, writes []writeCall, events []Event, identities []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.assumeCalls), slices.Clone(h.writes), slices.Clone(h.events), slices.Clone(h.identityCalls)
}

func devDelegation() Delegation {
	return Delegation{
		Profile: "dev", AccountID: consoleAccount, RoleName: "TemporaryDelegatedRole",
		Regions: []string{"us-east-2"}, ConsoleRegion: consoleRegion,
	}
}

// awaitState polls Status until the login reaches want. Reaching another end
// state first fails the test.
func (h *harness) awaitState(id, want string) Login {
	h.t.Helper()
	deadline := time.Now().Add(waitLimit)
	var l Login
	for time.Now().Before(deadline) {
		var ok bool
		l, ok = h.m.Status(id)
		if !ok {
			h.t.Fatalf("login %s vanished while waiting for %s", id, want)
		}
		if l.State == want {
			return l
		}
		switch l.State {
		case StateDone, StateExpired, StateFailed:
			h.t.Fatalf("login reached %s (failure %q), want %s", l.State, l.Failure, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatalf("login stayed %s, want %s", l.State, want)
	return l
}

func (h *harness) start(d Delegation) Login {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
	defer cancel()
	l, err := h.m.Start(ctx, d)
	if err != nil {
		h.t.Fatalf("Start: %v", err)
	}
	return l
}

func assertNoCode(t *testing.T, what string, v any) {
	t.Helper()
	s := fmt.Sprintf("%+v %#v", v, v)
	if strings.Contains(s, consoleCode) || strings.Contains(s, strings.TrimRight(consoleCode, "=")) {
		t.Fatalf("%s carries the sign-in code: %s", what, s)
	}
}

func processGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("aws login (pid %d) still runs", pid)
}

// ---- tests ----

func TestConsoleLoginFullFlow(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steps func(*testing.T) []step
		asks  int // y/n prompts in the transcript
	}{
		{"reauth", func(t *testing.T) []step { return readTranscript(t, "aws-login-remote-reauth.transcript") }, 2},
		{"first", func(t *testing.T) []step { return readTranscript(t, "aws-login-remote-first.transcript") }, 0},
		{"wrapped url", func(t *testing.T) []step { return wrapURL(readTranscript(t, "aws-login-remote-reauth.transcript")) }, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE"} {
				t.Setenv(k, "planted-"+strings.ToLower(k))
			}
			h := newHarness(t, tc.steps(t))
			h.identityGate = make(chan identityAnswer)
			h.assumeGate = make(chan struct{})
			startedAt := h.clock.Now()

			l := h.start(devDelegation())
			assertNoCode(t, "Start", l)
			if l.ID == "" || l.Profile != "dev" {
				t.Fatalf("Start = %+v, want an id and profile dev", l)
			}
			if l.State != StateAwaitingCode {
				t.Fatalf("Start state = %q, want %q", l.State, StateAwaitingCode)
			}
			if l.VerificationURI != consoleURL {
				t.Fatalf("VerificationURI =\n%q\nwant\n%q", l.VerificationURI, consoleURL)
			}
			if want := startedAt.Add(CodeTimeout); !l.ExpiresAt.Equal(want) {
				t.Errorf("ExpiresAt = %s, want %s", l.ExpiresAt, want)
			}
			h.clock.waitFor(t, CodeTimeout)
			if got := h.aws.stdin(); len(got) != 0 {
				t.Fatalf("stdin before the code = %v, want nothing", got)
			}

			// The child: aws login --remote --profile <login profile> --region <console region>.
			logins := h.aws.callsOf(t, "login")
			if len(logins) != 1 {
				t.Fatalf("aws login run %d times, want 1", len(logins))
			}
			argv := logins[0]
			if !slices.Contains(argv, "--remote") {
				t.Errorf("argv %v lacks --remote", argv)
			}
			loginProfile := argValue(argv, "--profile")
			if loginProfile == "" || loginProfile == "dev" {
				t.Errorf("--profile = %q, want the engine's own login profile (not the host profile)", loginProfile)
			}
			if got := argValue(argv, "--region"); got != consoleRegion {
				t.Errorf("--region = %q, want %s", got, consoleRegion)
			}
			env := h.aws.env(t, "login")
			for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE"} {
				if v, ok := env[k]; ok {
					t.Errorf("child env carries %s=%q", k, v)
				}
			}
			cache := filepath.Join(h.home, ".aiman", "aws-login-cache")
			if got := env["AWS_LOGIN_CACHE_DIRECTORY"]; got != cache {
				t.Errorf("AWS_LOGIN_CACHE_DIRECTORY = %q, want %q", got, cache)
			}
			if st, err := os.Stat(cache); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
				t.Errorf("login cache %s: %v, mode %v; want a 0700 directory", cache, err, st)
			}
			if got := env["AWS_CLI_AGENT_TOOLKIT_HINT_DISABLED"]; !strings.EqualFold(got, "true") {
				t.Errorf("AWS_CLI_AGENT_TOOLKIT_HINT_DISABLED = %q, want true", got)
			}

			l, err := h.m.SubmitCode(l.ID, consoleCode)
			if err != nil {
				t.Fatalf("SubmitCode: %v", err)
			}
			assertNoCode(t, "SubmitCode", l)
			if l.State != StateVerifying {
				t.Fatalf("SubmitCode state = %q, want %q", l.State, StateVerifying)
			}
			select {
			case <-h.identityCalled:
			case <-time.After(waitLimit):
				t.Fatalf("identity was never checked; stdin %v", h.aws.stdin())
			}
			assertNoCode(t, "Status", h.awaitState(l.ID, StateVerifying))

			// The code went in once; each y/n prompt got one answer, overwrite yes.
			in := h.aws.stdin()
			if len(in) != 1+tc.asks || in[0] != "code="+consoleCode {
				t.Fatalf("stdin = %q, want the code once then %d answers", in, tc.asks)
			}
			if tc.asks > 0 {
				if in[1] != "overwrite=y" && in[1] != "overwrite=yes" {
					t.Errorf("overwrite answer = %q, want y", in[1])
				}
			}
			if _, err := h.m.SubmitCode(l.ID, consoleCode); !errors.Is(err, ErrNotAwaitingCode) {
				t.Errorf("second SubmitCode err = %v, want ErrNotAwaitingCode", err)
			} else {
				assertNoCode(t, "second SubmitCode error", err.Error())
			}

			h.identityGate <- identityAnswer{account: consoleAccount, arn: userARN}
			select {
			case <-h.assumeCalled:
			case <-time.After(waitLimit):
				t.Fatal("assume-role was never called")
			}
			h.awaitState(l.ID, StateMinting)
			close(h.assumeGate)
			done := h.awaitState(l.ID, StateDone)
			assertNoCode(t, "done", done)

			assumes, writes, events, identities := h.snapshot()
			if len(identities) != 1 || identities[0] != loginProfile {
				t.Errorf("Identity asked for %v, want [%s]", identities, loginProfile)
			}
			if len(assumes) != 1 || assumes[0].loginProfile != loginProfile {
				t.Fatalf("AssumeRole calls = %+v, want one for %s", assumes, loginProfile)
			}
			if len(writes) != 1 || writes[0].profile != "dev" || writes[0].creds.AccessKeyID != "ASIAFAKEMINTED000001" {
				t.Fatalf("writes = %+v, want the minted credentials once under dev", writes)
			}
			if len(events) != 1 || events[0].Kind != EventMinted || events[0].Profile != "dev" {
				t.Errorf("events = %+v, want one minted for dev", events)
			}
			assertNoCode(t, "events", events)

			sessions := h.m.Sessions()
			if len(sessions) != 1 || sessions[0].Profile != "dev" {
				t.Fatalf("Sessions = %+v, want dev", sessions)
			}
			now := h.clock.Now()
			if s := sessions[0]; !s.EndsAt.After(now) || s.EndsAt.After(startedAt.Add(SessionMax)) {
				t.Errorf("EndsAt = %s, want after %s and at most %s", s.EndsAt, now, startedAt.Add(SessionMax))
			}
			if !sessions[0].CredentialsExpireAt.Equal(writes[0].creds.Expiration) {
				t.Errorf("CredentialsExpireAt = %s, want %s", sessions[0].CredentialsExpireAt, writes[0].creds.Expiration)
			}

			// The code limit firing after the sign-in changes nothing.
			for _, w := range h.clock.pending(CodeTimeout) {
				h.clock.fire(w)
			}
			time.Sleep(50 * time.Millisecond)
			if got, _ := h.m.Status(l.ID); got.State != StateDone {
				t.Errorf("after the code limit state = %q, want done", got.State)
			}
		})
	}
}

func TestConsoleMintRequest(t *testing.T) {
	for _, tc := range []struct {
		name       string
		d          Delegation
		wantRole   string
		wantPolicy string
	}{
		{
			name:       "region lock",
			d:          devDelegation(),
			wantRole:   "arn:aws:iam::420259807815:role/TemporaryDelegatedRole",
			wantPolicy: awsdelegation.BuildRegionPolicy([]string{"us-east-2"}),
		},
		{
			name:       "default role and own policy",
			d:          Delegation{Profile: "dev", AccountID: consoleAccount, Regions: []string{"eu-west-1"}, SessionPolicy: `{"Version":"2012-10-17","Statement":[]}`, ConsoleRegion: consoleRegion},
			wantRole:   "arn:aws:iam::420259807815:role/" + awsdelegation.DefaultDelegatedRoleName,
			wantPolicy: `{"Version":"2012-10-17","Statement":[]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
			l := h.start(tc.d)
			if _, err := h.m.SubmitCode(l.ID, consoleCode); err != nil {
				t.Fatal(err)
			}
			h.awaitState(l.ID, StateDone)
			assumes, _, _, _ := h.snapshot()
			if len(assumes) != 1 {
				t.Fatalf("AssumeRole calls = %d, want 1", len(assumes))
			}
			in := assumes[0].in
			if in.RoleARN != tc.wantRole {
				t.Errorf("RoleARN = %q, want %q", in.RoleARN, tc.wantRole)
			}
			if in.Policy != tc.wantPolicy {
				t.Errorf("Policy = %q, want %q", in.Policy, tc.wantPolicy)
			}
			if in.DurationSeconds <= 0 || in.DurationSeconds > MaxMintSeconds || MaxMintSeconds > 3600 {
				t.Errorf("DurationSeconds = %d (cap %d), want 1..3600", in.DurationSeconds, MaxMintSeconds)
			}
			if in.SessionName == "" {
				t.Error("SessionName is empty")
			}
		})
	}
}

// Only an IAM user in the delegation's account may sign in (D2). Anything else
// fails, logs the CLI out and mints nothing.
func TestConsoleIdentityRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		ans  identityAnswer
	}{
		{"root", identityAnswer{account: consoleAccount, arn: "arn:aws:iam::420259807815:root"}},
		{"assumed role", identityAnswer{account: consoleAccount, arn: "arn:aws:sts::420259807815:assumed-role/Admin/someone"}},
		{"other account", identityAnswer{account: "111122223333", arn: "arn:aws:iam::111122223333:user/aiman-signin"}},
		{"arn account mismatch", identityAnswer{account: consoleAccount, arn: "arn:aws:iam::111122223333:user/aiman-signin"}},
		{"identity error", identityAnswer{err: errors.New("ExpiredToken")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
			h.identity = tc.ans
			l := h.start(devDelegation())
			if _, err := h.m.SubmitCode(l.ID, consoleCode); err != nil {
				t.Fatal(err)
			}
			got := h.awaitState(l.ID, StateFailed)
			if got.Failure != FailureIdentity {
				t.Errorf("Failure = %q, want %q", got.Failure, FailureIdentity)
			}
			assumes, writes, _, _ := h.snapshot()
			if len(assumes) != 0 || len(writes) != 0 {
				t.Errorf("assume-role %d, writes %d; want none", len(assumes), len(writes))
			}
			loginProfile := argValue(h.aws.callsOf(t, "login")[0], "--profile")
			deadline := time.Now().Add(waitLimit)
			for len(h.aws.callsOf(t, "logout")) == 0 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			logouts := h.aws.callsOf(t, "logout")
			if len(logouts) != 1 || argValue(logouts[0], "--profile") != loginProfile {
				t.Errorf("logouts = %v, want one aws logout --profile %s", logouts, loginProfile)
			}
			if s := h.m.Sessions(); len(s) != 0 {
				t.Errorf("Sessions = %+v, want none", s)
			}
		})
	}
}

func TestConsoleMintAndWriteFailures(t *testing.T) {
	t.Run("assume-role refused", func(t *testing.T) {
		h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
		h.assumeErr = errors.New("AccessDenied: not authorized to perform sts:AssumeRole")
		l := h.start(devDelegation())
		if _, err := h.m.SubmitCode(l.ID, consoleCode); err != nil {
			t.Fatal(err)
		}
		if got := h.awaitState(l.ID, StateFailed); got.Failure != FailureMint {
			t.Errorf("Failure = %q, want %q", got.Failure, FailureMint)
		}
		if _, writes, _, _ := h.snapshot(); len(writes) != 0 {
			t.Errorf("writes = %+v, want none", writes)
		}
		if s := h.m.Sessions(); len(s) != 0 {
			t.Errorf("Sessions = %+v, want none", s)
		}
	})
	t.Run("write failed", func(t *testing.T) {
		h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
		h.writeErr = awsdelegation.ErrCredentialsWrite
		l := h.start(devDelegation())
		if _, err := h.m.SubmitCode(l.ID, consoleCode); err != nil {
			t.Fatal(err)
		}
		if got := h.awaitState(l.ID, StateFailed); got.Failure != FailureWrite {
			t.Errorf("Failure = %q, want %q", got.Failure, FailureWrite)
		}
	})
}

// The refresher mints again RefreshBefore the credentials expire, and stops
// for good when a mint fails.
func TestConsoleRefresherRenewsThenStopsOnMintFailure(t *testing.T) {
	h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
	l := h.start(devDelegation())
	if _, err := h.m.SubmitCode(l.ID, consoleCode); err != nil {
		t.Fatal(err)
	}
	h.awaitState(l.ID, StateDone)
	refreshWait := time.Hour - RefreshBefore

	w := h.clock.waitFor(t, refreshWait)
	h.clock.fire(w)
	deadline := time.Now().Add(waitLimit)
	for {
		_, writes, _, _ := h.snapshot()
		if len(writes) == 2 {
			if !writes[1].creds.Expiration.Equal(h.clock.Now().Add(time.Hour)) {
				t.Errorf("second write expires %s, want %s", writes[1].creds.Expiration, h.clock.Now().Add(time.Hour))
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no second write after the refresh wait; writes %d", len(writes))
		}
		time.Sleep(5 * time.Millisecond)
	}
	if s := h.m.Sessions(); len(s) != 1 || !s[0].CredentialsExpireAt.Equal(h.clock.Now().Add(time.Hour)) {
		t.Errorf("Sessions after renewal = %+v", s)
	}
	_, _, events, _ := h.snapshot()
	if n := countKind(events, EventMinted); n != 2 {
		t.Errorf("minted events = %d, want 2", n)
	}

	// The next mint fails: the session ends and nothing waits to mint again.
	h.mu.Lock()
	h.assumeErr = errors.New("ExpiredToken: the login session ended")
	h.mu.Unlock()
	w = h.clock.waitFor(t, refreshWait)
	before := h.clock.count(refreshWait)
	h.clock.fire(w)
	deadline = time.Now().Add(waitLimit)
	for len(h.m.Sessions()) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("session still listed after a failed mint: %+v", h.m.Sessions())
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if after := h.clock.count(refreshWait); after != before {
		t.Errorf("a refresh was scheduled after the failed mint (%d waits, was %d)", after, before)
	}
	assumes, writes, events, _ := h.snapshot()
	if len(assumes) != 3 || len(writes) != 2 {
		t.Errorf("assume-role %d, writes %d; want 3 and 2", len(assumes), len(writes))
	}
	if e, ok := lastKind(events, EventEnded); !ok || e.Profile != "dev" || e.Reason != ReasonMintFailed {
		t.Errorf("ended event = %+v (found %v), want dev %s", e, ok, ReasonMintFailed)
	}
}

func TestConsoleLogoutStopsRefresher(t *testing.T) {
	h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
	l := h.start(devDelegation())
	if _, err := h.m.SubmitCode(l.ID, consoleCode); err != nil {
		t.Fatal(err)
	}
	h.awaitState(l.ID, StateDone)
	w := h.clock.waitFor(t, time.Hour-RefreshBefore)

	ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
	defer cancel()
	if err := h.m.Logout(ctx, "dev"); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	loginProfile := argValue(h.aws.callsOf(t, "login")[0], "--profile")
	logouts := h.aws.callsOf(t, "logout")
	if len(logouts) != 1 || argValue(logouts[0], "--profile") != loginProfile {
		t.Errorf("logouts = %v, want aws logout --profile %s", logouts, loginProfile)
	}
	if env := h.aws.env(t, "logout"); env["AWS_LOGIN_CACHE_DIRECTORY"] != filepath.Join(h.home, ".aiman", "aws-login-cache") {
		t.Errorf("logout AWS_LOGIN_CACHE_DIRECTORY = %q", env["AWS_LOGIN_CACHE_DIRECTORY"])
	}
	if s := h.m.Sessions(); len(s) != 0 {
		t.Errorf("Sessions after logout = %+v", s)
	}

	h.clock.fire(w)
	time.Sleep(100 * time.Millisecond)
	assumes, writes, events, _ := h.snapshot()
	if len(assumes) != 1 || len(writes) != 1 {
		t.Errorf("after logout: assume-role %d, writes %d; want 1 and 1", len(assumes), len(writes))
	}
	if e, ok := lastKind(events, EventEnded); !ok || e.Reason != ReasonLogout {
		t.Errorf("ended event = %+v (found %v), want reason %s", e, ok, ReasonLogout)
	}
}

func TestConsoleCodeTimeoutExpires(t *testing.T) {
	h := newHarness(t, readTranscript(t, "aws-login-remote-reauth.transcript"))
	l := h.start(devDelegation())
	pid := h.aws.pid(t, "login")
	h.clock.fire(h.clock.waitFor(t, CodeTimeout))
	got := h.awaitState(l.ID, StateExpired)
	if got.Failure != "" {
		t.Errorf("expired Failure = %q, want empty", got.Failure)
	}
	processGone(t, pid)
	if _, err := h.m.SubmitCode(l.ID, consoleCode); err == nil {
		t.Fatal("SubmitCode after expiry succeeded")
	}
	if in := h.aws.stdin(); len(in) != 0 {
		t.Errorf("stdin after expiry = %v, want nothing", in)
	}
}

func TestConsoleWrongCodeFailsWithoutEchoingIt(t *testing.T) {
	const bad = "c3RhdGU9d3Jvbmcmc29kZT1ub3BlLW5vdC10aGUtY29kZQ=="
	h := newHarness(t, readTranscript(t, "aws-login-remote-reauth.transcript"))
	l := h.start(devDelegation())
	l, err := h.m.SubmitCode(l.ID, bad)
	if err != nil {
		t.Fatalf("SubmitCode: %v", err)
	}
	got := h.awaitState(l.ID, StateFailed)
	if got.Failure != FailureCLI {
		t.Errorf("Failure = %q, want %q", got.Failure, FailureCLI)
	}
	for what, v := range map[string]any{"submit": l, "status": got} {
		if s := fmt.Sprintf("%+v", v); strings.Contains(s, bad) {
			t.Errorf("%s view carries the code: %s", what, s)
		}
	}
	if _, _, _, ids := h.snapshot(); len(ids) != 0 {
		t.Errorf("identity checked after a failed login: %v", ids)
	}
}

func TestConsoleStartRefusals(t *testing.T) {
	t.Run("cli ends before the url", func(t *testing.T) {
		h := newHarness(t, readTranscript(t, "aws-login-remote-error.transcript"))
		ctx, cancel := context.WithTimeout(context.Background(), waitLimit)
		defer cancel()
		_, err := h.m.Start(ctx, devDelegation())
		if !errors.Is(err, ErrCLI) {
			t.Fatalf("Start err = %v, want ErrCLI", err)
		}
	})
	t.Run("no account id", func(t *testing.T) {
		h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
		d := devDelegation()
		d.AccountID = ""
		_, err := h.m.Start(context.Background(), d)
		if !errors.Is(err, ErrNoConsole) {
			t.Fatalf("Start err = %v, want ErrNoConsole", err)
		}
		if c := h.aws.calls(t); len(c) != 0 {
			t.Errorf("aws run %v, want nothing", c)
		}
	})
	t.Run("unknown login", func(t *testing.T) {
		h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
		if _, err := h.m.SubmitCode("nope", consoleCode); !errors.Is(err, ErrNotFound) {
			t.Fatalf("SubmitCode err = %v, want ErrNotFound", err)
		}
		if _, ok := h.m.Status("nope"); ok {
			t.Fatal("Status of an unknown id answered ok")
		}
	})
	t.Run("same profile twice", func(t *testing.T) {
		h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
		a := h.start(devDelegation())
		b := h.start(devDelegation())
		if a.ID != b.ID {
			t.Errorf("second Start id %s, want the running login %s", b.ID, a.ID)
		}
		if n := len(h.aws.callsOf(t, "login")); n != 1 {
			t.Errorf("aws login run %d times, want 1", n)
		}
	})
}

func countKind(events []Event, kind string) int {
	n := 0
	for _, e := range events {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

func lastKind(events []Event, kind string) (Event, bool) {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Kind == kind {
			return events[i], true
		}
	}
	return Event{}, false
}
