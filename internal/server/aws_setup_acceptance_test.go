package server

// Acceptance test for P1 of docs/specs/aws-signin-setup.md: serve hands the
// operator a CloudShell setup script for the sign-in user, and aws.status
// reports whether that user is ready under check: true.
//
// API this test fixes (internal/server, internal/infra/config):
//
//	// config.ServeAWSDelegation gains
//	ConsoleUser string `yaml:"console_user,omitempty"` // empty: aiman-signin
//
//	// SetAWSConsoleUserReader wires the IAM read behind console_user: for a
//	// host profile and the sign-in user name it answers missing, partial or
//	// ready (iam get-user, get-login-profile, list-mfa-devices). An error is
//	// unknown. Call it after SetAWS.
//	func (s *Server) SetAWSConsoleUserReader(read func(ctx context.Context, profile, userName string) (string, error))
//
// Behaviour:
//   - aws.setup_script {profile} answers {"type":"aws_setup_script", profile,
//     user_name, script, cloudshell_url, iam_url}, built by
//     awsconsole.SetupScript from the delegation's account_id, role_name,
//     console_user and console region (console_region, else the first region).
//     Operator only (needs_operator for a session caller or peer); a profile
//     with no account_id is aws_no_console; an unknown or missing profile is
//     invalid_params.
//   - aws.status rows carry console_user (missing|partial|ready|unknown) only
//     with check: true, read for each delegation with an account_id, cached 5
//     minutes per profile and cleared by a console sign-in (a minted event).
//   - aws.setup_script is a device read method on the gateway, and
//     api/openapi.yaml lists it with AWSSetupScriptResult and the console_user
//     enum.

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/awscli"
	"github.com/bouwerp/aiman/internal/awsconsole"
	"github.com/bouwerp/aiman/internal/infra/config"
)

type setupScriptResult struct {
	Type          string `json:"type"`
	Profile       string `json:"profile"`
	UserName      string `json:"user_name"`
	Script        string `json:"script"`
	CloudShellURL string `json:"cloudshell_url"`
	IAMURL        string `json:"iam_url"`
}

// newSetupFixture is the console fixture with an ops profile whose sign-in
// user is ops-signin and whose console region comes from its regions.
func newSetupFixture(t *testing.T) *consoleFixture {
	t.Helper()
	f := newConsoleFixture(t)
	f.srv.SetAWS(config.ServeAWSConfig{Delegations: []config.ServeAWSDelegation{
		{
			Profile: "dev", AccountID: "420259807815", RoleName: "TemporaryDelegatedRole",
			Regions: []string{"us-east-2"}, ConsoleRegion: "us-east-2",
			SSOStartURL: "https://example.awsapps.com/start", SSORegion: "us-east-2", SSOAccountID: "420259807815",
		},
		{Profile: "ops", AccountID: "120345345908", RoleName: "OpsDelegated", Regions: []string{"eu-west-1"}, ConsoleUser: "ops-signin"},
		{Profile: "nocon", SSOStartURL: "https://example.awsapps.com/start", SSORegion: "us-east-2", SSOAccountID: "120345345908"},
	}}, filepath.Join(t.TempDir(), "credentials"), f.sso)
	f.srv.SetAWSConsole(f.console, func() awscli.Info {
		f.cliMu.Lock()
		defer f.cliMu.Unlock()
		return f.cli
	})
	return f
}

