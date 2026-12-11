//go:build !windows

package main

// Acceptance tests for the jira-cli design (piece J1). Do not edit.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/infra/jira"
)

const jiraAccToken = "ATATT-cli-acceptance-secret-987654"

// jiraAccHome sets a temp HOME with an optional config.yaml and clears the
// auth file override, so the default ~/.aiman/jira-auth.json is used.
func jiraAccHome(t *testing.T, cfg string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AIMAN_JIRA_AUTH_FILE", "")
	if cfg != "" {
		if err := os.MkdirAll(filepath.Join(home, ".aiman"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".aiman", "config.yaml"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func jiraAccAuthPath(home string) string {
	return filepath.Join(home, ".aiman", "jira-auth.json")
}

func jiraAccRun(t *testing.T, stdin string, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err := runJira(context.Background(), args, strings.NewReader(stdin), &out, &errOut)
	return out.String(), errOut.String(), err
}

// jiraAccCode reads the error code from a {"error":{"code":…}} line.
func jiraAccCode(t *testing.T, errOut string) string {
	t.Helper()
	var v struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	for _, line := range strings.Split(strings.TrimSpace(errOut), "\n") {
		if json.Unmarshal([]byte(line), &v) == nil && v.Error.Code != "" {
			return v.Error.Code
		}
	}
	return ""
}

func jiraAccNoToken(t *testing.T, where, s string) {
	t.Helper()
	if strings.Contains(s, jiraAccToken) {
		t.Errorf("%s holds the token: %s", where, s)
	}
}

// jiraAccServer serves tenant_info (cloud id c-1, counted) and myself on
// both the gateway path and the site path. myselfStatus 0 is 200.
type jiraAccServer struct {
	*httptest.Server
	mu           sync.Mutex
	tenantCalls  int
	myselfPaths  []string
	myselfAuth   []string
	myselfStatus int
}

func newJiraAccServer(t *testing.T) *jiraAccServer {
	t.Helper()
	s := &jiraAccServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch r.URL.Path {
		case "/_edge/tenant_info":
			s.tenantCalls++
			_, _ = w.Write([]byte(`{"cloudId":"c-1"}`))
		case "/ex/jira/c-1/rest/api/3/myself", "/ex/jira/given-9/rest/api/3/myself", "/rest/api/3/myself":
			s.myselfPaths = append(s.myselfPaths, r.URL.Path)
			s.myselfAuth = append(s.myselfAuth, r.Header.Get("Authorization"))
			if s.myselfStatus != 0 {
				w.WriteHeader(s.myselfStatus)
				return
			}
			_, _ = w.Write([]byte(`{"accountId":"557058:dev","displayName":"Dev One","emailAddress":"dev@example.com"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	prev := jira.APIGateway
	jira.APIGateway = s.URL
	t.Cleanup(func() { jira.APIGateway = prev })
	return s
}

func TestJiraAuthSetReadsTokenFromStdin(t *testing.T) {
	home := jiraAccHome(t, "")
	srv := newJiraAccServer(t)
	out, errOut, err := jiraAccRun(t, jiraAccToken+"\n",
		"auth", "set", "--site", srv.URL, "--email", "dev@example.com", "--expires", "2099-01-31")
	if err != nil {
		t.Fatalf("auth set: %v\nstderr: %s", err, errOut)
	}
	jiraAccNoToken(t, "stdout", out)
	jiraAccNoToken(t, "stderr", errOut)
	if srv.tenantCalls != 1 {
		t.Errorf("tenant_info calls = %d, want 1", srv.tenantCalls)
	}
	if len(srv.myselfPaths) != 1 || srv.myselfPaths[0] != "/ex/jira/c-1/rest/api/3/myself" {
		t.Errorf("myself paths = %v, want the gateway path for c-1", srv.myselfPaths)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("dev@example.com:"+jiraAccToken))
	if len(srv.myselfAuth) != 1 || srv.myselfAuth[0] != wantAuth {
		t.Errorf("myself Authorization = %v, want Basic email:token", srv.myselfAuth)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out)
	}
	if res["ok"] != true || res["cloud_id"] != "c-1" || res["kind"] != jira.KindScoped || res["account_id"] != "557058:dev" {
		t.Errorf("result = %v", res)
	}
	path := jiraAccAuthPath(home)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("auth file: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("auth file mode = %v, want 0600", fi.Mode().Perm())
	}
	a, err := jira.LoadAuth(path)
	if err != nil {
		t.Fatal(err)
	}
	if a.Kind != jira.KindScoped || a.Site != srv.URL || a.Email != "dev@example.com" || a.CloudID != "c-1" || a.Token != jiraAccToken {
		t.Errorf("stored auth = %+v", a)
	}
	if a.ExpiresAt.Format("2006-01-02") != "2099-01-31" {
		t.Errorf("expires_at = %v, want 2099-01-31", a.ExpiresAt)
	}
	if a.CheckedAt.IsZero() || time.Since(a.CheckedAt) > time.Minute {
		t.Errorf("checked_at = %v, want now", a.CheckedAt)
	}
}

func TestJiraAuthSetWithCloudIDSkipsDiscovery(t *testing.T) {
	home := jiraAccHome(t, "")
	srv := newJiraAccServer(t)
	_, errOut, err := jiraAccRun(t, jiraAccToken+"\n",
		"auth", "set", "--site", srv.URL, "--email", "dev@example.com", "--cloud-id", "given-9")
	if err != nil {
		t.Fatalf("auth set: %v\nstderr: %s", err, errOut)
	}
	if srv.tenantCalls != 0 {
		t.Errorf("tenant_info calls = %d, want 0 with --cloud-id", srv.tenantCalls)
	}
	a, err := jira.LoadAuth(jiraAccAuthPath(home))
	if err != nil || a.CloudID != "given-9" {
		t.Errorf("stored auth = %+v, %v; want cloud id given-9", a, err)
	}
}

func TestJiraAuthSetUnauthorizedSavesNothing(t *testing.T) {
	home := jiraAccHome(t, "")
	srv := newJiraAccServer(t)
	srv.myselfStatus = http.StatusUnauthorized
	out, errOut, err := jiraAccRun(t, jiraAccToken+"\n", "auth", "set", "--site", srv.URL, "--email", "dev@example.com")
	if err == nil {
		t.Fatalf("auth set with a 401 succeeded: %s", out)
	}
	if code := jiraAccCode(t, errOut); code != "jira_unauthorized" {
		t.Errorf("code = %q, want jira_unauthorized: %s", code, errOut)
	}
	if !strings.Contains(errOut, "aiman jira auth set") {
		t.Errorf("stderr %q should name aiman jira auth set", errOut)
	}
	jiraAccNoToken(t, "stderr", errOut)
	if _, err := os.Stat(jiraAccAuthPath(home)); !os.IsNotExist(err) {
		t.Errorf("a refused token was saved")
	}
}

func TestJiraAuthSetEmptyStdin(t *testing.T) {
	home := jiraAccHome(t, "")
	srv := newJiraAccServer(t)
	_, errOut, err := jiraAccRun(t, "\n", "auth", "set", "--site", srv.URL, "--email", "dev@example.com")
	if err == nil || jiraAccCode(t, errOut) != "jira_params" {
		t.Fatalf("empty token: err %v, stderr %s; want jira_params", err, errOut)
	}
	if len(srv.myselfPaths) != 0 {
		t.Errorf("an empty token reached Jira")
	}
	if _, err := os.Stat(jiraAccAuthPath(home)); !os.IsNotExist(err) {
		t.Errorf("an empty token wrote the file")
	}
}

func TestJiraAuthRefusesTokenOnArgv(t *testing.T) {
	home := jiraAccHome(t, "")
	srv := newJiraAccServer(t)
	cases := [][]string{
		{"auth", "set", "--site", srv.URL, "--email", "dev@example.com", "--token", jiraAccToken},
		{"auth", "set", "--site", srv.URL, "--email", "dev@example.com", "--token=" + jiraAccToken},
		{"auth", "set", "--api-token", jiraAccToken},
		{"auth", "status", "--secret=" + jiraAccToken},
	}
	for _, args := range cases {
		out, errOut, err := jiraAccRun(t, "", args...)
		if err == nil {
			t.Errorf("%v: accepted", args)
			continue
		}
		if code := jiraAccCode(t, errOut); code != "jira_token_argv" {
			t.Errorf("%v: code = %q, want jira_token_argv", args, code)
		}
		jiraAccNoToken(t, "stdout", out)
		jiraAccNoToken(t, "stderr", errOut)
	}
	if len(srv.myselfPaths) != 0 || srv.tenantCalls != 0 {
		t.Errorf("a refused call reached Jira")
	}
	if _, err := os.Stat(jiraAccAuthPath(home)); !os.IsNotExist(err) {
		t.Errorf("a refused call wrote the file")
	}
}

func jiraAccStore(t *testing.T, home string, a jira.Auth) {
	t.Helper()
	if err := jira.StoreAuth(jiraAccAuthPath(home), a); err != nil {
		t.Fatal(err)
	}
}

func TestJiraAuthStatusNeverPrintsToken(t *testing.T) {
	home := jiraAccHome(t, "")
	jiraAccStore(t, home, jira.Auth{
		Kind: jira.KindScoped, Site: "https://example.atlassian.net", Email: "dev@example.com",
		CloudID: "c-1", Token: jiraAccToken, ExpiresAt: time.Date(2099, 1, 31, 0, 0, 0, 0, time.UTC),
	})
	out, errOut, err := jiraAccRun(t, "", "auth", "status")
	if err != nil {
		t.Fatalf("auth status: %v\nstderr: %s", err, errOut)
	}
	jiraAccNoToken(t, "stdout", out)
	jiraAccNoToken(t, "stderr", errOut)
	var res map[string]any
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out)
	}
	if res["kind"] != jira.KindScoped || res["site"] != "https://example.atlassian.net" ||
		res["email"] != "dev@example.com" || res["cloud_id"] != "c-1" {
		t.Errorf("status = %v", res)
	}
	if e, _ := res["expires_at"].(string); !strings.HasPrefix(e, "2099-01-31") {
		t.Errorf("expires_at = %v", res["expires_at"])
	}
	if _, ok := res["token"]; ok {
		t.Errorf("status has a token key")
	}
}

func TestJiraAuthStatusUnconfigured(t *testing.T) {
	jiraAccHome(t, "")
	_, errOut, err := jiraAccRun(t, "", "auth", "status")
	if err == nil || jiraAccCode(t, errOut) != "jira_unconfigured" {
		t.Fatalf("status with no file: err %v, stderr %s; want jira_unconfigured", err, errOut)
	}
}

func TestJiraAuthCheckWarnsForClassicAndExpiry(t *testing.T) {
	home := jiraAccHome(t, "")
	srv := newJiraAccServer(t)
	soon := time.Now().UTC().AddDate(0, 0, 10)
	jiraAccStore(t, home, jira.Auth{
		Kind: jira.KindClassic, Site: srv.URL, Email: "dev@example.com", Token: jiraAccToken,
		ExpiresAt: time.Date(soon.Year(), soon.Month(), soon.Day(), 0, 0, 0, 0, time.UTC),
	})
	out, errOut, err := jiraAccRun(t, "", "auth", "check")
	if err != nil {
		t.Fatalf("auth check: %v\nstderr: %s", err, errOut)
	}
	jiraAccNoToken(t, "stdout", out)
	jiraAccNoToken(t, "stderr", errOut)
	if len(srv.myselfPaths) != 1 || srv.myselfPaths[0] != "/rest/api/3/myself" {
		t.Errorf("myself paths = %v, want the classic site path", srv.myselfPaths)
	}
	var res struct {
		OK        bool     `json:"ok"`
		AccountID string   `json:"account_id"`
		Warnings  []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out)
	}
	if !res.OK || res.AccountID != "557058:dev" {
		t.Errorf("check = %+v", res)
	}
	joined := strings.Join(res.Warnings, "\n")
	if !strings.Contains(joined, "scoped token") {
		t.Errorf("warnings %q lack the classic token warning", res.Warnings)
	}
	if !strings.Contains(joined, "expires on "+soon.Format("2006-01-02")) {
		t.Errorf("warnings %q lack the expiry warning", res.Warnings)
	}
	a, err := jira.LoadAuth(jiraAccAuthPath(home))
	if err != nil || a.CheckedAt.IsZero() || a.Token != jiraAccToken {
		t.Errorf("check did not record checked_at or lost the token: %+v, %v", a, err)
	}
}

func TestJiraAuthCheckScopedFarExpiryHasNoWarnings(t *testing.T) {
	home := jiraAccHome(t, "")
	srv := newJiraAccServer(t)
	jiraAccStore(t, home, jira.Auth{
		Kind: jira.KindScoped, Site: "https://example.atlassian.net", Email: "dev@example.com",
		CloudID: "c-1", Token: jiraAccToken, ExpiresAt: time.Now().UTC().AddDate(0, 6, 0).Truncate(24 * time.Hour),
	})
	out, errOut, err := jiraAccRun(t, "", "auth", "check")
	if err != nil {
		t.Fatalf("auth check: %v\nstderr: %s", err, errOut)
	}
	var res struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if res.Warnings == nil || len(res.Warnings) != 0 {
		t.Errorf("warnings = %#v, want an empty array", res.Warnings)
	}
	if len(srv.myselfPaths) != 1 || srv.myselfPaths[0] != "/ex/jira/c-1/rest/api/3/myself" {
		t.Errorf("myself paths = %v", srv.myselfPaths)
	}
}

func TestJiraAuthWriteGate(t *testing.T) {
	jiraAccHome(t, "jira:\n  writes: \"off\"\n")
	const name = "acceptance-write-probe"
	ran := 0
	if _, ok := jiraCommands[name]; !ok {
		registerJira(name, jiraCommand{
			run: func(context.Context, []string, io.Reader, io.Writer, io.Writer) error {
				ran++
				return nil
			},
			write: func([]string) bool { return true },
			usage: "(test)",
		})
	}
	_, errOut, err := jiraAccRun(t, "", name)
	if err == nil || jiraAccCode(t, errOut) != "jira_writes_off" {
		t.Fatalf("write with jira.writes off: err %v, stderr %s; want jira_writes_off", err, errOut)
	}
	if ran != 0 {
		t.Errorf("a refused write ran")
	}
	jiraAccHome(t, "jira:\n  writes: \"on\"\n")
	if _, errOut, err := jiraAccRun(t, "", name); err != nil {
		t.Fatalf("write with jira.writes on: %v %s", err, errOut)
	}
	if ran != 1 {
		t.Errorf("write ran %d times, want 1", ran)
	}
}

// fakeJiraSSH records each call's argv and stdin under $JIRA_SSH_LOG and
// answers a remote "jira auth set" with a JSON result.
const fakeJiraSSH = `#!/bin/sh
n=$(ls "$JIRA_SSH_LOG" | wc -l)
d="$JIRA_SSH_LOG/call-$(printf '%02d' $((n + 1)))"
mkdir -p "$d"
for a in "$@"; do printf '%s\n' "$a" >> "$d/args"; last="$a"; done
cat > "$d/stdin"
case "$last" in
*"jira auth set"*)
	printf '{\n  "ok": true,\n  "kind": "scoped",\n  "cloud_id": "c-host"\n}\n'
	;;
*)
	echo "unexpected remote command: $last" >&2
	exit 99
	;;
esac
`

type jiraAccSSHCall struct {
	args  []string
	stdin string
}

func jiraAccRemote(t *testing.T) string {
	t.Helper()
	jiraAccHome(t, "remotes:\n  - name: regent0\n    host: regent0.lan\n    user: code\n    root: /home/code/repos\n")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(fakeJiraSSH), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	log := t.TempDir()
	t.Setenv("JIRA_SSH_LOG", log)
	return log
}

func jiraAccSSHCalls(t *testing.T, log string) []jiraAccSSHCall {
	t.Helper()
	entries, err := os.ReadDir(log)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	calls := []jiraAccSSHCall{}
	for _, n := range names {
		raw, _ := os.ReadFile(filepath.Join(log, n, "args"))
		in, _ := os.ReadFile(filepath.Join(log, n, "stdin"))
		calls = append(calls, jiraAccSSHCall{args: strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n"), stdin: string(in)})
	}
	return calls
}

func jiraAccHasPair(args []string, flag, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return true
		}
	}
	return false
}

func TestJiraAuthSetRemoteSendsTokenOnSSHStdin(t *testing.T) {
	log := jiraAccRemote(t)
	out, errOut, err := jiraAccRun(t, jiraAccToken+"\n", "auth", "set", "--remote", "regent0",
		"--site", "example.atlassian.net", "--email", "dev@example.com", "--expires", "2099-01-31")
	if err != nil {
		t.Fatalf("auth set --remote: %v\nstderr: %s", err, errOut)
	}
	calls := jiraAccSSHCalls(t, log)
	if len(calls) != 1 {
		t.Fatalf("ssh calls = %d, want 1: %+v", len(calls), calls)
	}
	args := calls[0].args
	for _, a := range args {
		jiraAccNoToken(t, "ssh argv", a)
	}
	if !jiraAccHasPair(args, "-o", "BatchMode=yes") || !jiraAccHasPair(args, "-o", "ForwardAgent=no") {
		t.Errorf("ssh argv %q lacks BatchMode=yes or ForwardAgent=no", args)
	}
	if !slices.Contains(args, "code@regent0.lan") {
		t.Errorf("ssh argv %q does not target code@regent0.lan", args)
	}
	remote := args[len(args)-1]
	for _, want := range []string{"aiman jira auth set", "--site", "example.atlassian.net", "--email", "dev@example.com", "--expires", "2099-01-31"} {
		if !strings.Contains(remote, want) {
			t.Errorf("remote command %q lacks %q", remote, want)
		}
	}
	if strings.Contains(remote, "--remote") {
		t.Errorf("remote command must not recurse: %q", remote)
	}
	if calls[0].stdin != jiraAccToken+"\n" {
		t.Errorf("ssh stdin = %q, want the token and a newline", calls[0].stdin)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(out), &res); err != nil || res["cloud_id"] != "c-host" {
		t.Errorf("stdout %q is not the host's JSON: %v", out, err)
	}
	jiraAccNoToken(t, "stdout", out)
	jiraAccNoToken(t, "stderr", errOut)
	if _, err := os.Stat(jiraAccAuthPath(os.Getenv("HOME"))); !os.IsNotExist(err) {
		t.Errorf("a remote set wrote a laptop auth file")
	}
}

func TestJiraAuthSetRemoteUnknownRemote(t *testing.T) {
	log := jiraAccRemote(t)
	_, errOut, err := jiraAccRun(t, jiraAccToken+"\n", "auth", "set", "--remote", "nosuch",
		"--site", "example.atlassian.net", "--email", "dev@example.com")
	if err == nil || jiraAccCode(t, errOut) != "jira_params" {
		t.Fatalf("unknown remote: err %v, stderr %s; want jira_params", err, errOut)
	}
	if calls := jiraAccSSHCalls(t, log); len(calls) != 0 {
		t.Errorf("ssh ran %d times for an unknown remote", len(calls))
	}
}
