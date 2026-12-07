//go:build (acceptance_p4a) && (!windows)

// Acceptance tests for intel-feed P4a (docs/specs/intel-feed.md §7.3-7.4). Do not edit: the piece's child must make them pass.

package main

// Seam (settled in §16 of the spec): the CLI is
//
//	func runGoogle(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error
//
// with args after "google", as runSlack takes args after "slack". The laptop
// opens the consent URL through slack.BrowserOpen.

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/slack"
)

const googleConsentURL = "https://accounts.google.com/o/oauth2/v2/auth?client_id=cid.apps.googleusercontent.com&state=s1&redirect_uri=http%3A%2F%2F127.0.0.1%3A43128%2Fgoogle%2Fcallback"

// fakeGoogleSSH is an ssh on PATH. Each call gets a directory under $SSH_LOG
// with its argv in args and its stdin in stdin. "google auth app" prints a
// google_client answer; "google auth login" acts on $SSH_LOGIN: ok prints the
// consent URL to stderr and google_status to stdout, evil prints a foreign
// URL first, fail prints a host error and exits 2.
const fakeGoogleSSH = `#!/bin/sh
n=$(ls "$SSH_LOG" | wc -l)
d="$SSH_LOG/call-$(printf '%02d' $((n + 1)))"
mkdir -p "$d"
for a in "$@"; do printf '%s\n' "$a" >> "$d/args"; last="$a"; done
case "$last" in
*"google auth app"*)
	cat > "$d/stdin"
	printf '{"type":"google_client","client_id":"cid.apps.googleusercontent.com"}\n'
	;;
*"google auth login"*)
	case "$SSH_LOGIN" in
	fail)
		printf '{"error":{"code":"google_unconfigured","message":"google is not set up on this host; run aiman google auth login"}}\n' >&2
		exit 2
		;;
	evil)
		printf 'https://evil.example/phish\n' >&2
		;;
	esac
	printf '%s\n' "$SSH_URL" >&2
	printf '{\n  "type": "google_status",\n  "logged_in": true,\n  "email": "ana@example.com"\n}\n'
	;;
*)
	echo "unexpected remote command: $last" >&2
	exit 99
	;;
esac
`

type googleRemoteRig struct {
	home   string
	log    string
	opened *[]string
}