func TestAWSSetupScript(t *testing.T) {
	f := newSetupFixture(t)

	var got setupScriptResult
	rpcOK(t, f.srv, "", "aws.setup_script", map[string]any{"profile": "dev"}, &got)
	want, err := awsconsole.SetupScript(awsconsole.SetupSpec{
		Account: "420259807815", Region: "us-east-2", RoleName: "TemporaryDelegatedRole", UserName: "aiman-signin",
	})
	if err != nil {
		t.Fatalf("awsconsole.SetupScript: %v", err)
	}
	if got.Type != "aws_setup_script" || got.Profile != "dev" || got.UserName != "aiman-signin" {
		t.Errorf("answer = type %q profile %q user %q, want aws_setup_script dev aiman-signin", got.Type, got.Profile, got.UserName)
	}
	if got.Script != want.Script {
		t.Errorf("script differs from awsconsole.SetupScript for the delegation")
	}
	if got.CloudShellURL != "https://us-east-2.console.aws.amazon.com/cloudshell/home?region=us-east-2" {
		t.Errorf("cloudshell_url = %q", got.CloudShellURL)
	}
	if got.IAMURL != want.IAMURL {
		t.Errorf("iam_url = %q, want %q", got.IAMURL, want.IAMURL)
	}

	var ops setupScriptResult
	rpcOK(t, f.srv, "", "aws.setup_script", map[string]any{"profile": "ops"}, &ops)
	wantOps, err := awsconsole.SetupScript(awsconsole.SetupSpec{
		Account: "120345345908", Region: "eu-west-1", RoleName: "OpsDelegated", UserName: "ops-signin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ops.UserName != "ops-signin" || ops.Script != wantOps.Script {
		t.Errorf("ops answer user %q (script match %v), want ops-signin from console_user", ops.UserName, ops.Script == wantOps.Script)
	}
	if ops.CloudShellURL != "https://eu-west-1.console.aws.amazon.com/cloudshell/home?region=eu-west-1" {
		t.Errorf("ops cloudshell_url = %q, want the first region", ops.CloudShellURL)
	}

	// The script is only text: nothing signs in.
	if starts, _, _ := f.console.counts(); starts != 0 {
		t.Errorf("aws.setup_script started %d console sign-ins", starts)
	}
}

func TestAWSSetupScriptRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		caller string
		pid    int
		params map[string]any
		code   string
	}{
		{"session caller", consoleTestCaller, scopeNoPID, map[string]any{"profile": "dev"}, CodeNeedsOperator},
		{"session peer", "", consoleTestPeer, map[string]any{"profile": "dev"}, CodeNeedsOperator},
		{"no account id", "", scopeNoPID, map[string]any{"profile": "nocon"}, CodeAWSNoConsole},
		{"unknown profile", "", scopeNoPID, map[string]any{"profile": "stray"}, CodeInvalidParams},
		{"no profile", "", scopeNoPID, map[string]any{}, CodeInvalidParams},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSetupFixture(t)
			resp := scopeCall(t, f.srv, tc.caller, tc.pid, "aws.setup_script", tc.params)
			if resp.Error == nil {
				t.Fatalf("want %s, got %+v", tc.code, resp.Result)
			}
			if resp.Error.Code != tc.code {
				t.Fatalf("code = %s (%q), want %s", resp.Error.Code, resp.Error.Message, tc.code)
			}
		})
	}
}

type userReader struct {
	mu      sync.Mutex
	answers map[string]string // profile -> state
	errs    map[string]error
	calls   []string // "profile user"
}

func (r *userReader) read(_ context.Context, profile, userName string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, profile+" "+userName)
	if err := r.errs[profile]; err != nil {
		return "", err
	}
	return r.answers[profile], nil
}

func (r *userReader) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

type consoleUserRow struct {
	Profile      string  `json:"profile"`
	ConsoleReady bool    `json:"console_ready"`
	ConsoleUser  *string `json:"console_user"`
}

func readConsoleUsers(t *testing.T, f *consoleFixture, check bool) map[string]consoleUserRow {
	t.Helper()
	var got struct {
		Profiles []consoleUserRow `json:"profiles"`
	}
	rpcOK(t, f.srv, "", "aws.status", map[string]any{"check": check}, &got)
	rows := map[string]consoleUserRow{}
	for _, r := range got.Profiles {
		rows[r.Profile] = r
	}
	return rows
}

func consoleUserOf(r consoleUserRow) string {
	if r.ConsoleUser == nil {
		return "<absent>"
	}
	return *r.ConsoleUser
}

