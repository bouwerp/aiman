package server

// Acceptance tests for docs/specs/aws-grants.md §2 (piece P2). Children must not edit this file.
//
// API and behaviour these tests fix (internal/server):
//
//   - aws.mint_spec for a delegation with session_policy_arn answers
//     policy_arns: [<arn>] and policy: "". Without it the answer is unchanged
//     (no policy_arns, or an empty list).
//   - aws.login_start {method: console} passes the delegation's
//     session_policy_arn on awsconsole.Delegation.SessionPolicyARN.
//   - Owner "sso" (const ownerSSO = "sso"): when serve's login watcher sees an
//     SSO login reach done, it records the expiry of the profile's section in
//     the file <credentials file>.aiman-sso.json, beside the phone put file
//     and in the same shape: a JSON object of profile -> RFC 3339 expiry.
//     ownerFrom answers "sso" while that recorded expiry equals the section's
//     (same second), as it does for the phone. A failed SSO login records
//     nothing; a later write by someone else (a laptop push) makes the row
//     laptop again.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/awscli"
	"github.com/bouwerp/aiman/internal/awsconsole"
	"github.com/bouwerp/aiman/internal/awslogin"
	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
)

const (
	p2Account   = "420259807815"
	p2Role      = "TemporaryDelegatedRole"
	p2PolicyARN = "arn:aws:iam::420259807815:policy/aiman/aiman-session-arn"
	p2LoginID   = "5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"
)

type p2Fixture struct {
	srv      *Server
	console  *fakeAWSConsole
	credPath string
}

// newP2Fixture: "arn" has a session policy ARN, regions, SSO facts and a
// console region; "plain" is the same without the ARN. sso drives SSO logins.
func newP2Fixture(t *testing.T, sso AWSLogin) *p2Fixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	srv, _, _ := ptyServer(t, todoSession("sess-aws-grants-p2"))
	f := &p2Fixture{
		srv:      srv,
		console:  &fakeAWSConsole{logins: map[string]awsconsole.Login{}},
		credPath: filepath.Join(t.TempDir(), "credentials"),
	}
	if sso == nil {
		sso = &fakeAWSLogin{logins: map[string]awslogin.Login{}, login: awslogin.Login{ID: p2LoginID, State: awslogin.StatePending}}
	}
	base := config.ServeAWSDelegation{
		AccountID: p2Account, RoleName: p2Role, Regions: []string{"us-east-2", "eu-west-1"}, ConsoleRegion: "us-east-2",
		DurationSeconds: 43200,
		SSOStartURL:     "https://example.awsapps.com/start", SSORegion: "us-east-2", SSOAccountID: p2Account,
	}
	arn := base
	arn.Profile = "arn"
	arn.SessionPolicyARN = p2PolicyARN
	plain := base
	plain.Profile = "plain"
	srv.SetAWS(config.ServeAWSConfig{Delegations: []config.ServeAWSDelegation{arn, plain}}, f.credPath, sso)
	srv.SetAWSConsole(f.console, func() awscli.Info {
		return awscli.Info{Version: "2.33.1", Path: "/usr/local/bin/aws", State: awscli.StateOK}
	})
	srv.aws.watchEvery = time.Millisecond
	return f
}