func newGoogleRemoteRig(t *testing.T, login string) googleRemoteRig {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".aiman"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := "remotes:\n  - name: regent0\n    host: regent0.lan\n    user: code\n    root: /home/code/repos\n"
	if err := os.WriteFile(filepath.Join(home, ".aiman", "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(fakeGoogleSSH), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	r := googleRemoteRig{home: home, log: t.TempDir()}
	t.Setenv("SSH_LOG", r.log)
	t.Setenv("SSH_LOGIN", login)
	t.Setenv("SSH_URL", googleConsentURL)
	prev := slack.BrowserOpen
	var mu sync.Mutex
	opened := []string{}
	r.opened = &opened
	slack.BrowserOpen = func(raw string) error {
		mu.Lock()
		defer mu.Unlock()
		opened = append(opened, raw)
		return nil
	}
	t.Cleanup(func() { slack.BrowserOpen = prev })
	return r
}

type googleSSHCall struct {
	args  []string
	stdin string
}

func (r googleRemoteRig) calls(t *testing.T) []googleSSHCall {
	t.Helper()
	entries, err := os.ReadDir(r.log)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	var calls []googleSSHCall
	for _, n := range names {
		raw, _ := os.ReadFile(filepath.Join(r.log, n, "args"))
		in, _ := os.ReadFile(filepath.Join(r.log, n, "stdin"))
		calls = append(calls, googleSSHCall{args: strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n"), stdin: string(in)})
	}
	return calls
}

func runGoogleCLI(args ...string) (string, string, error) {
	var out, errOut bytes.Buffer
	err := runGoogle(context.Background(), args, strings.NewReader(""), &out, &errOut)
	return out.String(), errOut.String(), err
}

func gPair(args []string, flag, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return true
		}
	}
	return false
}

func TestGoogleRPCAllowlist(t *testing.T) {
	for _, m := range []string{
		"google.status", "google.client_set", "google.auth_start", "google.logout",
		"google.meet_list", "google.meet_transcript", "google.calendar_list",
		"google.drive_search", "google.drive_read", "google.gmail_search", "google.gmail_thread",
	} {
		if !rpcMethods[m] {
			t.Errorf("%s is not on aiman rpc's allowlist", m)
		}
	}
}

func TestGoogleAuthLoginRemote(t *testing.T) {
	r := newGoogleRemoteRig(t, "ok")
	clientJSON := `{"installed":{"client_id":"cid.apps.googleusercontent.com","client_secret":"GOCSPX-secret"}}`
	clientFile := filepath.Join(t.TempDir(), "client.json")
	if err := os.WriteFile(clientFile, []byte(clientJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := runGoogleCLI("auth", "login", "--remote", "regent0", "--client-file", clientFile, "--scopes", "meet,drive", "--timeout", "2m")
	if err != nil {
		t.Fatalf("login: %v\nstderr: %s", err, errOut)
	}
	calls := r.calls(t)
	if len(calls) != 2 {
		t.Fatalf("ssh calls = %d, want auth app then auth login: %+v", len(calls), calls)
	}
	app, login := calls[0], calls[1]
	if !strings.Contains(app.args[len(app.args)-1], "aiman google auth app") {
		t.Fatalf("first remote command = %q", app.args[len(app.args)-1])
	}
	if strings.TrimSpace(app.stdin) != clientJSON {
		t.Fatalf("auth app stdin = %q, want the client file", app.stdin)
	}
	for _, c := range calls {
		for _, a := range c.args {
			if strings.Contains(a, "GOCSPX-secret") || strings.Contains(a, clientFile) {
				t.Fatalf("client file or secret on ssh argv: %q", c.args)
			}
		}
	}
	args := login.args
	if !gPair(args, "-L", "127.0.0.1:43128:127.0.0.1:43128") {
		t.Fatalf("ssh argv %q lacks the 43128 forward", args)
	}
	for _, o := range []string{"BatchMode=yes", "ForwardAgent=no", "ExitOnForwardFailure=yes"} {
		if !gPair(args, "-o", o) {
			t.Fatalf("ssh argv %q lacks -o %s", args, o)
		}
	}
	if !slices.Contains(args, "code@regent0.lan") {
		t.Fatalf("ssh argv %q does not target code@regent0.lan", args)
	}
	remote := args[len(args)-1]
	if !strings.Contains(remote, "$HOME/.local/bin/aiman google auth login") || !strings.Contains(remote, "meet,drive") || !strings.Contains(remote, "2m") {
		t.Fatalf("remote command = %q", remote)
	}
	if strings.Contains(remote, "--remote") || strings.Contains(remote, "--client-file") {
		t.Fatalf("remote command must not recurse or carry the client file: %q", remote)
	}
	if got := *r.opened; len(got) != 1 || got[0] != googleConsentURL {
		t.Fatalf("browser opened %q, want only the host's consent URL", got)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("stdout %q is not JSON: %v", out, err)
	}
	if res["type"] != "google_status" || res["email"] != "ana@example.com" {
		t.Fatalf("result %v", res)
	}
	for _, f := range []string{"google-oauth.json", "google-client.json"} {
		if _, err := os.Stat(filepath.Join(r.home, ".aiman", f)); !os.IsNotExist(err) {
			t.Fatalf("laptop has %s (%v); Google files belong to the host", f, err)
		}
	}
}

func TestGoogleAuthLoginRemoteOpensOnlyGoogleURLs(t *testing.T) {
	r := newGoogleRemoteRig(t, "evil")
	if _, errOut, err := runGoogleCLI("auth", "login", "--remote", "regent0"); err != nil {
		t.Fatalf("login: %v\nstderr: %s", err, errOut)
	}
	if got := *r.opened; len(got) != 1 || got[0] != googleConsentURL {
		t.Fatalf("browser opened %q, want only the Google URL once", got)
	}
	if len(r.calls(t)) != 1 {
		t.Fatal("no --client-file must mean one ssh call")
	}
}

func TestGoogleAuthLoginRemoteFailures(t *testing.T) {
	r := newGoogleRemoteRig(t, "fail")
	_, errOut, err := runGoogleCLI("auth", "login", "--remote", "regent0")
	if err == nil {
		t.Fatal("a failed host login must fail")
	}
	if !strings.Contains(errOut+err.Error(), "google_unconfigured") {
		t.Fatalf("the host's error code is lost: %v / %s", err, errOut)
	}
	if len(*r.opened) != 0 {
		t.Fatalf("browser opened %q on a failed login", *r.opened)
	}

	r2 := newGoogleRemoteRig(t, "ok")
	if _, _, err := runGoogleCLI("auth", "login", "--remote", "nope"); err == nil {
		t.Fatal("an unknown remote must fail")
	}
	if n := len(r2.calls(t)); n != 0 {
		t.Fatalf("an unknown remote ran %d ssh calls", n)
	}
}
