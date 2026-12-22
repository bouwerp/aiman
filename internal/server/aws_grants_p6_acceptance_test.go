package server

// Acceptance tests for docs/specs/aws-grants.md §4 (piece P6):
// aws.session_policy_spec and aws.grants_changed. Children must not edit
// this file.
//
//   - aws.session_policy_spec {profile} → {type:"aws_session_policy_spec",
//     profile, policy_name, path, policy_arn, lock_statements, max_bytes,
//     grants_version?, grants_count?}. No account id is aws_no_console; no
//     regions or an unknown profile is invalid_params.
//   - aws.grants_changed {profile, version, statements, sha256} →
//     {type:"aws_grants_changed"}. Operator only. Records aws.grants_changed
//     on domain.AWSLoginLedger with exactly those four fields, and aws.status
//     rows carry grants_count and grants_version afterwards.

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"github.com/bouwerp/aiman/internal/awslogin"
	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
)

const (
	grantsP6Account = "420259807815"
	grantsP6Caller  = "sess-aws-grants"
	grantsP6Peer    = 7373
	grantsP6SHA     = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
)

var grantsP6Regions = []string{"us-east-2", "eu-west-1"}

// grantsP6Server: dev has an account and regions; nocon has no account id;
// nolock has an account and no regions.
func grantsP6Server(t *testing.T) *Server {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	srv, _, _ := ptyServer(t, todoSession(grantsP6Caller))
	srv.procInSession = func(pid int) bool { return pid == grantsP6Peer }
	sso := &fakeAWSLogin{logins: map[string]awslogin.Login{}, login: awslogin.Login{ID: "77777777777777777777777777777777", State: awslogin.StatePending}}
	srv.SetAWS(config.ServeAWSConfig{Delegations: []config.ServeAWSDelegation{
		{Profile: "dev", AccountID: grantsP6Account, RoleName: "TemporaryDelegatedRole", Regions: grantsP6Regions, DurationSeconds: 43200},
		{Profile: "nocon", Regions: []string{"eu-west-1"}, SSOStartURL: "https://example.awsapps.com/start", SSORegion: "us-east-2", SSOAccountID: "120345345908"},
		{Profile: "nolock", AccountID: grantsP6Account, RoleName: "TemporaryDelegatedRole"},
	}}, filepath.Join(t.TempDir(), "credentials"), sso)
	return srv
}

type grantsP6Spec struct {
	Type           string            `json:"type"`
	Profile        string            `json:"profile"`
	PolicyName     string            `json:"policy_name"`
	Path           string            `json:"path"`
	PolicyARN      string            `json:"policy_arn"`
	LockStatements []json.RawMessage `json:"lock_statements"`
	MaxBytes       int               `json:"max_bytes"`
	GrantsVersion  *string           `json:"grants_version"`
	GrantsCount    *int              `json:"grants_count"`
}

func grantsP6Compact(t *testing.T, b []byte) string {
	t.Helper()
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		t.Fatalf("not JSON: %v: %s", err, b)
	}
	return buf.String()
}

func TestSessionPolicySpecAnswer(t *testing.T) {
	srv := grantsP6Server(t)
	var got grantsP6Spec
	rpcOK(t, srv, "", "aws.session_policy_spec", map[string]any{"profile": "dev"}, &got)
	if got.Type != "aws_session_policy_spec" {
		t.Errorf("type = %q", got.Type)
	}
	if got.Profile != "dev" {
		t.Errorf("profile = %q", got.Profile)
	}
	if want := awsdelegation.SessionPolicyName("dev"); got.PolicyName != want {
		t.Errorf("policy_name = %q, want %q", got.PolicyName, want)
	}
	if got.Path != "/aiman/" {
		t.Errorf("path = %q, want /aiman/", got.Path)
	}
	if want := awsdelegation.SessionPolicyARN(grantsP6Account, "dev"); got.PolicyARN != want {
		t.Errorf("policy_arn = %q, want %q", got.PolicyARN, want)
	}
	if got.MaxBytes != awsdelegation.MaxManagedPolicyBytes {
		t.Errorf("max_bytes = %d, want 6144", got.MaxBytes)
	}
	want, err := awsdelegation.SessionLockStatements(grantsP6Regions)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.LockStatements) != len(want) {
		t.Fatalf("lock_statements = %d, want %d", len(got.LockStatements), len(want))
	}
	for i := range want {
		if g, w := grantsP6Compact(t, got.LockStatements[i]), grantsP6Compact(t, want[i]); g != w {
			t.Errorf("lock_statements[%d] = %s, want %s", i, g, w)
		}
	}
	if got.GrantsVersion != nil || got.GrantsCount != nil {
		t.Errorf("grants_version/grants_count set before any aws.grants_changed: %v %v", got.GrantsVersion, got.GrantsCount)
	}
}