// writeSection writes a profile's section as a laptop push (or the SSO
// engine) does, behind serve's back.
func (f *p2Fixture) writeSection(t *testing.T, profile string, exp time.Time) {
	t.Helper()
	err := awsdelegation.WriteHostCredentials(f.credPath, f.credPath+".p2.lock", profile, &awsdelegation.SessionCredentials{
		AccessKeyID: "ASIAP2SECTION0000001", SecretAccessKey: "p2sectionsecretvalue000000000000000000",
		SessionToken: "p2sectiontoken", Expiration: exp,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *p2Fixture) owner(t *testing.T, profile string) string {
	t.Helper()
	var got struct {
		Profiles []struct {
			Profile string `json:"profile"`
			Owner   string `json:"owner"`
		} `json:"profiles"`
	}
	rpcOK(t, f.srv, "", "aws.status", map[string]any{}, &got)
	for _, r := range got.Profiles {
		if r.Profile == profile {
			return r.Owner
		}
	}
	t.Fatalf("aws.status has no row for %s", profile)
	return ""
}

func (f *p2Fixture) awaitOwner(t *testing.T, profile, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	got := ""
	for time.Now().Before(deadline) {
		if got = f.owner(t, profile); got == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s owner = %q, want %q", profile, got, want)
}

type p2MintSpec struct {
	Type       string    `json:"type"`
	RoleARN    string    `json:"role_arn"`
	Policy     *string   `json:"policy"`
	PolicyARNs *[]string `json:"policy_arns"`
}

func TestPolicyARNMintSpec(t *testing.T) {
	f := newP2Fixture(t, nil)

	var got p2MintSpec
	rpcOK(t, f.srv, "", "aws.mint_spec", map[string]any{"profile": "arn"}, &got)
	if got.Type != "aws_mint_spec" {
		t.Fatalf("type = %q, want aws_mint_spec", got.Type)
	}
	if want := "arn:aws:iam::" + p2Account + ":role/" + p2Role; got.RoleARN != want {
		t.Errorf("role_arn = %q, want %q", got.RoleARN, want)
	}
	if got.PolicyARNs == nil || !slices.Equal(*got.PolicyARNs, []string{p2PolicyARN}) {
		t.Errorf("policy_arns = %v, want [%s]", got.PolicyARNs, p2PolicyARN)
	}
	if got.Policy == nil || *got.Policy != "" {
		t.Errorf("policy = %v, want present and empty with a session policy ARN", got.Policy)
	}

	var plain p2MintSpec
	rpcOK(t, f.srv, "", "aws.mint_spec", map[string]any{"profile": "plain"}, &plain)
	if plain.PolicyARNs != nil && len(*plain.PolicyARNs) != 0 {
		t.Errorf("plain policy_arns = %v, want absent or empty", *plain.PolicyARNs)
	}
	want := awsdelegation.BuildRegionPolicy([]string{"us-east-2", "eu-west-1"})
	if plain.Policy == nil || *plain.Policy != want {
		t.Errorf("plain policy = %v, want the region policy unchanged", plain.Policy)
	}
}

func TestPolicyARNConsoleLoginStartPassesARN(t *testing.T) {
	f := newP2Fixture(t, nil)
	rpcOK(t, f.srv, "", "aws.login_start", map[string]any{"profile": "arn", "method": "console"}, nil)
	rpcOK(t, f.srv, "", "aws.login_start", map[string]any{"profile": "plain", "method": "console"}, nil)
	f.console.mu.Lock()
	starts := slices.Clone(f.console.starts)
	f.console.mu.Unlock()
	if len(starts) != 2 {
		t.Fatalf("console starts = %d, want 2", len(starts))
	}
	if starts[0].SessionPolicyARN != p2PolicyARN {
		t.Errorf("arn start SessionPolicyARN = %q, want %q", starts[0].SessionPolicyARN, p2PolicyARN)
	}
	if starts[1].SessionPolicyARN != "" {
		t.Errorf("plain start SessionPolicyARN = %q, want empty", starts[1].SessionPolicyARN)
	}
}

func p2SSOLogin(state, failure string) *scriptedLogin {
	return &scriptedLogin{
		login: awslogin.Login{ID: p2LoginID, State: awslogin.StatePending},
		states: []awslogin.Login{
			{ID: p2LoginID, Profile: "plain", State: awslogin.StatePending},
			{ID: p2LoginID, Profile: "plain", State: state, Failure: failure},
		},
	}
}

// An SSO login that finishes makes the row sso; a later laptop push makes it
// laptop again.
func TestOwnerSSOStatus(t *testing.T) {
	f := newP2Fixture(t, p2SSOLogin(awslogin.StateDone, ""))
	first := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	f.writeSection(t, "plain", first)
	if got := f.owner(t, "plain"); got != ownerLaptop {
		t.Fatalf("owner before the SSO login = %q, want %q", got, ownerLaptop)
	}

	// The engine writes the section, then reports done.
	ssoExp := time.Now().Add(8 * time.Hour).UTC().Truncate(time.Second)
	f.writeSection(t, "plain", ssoExp)
	rpcOK(t, f.srv, "", "aws.login_start", map[string]any{"profile": "plain"}, nil)
	f.awaitOwner(t, "plain", ownerSSO)

	raw, err := os.ReadFile(f.credPath + ".aiman-sso.json")
	if err != nil {
		t.Fatalf("sso owner file: %v", err)
	}
	var rec map[string]string
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("sso owner file is not a profile -> expiry object: %v\n%s", err, raw)
	}
	at, err := time.Parse(time.RFC3339, rec["plain"])
	if err != nil || !at.Equal(ssoExp) {
		t.Errorf("recorded expiry for plain = %q, want %s", rec["plain"], ssoExp.Format(time.RFC3339))
	}
	if _, ok := rec["arn"]; ok {
		t.Errorf("sso owner file records arn, which no SSO login wrote: %s", raw)
	}

	f.writeSection(t, "plain", ssoExp.Add(time.Hour))
	if got := f.owner(t, "plain"); got != ownerLaptop {
		t.Errorf("owner after a laptop push = %q, want %q", got, ownerLaptop)
	}
}

// A failed SSO login records no owner.
func TestOwnerSSOFailedLoginRecordsNothing(t *testing.T) {
	f := newP2Fixture(t, p2SSOLogin(awslogin.StateFailed, awslogin.FailureWriteFailed))
	exp := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	f.writeSection(t, "plain", exp)
	rpcOK(t, f.srv, "", "aws.login_start", map[string]any{"profile": "plain"}, nil)

	deadline := time.Now().Add(5 * time.Second)
	for len(awsLedgerRows(t, f.srv)) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := len(awsLedgerRows(t, f.srv)); n < 2 {
		t.Fatalf("ledger rows = %d, want started and finished", n)
	}
	time.Sleep(20 * time.Millisecond)
	if got := f.owner(t, "plain"); got != ownerLaptop {
		t.Errorf("owner after a failed SSO login = %q, want %q", got, ownerLaptop)
	}
	if raw, err := os.ReadFile(f.credPath + ".aiman-sso.json"); err == nil {
		var rec map[string]string
		_ = json.Unmarshal(raw, &rec)
		if _, ok := rec["plain"]; ok {
			t.Errorf("failed login recorded an owner: %s", raw)
		}
	}
}

// The record survives a serve restart: a fresh Server reads the file.
func TestOwnerSSOFromRecordFile(t *testing.T) {
	f := newP2Fixture(t, nil)
	exp := time.Now().Add(5 * time.Hour).UTC().Truncate(time.Second)
	f.writeSection(t, "plain", exp)
	f.writeSection(t, "arn", exp)
	rec, err := json.Marshal(map[string]string{"plain": exp.Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.credPath+".aiman-sso.json", rec, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := f.owner(t, "plain"); got != ownerSSO {
		t.Errorf("plain owner with a matching sso record = %q, want %q", got, ownerSSO)
	}
	if got := f.owner(t, "arn"); got != ownerLaptop {
		t.Errorf("arn owner with no sso record = %q, want %q", got, ownerLaptop)
	}
}
