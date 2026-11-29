package server

// Acceptance test for P1 of docs/specs/aws-phone-mint.md: the phone mints
// delegated credentials with its own IAM key and hands them to serve.
//
// API this test fixes (internal/server):
//
//	// CodeAWSProfileOwned refuses a write to a profile whose credentials
//	// section serve did not write last (a laptop push, another device).
//	const CodeAWSProfileOwned = "aws_profile_owned"
//
//	// SetAWSCredentialVerifier sets how aws.credentials_put learns who the
//	// handed-in credentials are (sts get-caller-identity with them). Call it
//	// after SetAWS.
//	func (s *Server) SetAWSCredentialVerifier(v func(ctx context.Context, creds awsdelegation.SessionCredentials) (account, arn string, err error))
//
//	// AWSConsole gains EndSession: serve ends a live console session when a
//	// phone put replaces its profile.
//	EndSession(profile, reason string)
//
//	// config.ServeAWSConfig gains the kill switch, yaml phone_mint; nil is on.
//	PhoneMint *bool
//
// Behaviour:
//   - aws.mint_spec {profile} → {type:"aws_mint_spec", account_id, role_arn,
//     policy, duration_seconds, sign_in_region, phone_mint}. policy is the
//     delegation's session_policy, else awsdelegation.BuildRegionPolicy(regions),
//     byte for byte, under 2048 bytes. duration_seconds is the delegation's,
//     else 43200, never above 43200. sign_in_region is console_region, else
//     the first region. No account id is aws_no_console; no region lock (no
//     regions and no session_policy) is invalid_params.
//   - aws.credentials_put {profile, access_key_id, secret_access_key,
//     session_token, expiration, take_over?} → {type:"aws_credentials_put",
//     profile, expires_at, owner:"phone"}. A session caller is needs_operator
//     before params are read. The verifier's arn must be exactly
//     arn:aws:sts::<account>:assumed-role/<role_name>/<session> in the
//     delegation's account (else invalid_params). expiration is clamped to
//     now + duration_seconds. A put whose expiry is older than the file's is
//     invalid_params. When the profile's section on file has a recorded expiry
//     serve did not write last, the put is aws_profile_owned unless take_over.
//     With phone_mint off the put is refused and nothing is written.
//     It writes with the host credentials writer, ends a live console session
//     with awsconsole.ReasonReplaced, and records aws.credentials_put
//     (profile, expires_at, took_over) on domain.AWSLoginLedger.
//   - Secret access key and session token never appear in a reply, an error
//     message or a ledger row.
//   - aws.login_start {method: console} on a phone-owned profile is
//     aws_profile_owned unless take_over.
//   - aws.status rows add owner (laptop | console | phone | unknown) and
//     mint_ready (account id, role and a region lock, with phone_mint on).

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/awscli"
	"github.com/bouwerp/aiman/internal/awsconsole"
	"github.com/bouwerp/aiman/internal/awslogin"
	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
)

const (
	mintAccount   = "420259807815"
	mintRole      = "TemporaryDelegatedRole"
	mintSecret    = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYMINTSECRET"
	mintToken     = "IQoJb3JpZ2luX2VjEMINTSESSIONTOKENxyz"
	mintKeyID     = "ASIAMINTPHONE0000001"
	mintCaller    = "sess-aws-mint"
	mintPeer      = 7272
	mintCustomPol = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:*","Resource":"*"}]}`
)

type mintVerifier struct {
	mu      sync.Mutex
	calls   []awsdelegation.SessionCredentials
	account string
	arn     string
	err     error
}

func (v *mintVerifier) verify(_ context.Context, c awsdelegation.SessionCredentials) (string, string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.calls = append(v.calls, c)
	return v.account, v.arn, v.err
}

func (v *mintVerifier) set(account, arn string, err error) {
	v.mu.Lock()
	v.account, v.arn, v.err = account, arn, err
	v.mu.Unlock()
}

func (v *mintVerifier) count() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.calls)
}

type mintFixture struct {
	srv      *Server
	console  *fakeAWSConsole
	verifier *mintVerifier
	credPath string
}