func TestAWSStatusConsoleUser(t *testing.T) {
	f := newSetupFixture(t)
	r := &userReader{answers: map[string]string{"dev": "missing", "ops": "partial"}, errs: map[string]error{}}
	f.srv.SetAWSConsoleUserReader(r.read)

	// Without check: no IAM read, and no readiness claimed.
	rows := readConsoleUsers(t, f, false)
	for p, row := range rows {
		if v := consoleUserOf(row); v != "<absent>" && v != "unknown" {
			t.Errorf("%s console_user = %q without check, want absent or unknown", p, v)
		}
	}
	if n := r.count(); n != 0 {
		t.Fatalf("IAM read %d times without check", n)
	}

	rows = readConsoleUsers(t, f, true)
	if v := consoleUserOf(rows["dev"]); v != "missing" {
		t.Errorf("dev console_user = %q, want missing", v)
	}
	if v := consoleUserOf(rows["ops"]); v != "partial" {
		t.Errorf("ops console_user = %q, want partial", v)
	}
	if v := consoleUserOf(rows["nocon"]); v != "<absent>" && v != "unknown" {
		t.Errorf("nocon (no account id) console_user = %q, want absent or unknown", v)
	}
	r.mu.Lock()
	calls := slices.Clone(r.calls)
	r.mu.Unlock()
	slices.Sort(calls)
	if !slices.Equal(calls, []string{"dev aiman-signin", "ops ops-signin"}) {
		t.Errorf("IAM reads = %v, want dev aiman-signin and ops ops-signin", calls)
	}

	// Cached: a second check within 5 minutes reads nothing.
	r.mu.Lock()
	r.answers["dev"] = "ready"
	r.mu.Unlock()
	rows = readConsoleUsers(t, f, true)
	if n := r.count(); n != 2 {
		t.Errorf("IAM read %d times after a second check, want the 2 cached", n)
	}
	if v := consoleUserOf(rows["dev"]); v != "missing" {
		t.Errorf("dev console_user = %q from the cache, want missing", v)
	}

	// A console sign-in clears dev's entry.
	f.srv.RecordAWSConsoleEvent(awsconsole.Event{Kind: awsconsole.EventMinted, Profile: "dev", ExpiresAt: time.Now().Add(time.Hour)})
	rows = readConsoleUsers(t, f, true)
	if v := consoleUserOf(rows["dev"]); v != "ready" {
		t.Errorf("dev console_user = %q after a sign-in, want a fresh read (ready)", v)
	}
	if v := consoleUserOf(rows["ops"]); v != "partial" {
		t.Errorf("ops console_user = %q, want partial still cached", v)
	}
	if n := r.count(); n != 3 {
		t.Errorf("IAM read %d times, want 3 (only dev read again)", n)
	}
}

func TestAWSStatusConsoleUserUnknown(t *testing.T) {
	f := newSetupFixture(t)
	r := &userReader{answers: map[string]string{"ops": "ready"}, errs: map[string]error{"dev": errors.New("AccessDenied: iam:GetUser")}}
	f.srv.SetAWSConsoleUserReader(r.read)
	rows := readConsoleUsers(t, f, true)
	if v := consoleUserOf(rows["dev"]); v != "unknown" {
		t.Errorf("dev console_user = %q after a failed read, want unknown", v)
	}
	if v := consoleUserOf(rows["ops"]); v != "ready" {
		t.Errorf("ops console_user = %q, want ready", v)
	}
	for p, row := range rows {
		if row.ConsoleUser == nil {
			continue
		}
		if !slices.Contains([]string{"missing", "partial", "ready", "unknown"}, *row.ConsoleUser) {
			t.Errorf("%s console_user = %q, outside the enum", p, *row.ConsoleUser)
		}
	}
}

func TestOpenAPIAWSSetupContract(t *testing.T) {
	spec := loadOpenAPI(t)
	if methods := specEnum(t, spec, "RpcRequest", "properties", "method"); !slices.Contains(methods, "aws.setup_script") {
		t.Error("RpcRequest.method lacks aws.setup_script")
	}
	res := consoleSpecNode(spec, "AWSSetupScriptResult", "properties")
	if res == nil {
		t.Fatal("no AWSSetupScriptResult schema with properties")
	}
	for _, p := range []string{"type", "profile", "user_name", "script", "cloudshell_url", "iam_url"} {
		if res[p] == nil {
			t.Errorf("AWSSetupScriptResult lacks %q", p)
		}
	}
	if got := enumOf(consoleSpecNode(spec, "AWSSetupScriptResult", "properties", "type")); !slices.Equal(got, []string{"aws_setup_script"}) {
		t.Errorf("AWSSetupScriptResult.type enum = %v, want [aws_setup_script]", got)
	}
	if got := enumOf(consoleSpecNode(spec, "AWSProfileStatus", "properties", "console_user")); !slices.Equal(got, []string{"missing", "partial", "ready", "unknown"}) {
		t.Errorf("AWSProfileStatus.console_user enum = %v, want [missing partial ready unknown]", got)
	}
}