func TestSessionPolicySpecRefusals(t *testing.T) {
	srv := grantsP6Server(t)
	for _, tc := range []struct {
		profile, code string
	}{
		{"nocon", CodeAWSNoConsole},
		{"nolock", CodeInvalidParams},
		{"missing", CodeInvalidParams},
		{"", CodeInvalidParams},
	} {
		resp := rpc(t, srv, "", "aws.session_policy_spec", map[string]any{"profile": tc.profile})
		if resp.Error == nil {
			t.Errorf("%q: want %s, got result %+v", tc.profile, tc.code, resp.Result)
			continue
		}
		if resp.Error.Code != tc.code {
			t.Errorf("%q: code = %s (%q), want %s", tc.profile, resp.Error.Code, resp.Error.Message, tc.code)
		}
	}
}

func grantsChangedParams() map[string]any {
	return map[string]any{"profile": "dev", "version": "v3", "statements": 2, "sha256": grantsP6SHA}
}

func TestGrantsChangedRecordsLedgerAndStatus(t *testing.T) {
	srv := grantsP6Server(t)
	var got struct {
		Type string `json:"type"`
	}
	rpcOK(t, srv, "", "aws.grants_changed", grantsChangedParams(), &got)
	if got.Type != "aws_grants_changed" {
		t.Errorf("type = %q, want aws_grants_changed", got.Type)
	}

	var payload map[string]any
	n := 0
	for _, r := range awsLedgerRows(t, srv) {
		if string(r.Kind) != "aws.grants_changed" {
			continue
		}
		n++
		if err := json.Unmarshal(r.Payload, &payload); err != nil {
			t.Fatal(err)
		}
	}
	if n != 1 {
		t.Fatalf("aws.grants_changed rows = %d, want 1", n)
	}
	keys := make([]string, 0, len(payload))
	for k := range payload {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"profile", "sha256", "statements", "version"}) {
		t.Errorf("payload keys = %v, want profile, sha256, statements, version only", keys)
	}
	if payload["profile"] != "dev" || payload["version"] != "v3" || payload["sha256"] != grantsP6SHA {
		t.Errorf("payload = %v", payload)
	}
	if s, ok := payload["statements"].(float64); !ok || s != 2 {
		t.Errorf("payload statements = %v, want 2", payload["statements"])
	}

	var status struct {
		Profiles []struct {
			Profile       string  `json:"profile"`
			GrantsCount   *int    `json:"grants_count"`
			GrantsVersion *string `json:"grants_version"`
		} `json:"profiles"`
	}
	rpcOK(t, srv, "", "aws.status", map[string]any{}, &status)
	found := false
	for _, r := range status.Profiles {
		if r.Profile != "dev" {
			continue
		}
		found = true
		if r.GrantsCount == nil || *r.GrantsCount != 2 {
			t.Errorf("aws.status dev grants_count = %v, want 2", r.GrantsCount)
		}
		if r.GrantsVersion == nil || *r.GrantsVersion != "v3" {
			t.Errorf("aws.status dev grants_version = %v, want v3", r.GrantsVersion)
		}
	}
	if !found {
		t.Fatalf("aws.status has no dev row: %+v", status.Profiles)
	}

	var spec grantsP6Spec
	rpcOK(t, srv, "", "aws.session_policy_spec", map[string]any{"profile": "dev"}, &spec)
	if spec.GrantsCount == nil || *spec.GrantsCount != 2 {
		t.Errorf("spec grants_count = %v, want 2", spec.GrantsCount)
	}
	if spec.GrantsVersion == nil || *spec.GrantsVersion != "v3" {
		t.Errorf("spec grants_version = %v, want v3", spec.GrantsVersion)
	}
}

func TestGrantsChangedRefusesSessionCaller(t *testing.T) {
	srv := grantsP6Server(t)
	for _, tc := range []struct {
		name   string
		caller string
		pid    int
	}{
		{name: "named caller", caller: grantsP6Caller, pid: scopeNoPID},
		{name: "peer in session", pid: grantsP6Peer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := scopeCall(t, srv, tc.caller, tc.pid, "aws.grants_changed", grantsChangedParams())
			if resp.Error == nil {
				t.Fatalf("want needs_operator, got result %+v", resp.Result)
			}
			if resp.Error.Code != CodeNeedsOperator {
				t.Fatalf("code = %s (%q), want %s", resp.Error.Code, resp.Error.Message, CodeNeedsOperator)
			}
		})
	}
	for _, r := range awsLedgerRows(t, srv) {
		if string(r.Kind) == "aws.grants_changed" {
			t.Errorf("a refused call recorded a ledger row: %s", r.Payload)
		}
	}
}