// newMintFixture: dev has an account, role, region lock and console region;
// short has a 1h duration and its own session policy; nolock has an account
// but no region lock; nocon has SSO facts only.
func newMintFixture(t *testing.T, phoneMint *bool) *mintFixture {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	srv, _, _ := ptyServer(t, todoSession(mintCaller))
	srv.procInSession = func(pid int) bool { return pid == mintPeer }
	f := &mintFixture{
		srv:      srv,
		console:  &fakeAWSConsole{logins: map[string]awsconsole.Login{}},
		verifier: &mintVerifier{account: mintAccount, arn: "arn:aws:sts::" + mintAccount + ":assumed-role/" + mintRole + "/aiman-phone"},
		credPath: filepath.Join(t.TempDir(), "credentials"),
	}
	sso := &fakeAWSLogin{logins: map[string]awslogin.Login{}, login: awslogin.Login{ID: "66666666666666666666666666666666", State: awslogin.StatePending}}
	srv.SetAWS(config.ServeAWSConfig{PhoneMint: phoneMint, Delegations: []config.ServeAWSDelegation{
		{
			Profile: "dev", AccountID: mintAccount, RoleName: mintRole,
			Regions: []string{"us-east-2", "eu-west-1"}, ConsoleRegion: "us-east-2", DurationSeconds: 43200,
		},
		{
			Profile: "short", AccountID: mintAccount, RoleName: mintRole,
			Regions: []string{"eu-west-1"}, SessionPolicy: mintCustomPol, DurationSeconds: 3600,
		},
		{Profile: "nolock", AccountID: mintAccount, RoleName: mintRole},
		{Profile: "nocon", SSOStartURL: "https://example.awsapps.com/start", SSORegion: "us-east-2", SSOAccountID: "120345345908"},
	}}, f.credPath, sso)
	srv.SetAWSConsole(f.console, func() awscli.Info {
		return awscli.Info{Version: "2.33.1", Path: "/usr/local/bin/aws", State: awscli.StateOK}
	})
	srv.SetAWSCredentialVerifier(f.verifier.verify)
	return f
}

func boolPtr(b bool) *bool { return &b }

func putParams(profile string, exp time.Time, takeOver bool) map[string]any {
	p := map[string]any{
		"profile":           profile,
		"access_key_id":     mintKeyID,
		"secret_access_key": mintSecret,
		"session_token":     mintToken,
		"expiration":        exp.UTC().Format(time.RFC3339),
	}
	if takeOver {
		p["take_over"] = true
	}
	return p
}

type mintPutResult struct {
	Type      string `json:"type"`
	Profile   string `json:"profile"`
	ExpiresAt string `json:"expires_at"`
	Owner     string `json:"owner"`
}

// noSecrets fails when a reply carries the secret or the session token.
func noSecrets(t *testing.T, what string, resp Response) {
	t.Helper()
	body := respJSON(t, resp)
	for _, s := range []string{mintSecret, mintToken} {
		if strings.Contains(body, s) {
			t.Errorf("%s: reply carries a secret value: %s", what, body)
		}
	}
}

func (f *mintFixture) hostProfile(t *testing.T, profile string) (awsdelegation.HostProfile, bool) {
	t.Helper()
	profiles, err := awsdelegation.ReadHostCredentialProfiles(f.credPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range profiles {
		if p.Name == profile {
			return p, true
		}
	}
	return awsdelegation.HostProfile{}, false
}

// laptopPush writes a section as the laptop's push does, behind serve's back.
func (f *mintFixture) laptopPush(t *testing.T, profile string, exp time.Time) {
	t.Helper()
	err := awsdelegation.WriteHostCredentials(f.credPath, f.credPath+".laptop.lock", profile, &awsdelegation.SessionCredentials{
		AccessKeyID: "ASIALAPTOP0000000001", SecretAccessKey: "laptopsecretvalue0000000000000000000000",
		SessionToken: "laptoptokenvalue", Expiration: exp,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAWSMintSpec(t *testing.T) {
	f := newMintFixture(t, nil)

	type spec struct {
		Type            string `json:"type"`
		AccountID       string `json:"account_id"`
		RoleARN         string `json:"role_arn"`
		Policy          string `json:"policy"`
		DurationSeconds int    `json:"duration_seconds"`
		SignInRegion    string `json:"sign_in_region"`
		PhoneMint       *bool  `json:"phone_mint"`
	}
	var got spec
	rpcOK(t, f.srv, "", "aws.mint_spec", map[string]any{"profile": "dev"}, &got)
	if got.Type != "aws_mint_spec" {
		t.Fatalf("type = %q, want aws_mint_spec", got.Type)
	}
	if got.AccountID != mintAccount {
		t.Errorf("account_id = %q", got.AccountID)
	}
	if want := "arn:aws:iam::" + mintAccount + ":role/" + mintRole; got.RoleARN != want {
		t.Errorf("role_arn = %q, want %q", got.RoleARN, want)
	}
	wantPolicy := awsdelegation.BuildRegionPolicy([]string{"us-east-2", "eu-west-1"})
	if wantPolicy == "" {
		t.Fatal("BuildRegionPolicy returned nothing")
	}
	if got.Policy != wantPolicy {
		t.Errorf("policy is not BuildRegionPolicy's bytes:\n got %s\nwant %s", got.Policy, wantPolicy)
	}
	if len(got.Policy) >= 2048 {
		t.Errorf("policy is %d bytes, want < 2048 (STS packed policy limit)", len(got.Policy))
	}
	if got.DurationSeconds != 43200 {
		t.Errorf("duration_seconds = %d, want 43200", got.DurationSeconds)
	}
	if got.SignInRegion != "us-east-2" {
		t.Errorf("sign_in_region = %q, want us-east-2", got.SignInRegion)
	}
	if got.PhoneMint == nil || !*got.PhoneMint {
		t.Errorf("phone_mint = %v, want true when unset", got.PhoneMint)
	}

	// session_policy wins, sent as is; the delegation's duration; first region.
	var short spec
	rpcOK(t, f.srv, "", "aws.mint_spec", map[string]any{"profile": "short"}, &short)
	if short.Policy != mintCustomPol {
		t.Errorf("short policy = %q, want the session_policy byte for byte", short.Policy)
	}
	if short.DurationSeconds != 3600 {
		t.Errorf("short duration_seconds = %d, want 3600", short.DurationSeconds)
	}
	if short.SignInRegion != "eu-west-1" {
		t.Errorf("short sign_in_region = %q, want eu-west-1", short.SignInRegion)
	}

	for _, c := range []struct{ profile, code string }{
		{"nocon", CodeAWSNoConsole},
		{"nolock", CodeInvalidParams},
		{"stray", CodeInvalidParams},
		{"", CodeInvalidParams},
	} {
		resp := rpc(t, f.srv, "", "aws.mint_spec", map[string]any{"profile": c.profile})
		if resp.Error == nil || resp.Error.Code != c.code {
			t.Errorf("profile %q: want %s, got %+v / %+v", c.profile, c.code, resp.Error, resp.Result)
		}
	}

	// The kill switch shows in the spec.
	off := newMintFixture(t, boolPtr(false))
	var offSpec spec
	rpcOK(t, off.srv, "", "aws.mint_spec", map[string]any{"profile": "dev"}, &offSpec)
	if offSpec.PhoneMint == nil || *offSpec.PhoneMint {
		t.Errorf("phone_mint = %v with phone_mint: false, want false", offSpec.PhoneMint)
	}
}

func TestAWSCredentialsPutNeedsOperatorFirst(t *testing.T) {
	f := newMintFixture(t, nil)
	bad := map[string]any{"profile": 42, "expiration": "not a time"}
	for _, c := range []struct {
		name   string
		caller string
		pid    int
		params map[string]any
	}{
		{"session caller, bad params", mintCaller, scopeNoPID, bad},
		{"session peer, bad params", "", mintPeer, bad},
		{"session caller", mintCaller, scopeNoPID, putParams("dev", time.Now().Add(time.Hour), false)},
	} {
		resp := scopeCall(t, f.srv, c.caller, c.pid, "aws.credentials_put", c.params)
		if resp.Error == nil || resp.Error.Code != CodeNeedsOperator {
			t.Errorf("%s: want %s, got %+v / %+v", c.name, CodeNeedsOperator, resp.Error, resp.Result)
		}
		noSecrets(t, c.name, resp)
	}
	if n := f.verifier.count(); n != 0 {
		t.Errorf("verifier called %d times for session callers", n)
	}
	if _, ok := f.hostProfile(t, "dev"); ok {
		t.Error("a session caller's put wrote the credentials file")
	}
}

func TestAWSCredentialsPutWrites(t *testing.T) {
	f := newMintFixture(t, nil)
	exp := time.Now().Add(11 * time.Hour).UTC().Truncate(time.Second)
	resp := rpc(t, f.srv, "", "aws.credentials_put", putParams("dev", exp, false))
	noSecrets(t, "put", resp)
	var got mintPutResult
	decodeResult(t, resp, &got)
	if got.Type != "aws_credentials_put" || got.Profile != "dev" || got.Owner != "phone" {
		t.Fatalf("put = %+v, want type aws_credentials_put profile dev owner phone", got)
	}
	if at, err := time.Parse(time.RFC3339, got.ExpiresAt); err != nil || !at.Equal(exp) {
		t.Errorf("expires_at = %q, want %s", got.ExpiresAt, exp.Format(time.RFC3339))
	}

	if f.verifier.count() != 1 {
		t.Fatalf("verifier called %d times, want 1", f.verifier.count())
	}
	c := f.verifier.calls[0]
	if c.AccessKeyID != mintKeyID || c.SecretAccessKey != mintSecret || c.SessionToken != mintToken {
		t.Errorf("verifier got other credentials than the put's")
	}

	sec, ok := f.hostProfile(t, "dev")
	if !ok || !sec.HasExpiry || !sec.ExpiresAt.Equal(exp) {
		t.Fatalf("host section = %+v (present %v), want expiry %s", sec, ok, exp)
	}
	raw, err := os.ReadFile(f.credPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[dev]", mintKeyID, mintSecret, mintToken} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("credentials file lacks %q", want)
		}
	}

	var row *struct {
		Kind    string
		Payload []byte
	}
	for _, r := range awsLedgerRows(t, f.srv) {
		if strings.Contains(string(r.Payload), mintSecret) || strings.Contains(string(r.Payload), mintToken) {
			t.Errorf("ledger row %s carries a secret value", r.Kind)
		}
		if string(r.Kind) == "aws.credentials_put" {
			row = &struct {
				Kind    string
				Payload []byte
			}{string(r.Kind), r.Payload}
		}
	}
	if row == nil {
		t.Fatal("no aws.credentials_put ledger row")
	}
	var payload map[string]any
	if err := json.Unmarshal(row.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["profile"] != "dev" || payload["expires_at"] != exp.Format(time.RFC3339) || payload["took_over"] != false {
		t.Errorf("aws.credentials_put payload = %s, want profile dev, expires_at, took_over false", row.Payload)
	}

	// A second put with a newer expiry from the same owner needs no take over.
	exp2 := exp.Add(30 * time.Minute)
	rpcOK(t, f.srv, "", "aws.credentials_put", putParams("dev", exp2, false), nil)
	if sec, _ := f.hostProfile(t, "dev"); !sec.ExpiresAt.Equal(exp2) {
		t.Errorf("second put expiry on file = %s, want %s", sec.ExpiresAt, exp2)
	}
}

func TestAWSCredentialsPutClampsExpiry(t *testing.T) {
	f := newMintFixture(t, nil)
	before := time.Now()
	var got mintPutResult
	rpcOK(t, f.srv, "", "aws.credentials_put", putParams("short", time.Now().Add(12*time.Hour), false), &got)
	at, err := time.Parse(time.RFC3339, got.ExpiresAt)
	if err != nil {
		t.Fatalf("expires_at %q: %v", got.ExpiresAt, err)
	}
	limit := before.Add(time.Hour)
	if at.After(limit.Add(5*time.Second)) || at.Before(limit.Add(-5*time.Second)) {
		t.Errorf("expires_at = %s, want clamped to now + 3600s (%s)", at, limit)
	}
	if sec, _ := f.hostProfile(t, "short"); !sec.ExpiresAt.Equal(at) {
		t.Errorf("file expiry %s, want the clamped %s", sec.ExpiresAt, at)
	}
}

func TestAWSCredentialsPutIdentity(t *testing.T) {
	bad := []struct {
		name    string
		account string
		arn     string
		err     error
	}{
		{"other account", "999999999999", "arn:aws:sts::999999999999:assumed-role/" + mintRole + "/aiman-phone", nil},
		{"arn in other account", mintAccount, "arn:aws:sts::999999999999:assumed-role/" + mintRole + "/aiman-phone", nil},
		{"other role", mintAccount, "arn:aws:sts::" + mintAccount + ":assumed-role/AdminRole/aiman-phone", nil},
		{"role prefix", mintAccount, "arn:aws:sts::" + mintAccount + ":assumed-role/" + mintRole + "X/aiman-phone", nil},
		{"role as session", mintAccount, "arn:aws:sts::" + mintAccount + ":assumed-role/AdminRole/" + mintRole, nil},
		{"iam user", mintAccount, "arn:aws:iam::" + mintAccount + ":user/me", nil},
		{"no session", mintAccount, "arn:aws:sts::" + mintAccount + ":assumed-role/" + mintRole, nil},
		{"sts refuses", "", "", errors.New("InvalidClientTokenId: " + mintToken)},
	}
	for _, c := range bad {
		t.Run(c.name, func(t *testing.T) {
			f := newMintFixture(t, nil)
			f.verifier.set(c.account, c.arn, c.err)
			resp := rpc(t, f.srv, "", "aws.credentials_put", putParams("dev", time.Now().Add(time.Hour), false))
			if resp.Error == nil || resp.Error.Code != CodeInvalidParams {
				t.Fatalf("want %s, got %+v / %+v", CodeInvalidParams, resp.Error, resp.Result)
			}
			noSecrets(t, c.name, resp)
			if _, ok := f.hostProfile(t, "dev"); ok {
				t.Error("refused credentials were written")
			}
			for _, r := range awsLedgerRows(t, f.srv) {
				if string(r.Kind) == "aws.credentials_put" {
					t.Error("refused put recorded aws.credentials_put")
				}
			}
		})
	}
}

func TestAWSCredentialsPutRefusals(t *testing.T) {
	f := newMintFixture(t, nil)
	now := time.Now()
	for _, c := range []struct {
		name   string
		params map[string]any
	}{
		{"undelegated", putParams("stray", now.Add(time.Hour), false)},
		{"no account", putParams("nocon", now.Add(time.Hour), false)},
		{"no region lock", putParams("nolock", now.Add(time.Hour), false)},
		{"expired", putParams("dev", now.Add(-time.Minute), false)},
		{"no secret", func() map[string]any {
			p := putParams("dev", now.Add(time.Hour), false)
			delete(p, "secret_access_key")
			return p
		}()},
		{"no token", func() map[string]any {
			p := putParams("dev", now.Add(time.Hour), false)
			delete(p, "session_token")
			return p
		}()},
		{"bad expiration", func() map[string]any {
			p := putParams("dev", now.Add(time.Hour), false)
			p["expiration"] = "soon"
			return p
		}()},
	} {
		resp := rpc(t, f.srv, "", "aws.credentials_put", c.params)
		if resp.Error == nil {
			t.Errorf("%s: want a refusal, got %+v", c.name, resp.Result)
			continue
		}
		if c.name != "no account" && resp.Error.Code != CodeInvalidParams {
			t.Errorf("%s: code = %s, want %s", c.name, resp.Error.Code, CodeInvalidParams)
		}
		noSecrets(t, c.name, resp)
	}
	if b, _ := os.ReadFile(f.credPath); len(b) != 0 {
		t.Errorf("refused puts wrote the file: %d bytes", len(b))
	}

	// Older than the expiry on file.
	exp := now.Add(10 * time.Hour).UTC().Truncate(time.Second)
	rpcOK(t, f.srv, "", "aws.credentials_put", putParams("dev", exp, false), nil)
	resp := rpc(t, f.srv, "", "aws.credentials_put", putParams("dev", exp.Add(-time.Hour), false))
	if resp.Error == nil || resp.Error.Code != CodeInvalidParams {
		t.Errorf("older put: want %s, got %+v / %+v", CodeInvalidParams, resp.Error, resp.Result)
	}
	noSecrets(t, "older put", resp)
	if sec, _ := f.hostProfile(t, "dev"); !sec.ExpiresAt.Equal(exp) {
		t.Errorf("older put changed the file expiry to %s", sec.ExpiresAt)
	}
}

func TestAWSCredentialsPutKillSwitch(t *testing.T) {
	f := newMintFixture(t, boolPtr(false))
	resp := rpc(t, f.srv, "", "aws.credentials_put", putParams("dev", time.Now().Add(time.Hour), false))
	if resp.Error == nil {
		t.Fatalf("phone_mint off: want a refusal, got %+v", resp.Result)
	}
	if !strings.Contains(resp.Error.Message, "phone_mint") {
		t.Errorf("message %q must name phone_mint", resp.Error.Message)
	}
	if _, ok := f.hostProfile(t, "dev"); ok {
		t.Error("phone_mint off: credentials written")
	}
}

// Ownership both ways (D4): the phone does not overwrite a laptop push
// without take_over.
func TestAWSCredentialsPutOwnership(t *testing.T) {
	f := newMintFixture(t, nil)
	f.laptopPush(t, "dev", time.Now().Add(time.Hour).UTC().Truncate(time.Second))

	exp := time.Now().Add(10 * time.Hour).UTC().Truncate(time.Second)
	resp := rpc(t, f.srv, "", "aws.credentials_put", putParams("dev", exp, false))
	if resp.Error == nil || resp.Error.Code != CodeAWSProfileOwned {
		t.Fatalf("put over a laptop push: want %s, got %+v / %+v", CodeAWSProfileOwned, resp.Error, resp.Result)
	}
	noSecrets(t, "owned", resp)
	if sec, _ := f.hostProfile(t, "dev"); sec.ExpiresAt.Equal(exp) {
		t.Fatal("owned profile was overwritten")
	}

	var got mintPutResult
	rpcOK(t, f.srv, "", "aws.credentials_put", putParams("dev", exp, true), &got)
	if got.Owner != "phone" {
		t.Errorf("take over owner = %q, want phone", got.Owner)
	}
	if sec, _ := f.hostProfile(t, "dev"); !sec.ExpiresAt.Equal(exp) {
		t.Fatalf("take over did not write: file expiry %s", sec.ExpiresAt)
	}
	tookOver := false
	for _, r := range awsLedgerRows(t, f.srv) {
		if string(r.Kind) != "aws.credentials_put" {
			continue
		}
		var p map[string]any
		_ = json.Unmarshal(r.Payload, &p)
		if p["took_over"] == true {
			tookOver = true
		}
	}
	if !tookOver {
		t.Error("no aws.credentials_put row with took_over true")
	}

	// The laptop pushes again: the phone is refused again, and the row no
	// longer says phone.
	f.laptopPush(t, "dev", exp.Add(time.Hour))
	resp = rpc(t, f.srv, "", "aws.credentials_put", putParams("dev", exp.Add(90*time.Minute), false))
	if resp.Error == nil || resp.Error.Code != CodeAWSProfileOwned {
		t.Errorf("put after a new laptop push: want %s, got %+v", CodeAWSProfileOwned, resp.Error)
	}
	if owner := mintStatusRows(t, f)["dev"].Owner; owner == "phone" {
		t.Errorf("owner = phone after a laptop push")
	}
}

// A phone put replaces a live console session; the console cannot take a
// phone-owned profile back without take_over.
func TestAWSCredentialsPutAndConsole(t *testing.T) {
	f := newMintFixture(t, nil)
	f.console.sessions = []awsconsole.Session{{Profile: "dev", EndsAt: time.Now().Add(10 * time.Hour)}}
	if owner := mintStatusRows(t, f)["dev"].Owner; owner != "console" {
		t.Errorf("owner with a live console session = %q, want console", owner)
	}

	rpcOK(t, f.srv, "", "aws.credentials_put", putParams("dev", time.Now().Add(11*time.Hour), true), nil)
	f.console.mu.Lock()
	ends := append([]string(nil), f.console.ends...)
	f.console.mu.Unlock()
	if len(ends) != 1 || ends[0] != "dev "+awsconsole.ReasonReplaced {
		t.Fatalf("EndSession calls = %q, want [dev %s]", ends, awsconsole.ReasonReplaced)
	}

	resp := rpc(t, f.srv, "", "aws.login_start", map[string]any{"profile": "dev", "method": "console"})
	if resp.Error == nil || resp.Error.Code != CodeAWSProfileOwned {
		t.Fatalf("console start on a phone-owned profile: want %s, got %+v / %+v", CodeAWSProfileOwned, resp.Error, resp.Result)
	}
	if starts, _, _ := f.console.counts(); starts != 0 {
		t.Fatalf("console Start called %d times on a phone-owned profile", starts)
	}
	rpcOK(t, f.srv, "", "aws.login_start", map[string]any{"profile": "dev", "method": "console", "take_over": true}, nil)
	if starts, _, _ := f.console.counts(); starts != 1 {
		t.Fatalf("console Start called %d times with take_over, want 1", starts)
	}
}

type mintStatusRow struct {
	Profile   string `json:"profile"`
	Owner     string `json:"owner"`
	MintReady *bool  `json:"mint_ready"`
}

func mintStatusRows(t *testing.T, f *mintFixture) map[string]mintStatusRow {
	t.Helper()
	var got struct {
		Profiles []mintStatusRow `json:"profiles"`
	}
	rpcOK(t, f.srv, "", "aws.status", map[string]any{}, &got)
	rows := map[string]mintStatusRow{}
	for _, r := range got.Profiles {
		rows[r.Profile] = r
	}
	return rows
}

func TestAWSStatusOwnerAndMintReady(t *testing.T) {
	f := newMintFixture(t, nil)
	rows := mintStatusRows(t, f)
	for profile, want := range map[string]bool{"dev": true, "short": true, "nolock": false, "nocon": false} {
		r := rows[profile]
		if r.MintReady == nil || *r.MintReady != want {
			t.Errorf("%s mint_ready = %v, want %v", profile, r.MintReady, want)
		}
	}

	rpcOK(t, f.srv, "", "aws.credentials_put", putParams("dev", time.Now().Add(time.Hour), false), nil)
	if owner := mintStatusRows(t, f)["dev"].Owner; owner != "phone" {
		t.Errorf("dev owner after a phone put = %q, want phone", owner)
	}
	for _, r := range mintStatusRows(t, f) {
		switch r.Owner {
		case "", "laptop", "console", "phone", "unknown":
		default:
			t.Errorf("%s owner = %q, not one of laptop, console, phone, unknown", r.Profile, r.Owner)
		}
	}

	off := newMintFixture(t, boolPtr(false))
	if r := mintStatusRows(t, off)["dev"]; r.MintReady == nil || *r.MintReady {
		t.Errorf("dev mint_ready with phone_mint off = %v, want false", r.MintReady)
	}
}

func TestOpenAPIHasAWSPhoneMint(t *testing.T) {
	spec := loadOpenAPI(t)
	methods := specEnum(t, spec, "RpcRequest", "properties", "method")
	for _, m := range []string{"aws.mint_spec", "aws.credentials_put"} {
		if !slices.Contains(methods, m) {
			t.Errorf("RpcRequest.method lacks %s", m)
		}
	}
	codes := specEnum(t, spec, "RpcError", "properties", "code")
	if !slices.Contains(codes, "aws_profile_owned") {
		t.Error("RpcError.code lacks aws_profile_owned")
	}
	if CodeAWSProfileOwned != "aws_profile_owned" {
		t.Errorf("CodeAWSProfileOwned = %q", CodeAWSProfileOwned)
	}
	schemas := mapAt(spec, spec, "components", "schemas")
	for _, name := range []string{"AWSMintSpecResult", "AWSCredentialsPutResult"} {
		if schemas[name] == nil {
			t.Errorf("components.schemas lacks %s", name)
		}
	}
	results := resultSchemasByType(t, spec)
	if m, ok := results["aws_mint_spec"]; !ok {
		t.Error("RpcResponse.result has no aws_mint_spec variant")
	} else {
		assertProps(t, "aws_mint_spec", m, "account_id", "role_arn", "policy", "duration_seconds", "sign_in_region", "phone_mint")
	}
	if m, ok := results["aws_credentials_put"]; !ok {
		t.Error("RpcResponse.result has no aws_credentials_put variant")
	} else {
		assertProps(t, "aws_credentials_put", m, "profile", "expires_at", "owner")
	}
	if status, ok := results["aws_status"]; ok {
		item := mapAt(spec, mapAt(spec, mapAt(spec, status, "properties", "profiles"), "items"))
		assertProps(t, "aws_status.profiles[]", item, "owner", "mint_ready")
	}
}
