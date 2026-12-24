package server

// Serve adopts a delegation's managed session policy once a client reports a
// grants change (aws.grants_changed). The ARN is computed at read time from
// the grants record; a config session_policy_arn still wins.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/awscli"
	"github.com/bouwerp/aiman/internal/awsconsole"
	"github.com/bouwerp/aiman/internal/awslogin"
	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
)

const adoptOtherARN = "arn:aws:iam::420259807815:policy/aiman/hand-made"

// adoptServer: dev has an account and regions and no ARN; cfg has the
// computed ARN in config; other has a different ARN in config; nocon has no
// account id; nolock has no regions.
func adoptServer(t *testing.T) (*Server, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	srv, _, _ := ptyServer(t, todoSession(grantsP6Caller))
	sso := &fakeAWSLogin{logins: map[string]awslogin.Login{}, login: awslogin.Login{ID: "66666666666666666666666666666666", State: awslogin.StatePending}}
	base := config.ServeAWSDelegation{AccountID: grantsP6Account, RoleName: "TemporaryDelegatedRole", Regions: grantsP6Regions, DurationSeconds: 43200}
	dev, cfg, other := base, base, base
	dev.Profile = "dev"
	cfg.Profile = "cfg"
	cfg.SessionPolicyARN = awsdelegation.SessionPolicyARN(grantsP6Account, "cfg")
	other.Profile = "other"
	other.SessionPolicyARN = adoptOtherARN
	credPath := filepath.Join(t.TempDir(), "credentials")
	srv.SetAWS(config.ServeAWSConfig{Delegations: []config.ServeAWSDelegation{
		dev, cfg, other,
		{Profile: "nocon", Regions: []string{"eu-west-1"}},
		{Profile: "nolock", AccountID: grantsP6Account, RoleName: "TemporaryDelegatedRole"},
	}}, credPath, sso)
	return srv, credPath
}

func adoptGrantsChanged(t *testing.T, srv *Server, profile string) {
	t.Helper()
	rpcOK(t, srv, "", "aws.grants_changed", map[string]any{"profile": profile, "version": "v2", "statements": 1, "sha256": grantsP6SHA}, nil)
}

func adoptMintSpec(t *testing.T, srv *Server, profile string) p2MintSpec {
	t.Helper()
	var got p2MintSpec
	rpcOK(t, srv, "", "aws.mint_spec", map[string]any{"profile": profile}, &got)
	return got
}

func adoptInUse(t *testing.T, srv *Server, profile string) *bool {
	t.Helper()
	var got struct {
		InUse *bool `json:"in_use"`
	}
	rpcOK(t, srv, "", "aws.session_policy_spec", map[string]any{"profile": profile}, &got)
	return got.InUse
}

func TestAWSMintSpecAdoptedAfterGrantsChanged(t *testing.T) {
	srv, _ := adoptServer(t)
	before := adoptMintSpec(t, srv, "dev")
	if before.PolicyARNs != nil && len(*before.PolicyARNs) != 0 {
		t.Fatalf("policy_arns before any grants change = %v, want none", *before.PolicyARNs)
	}
	if before.Policy == nil || *before.Policy == "" {
		t.Fatal("policy before any grants change is empty, want the region policy")
	}
	adoptGrantsChanged(t, srv, "dev")
	after := adoptMintSpec(t, srv, "dev")
	want := awsdelegation.SessionPolicyARN(grantsP6Account, "dev")
	if after.PolicyARNs == nil || !slices.Equal(*after.PolicyARNs, []string{want}) {
		t.Errorf("policy_arns = %v, want [%s]", after.PolicyARNs, want)
	}
	if after.Policy == nil || *after.Policy != "" {
		t.Errorf("policy = %v, want present and empty", after.Policy)
	}
}

func TestAWSMintSpecAdoptedConfigWins(t *testing.T) {
	srv, _ := adoptServer(t)
	adoptGrantsChanged(t, srv, "other")
	got := adoptMintSpec(t, srv, "other")
	if got.PolicyARNs == nil || !slices.Equal(*got.PolicyARNs, []string{adoptOtherARN}) {
		t.Errorf("policy_arns = %v, want the config ARN [%s]", got.PolicyARNs, adoptOtherARN)
	}
}

// A record a previous serve wrote adopts at once: the ARN is computed at read
// time, never stored.
func TestAWSGrantsAdoptOldRecord(t *testing.T) {
	srv, credPath := adoptServer(t)
	if err := os.WriteFile(credPath+".aiman-grants.json", []byte(`{"dev":{"version":"v1","statements":0}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := adoptMintSpec(t, srv, "dev")
	want := awsdelegation.SessionPolicyARN(grantsP6Account, "dev")
	if got.PolicyARNs == nil || !slices.Equal(*got.PolicyARNs, []string{want}) {
		t.Errorf("policy_arns = %v, want [%s]", got.PolicyARNs, want)
	}
}

func TestAWSGrantsAdoptRecordHoldsNoARN(t *testing.T) {
	srv, credPath := adoptServer(t)
	adoptGrantsChanged(t, srv, "dev")
	raw, err := os.ReadFile(credPath + ".aiman-grants.json")
	if err != nil {
		t.Fatal(err)
	}
	var recs map[string]map[string]any
	if err := json.Unmarshal(raw, &recs); err != nil {
		t.Fatal(err)
	}
	keys := []string{}
	for k := range recs["dev"] {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"statements", "version"}) {
		t.Errorf("grants record keys = %v, want statements, version", keys)
	}
}

func TestAWSGrantsAdoptRefusals(t *testing.T) {
	srv, _ := adoptServer(t)
	for _, tc := range []struct{ profile, code string }{
		{"nocon", CodeAWSNoConsole},
		{"nolock", CodeInvalidParams},
	} {
		resp := rpc(t, srv, "", "aws.grants_changed", map[string]any{"profile": tc.profile, "version": "v2", "statements": 1, "sha256": grantsP6SHA})
		if resp.Error == nil {
			t.Errorf("%s: want %s, got result %+v", tc.profile, tc.code, resp.Result)
			continue
		}
		if resp.Error.Code != tc.code {
			t.Errorf("%s: code = %s (%q), want %s", tc.profile, resp.Error.Code, resp.Error.Message, tc.code)
		}
		if _, ok := srv.aws.grants.get(tc.profile); ok {
			t.Errorf("%s: a refused call kept a grants record", tc.profile)
		}
	}
	for _, r := range awsLedgerRows(t, srv) {
		if string(r.Kind) == "aws.grants_changed" {
			t.Errorf("a refused call recorded a ledger row: %s", r.Payload)
		}
	}
}

func TestAWSGrantsAdoptInUse(t *testing.T) {
	srv, _ := adoptServer(t)
	if v := adoptInUse(t, srv, "dev"); v == nil || *v {
		t.Errorf("dev in_use before = %v, want false", v)
	}
	adoptGrantsChanged(t, srv, "dev")
	if v := adoptInUse(t, srv, "dev"); v == nil || !*v {
		t.Errorf("dev in_use after = %v, want true", v)
	}
	if v := adoptInUse(t, srv, "cfg"); v == nil || !*v {
		t.Errorf("cfg in_use = %v, want true (config ARN is the spec ARN)", v)
	}
	adoptGrantsChanged(t, srv, "other")
	if v := adoptInUse(t, srv, "other"); v == nil || *v {
		t.Errorf("other in_use = %v, want false (config names another ARN)", v)
	}
}

// adoptAssumes records the console engine's assume-role inputs.
type adoptAssumes struct {
	mu  sync.Mutex
	ins []awsconsole.AssumeRoleInput
}

func (a *adoptAssumes) last(t *testing.T) awsconsole.AssumeRoleInput {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.ins) == 0 {
		t.Fatal("no assume-role call")
	}
	return a.ins[len(a.ins)-1]
}

type adoptWriter struct{}

func (adoptWriter) WriteHostCredentials(string, *awsdelegation.SessionCredentials) error { return nil }

// adoptConsole resumes a live dev console session in a real engine whose
// resolver is the server's effective ARN.
func adoptConsole(t *testing.T, srv *Server) *adoptAssumes {
	t.Helper()
	home := t.TempDir()
	now := time.Now()
	saved, _ := json.Marshal([]map[string]any{{"profile": "dev", "ends_at": now.Add(6 * time.Hour), "expires_at": now.Add(30 * time.Minute)}})
	state := filepath.Join(home, ".aiman", "aws-console-sessions.json")
	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := &adoptAssumes{}
	m := awsconsole.New(awsconsole.Options{
		Home: home,
		Identity: func(context.Context, string) (string, string, error) {
			return grantsP6Account, "arn:aws:iam::" + grantsP6Account + ":user/" + awsdelegation.DefaultSigninUserName, nil
		},
		AssumeRole: func(_ context.Context, _ string, in awsconsole.AssumeRoleInput) (*awsdelegation.SessionCredentials, error) {
			rec.mu.Lock()
			rec.ins = append(rec.ins, in)
			rec.mu.Unlock()
			return &awsdelegation.SessionCredentials{AccessKeyID: "ASIAADOPT00000000001", SecretAccessKey: "s", SessionToken: "t", Expiration: time.Now().Add(time.Hour)}, nil
		},
		Writer:     adoptWriter{},
		After:      func(time.Duration) <-chan time.Time { return nil },
		PolicyARNs: srv.AWSSessionPolicyARNs,
	})
	t.Cleanup(m.Close)
	m.Resume(context.Background(), []awsconsole.Delegation{{Profile: "dev", AccountID: grantsP6Account, RoleName: "TemporaryDelegatedRole", Regions: grantsP6Regions}})
	if len(m.Sessions()) != 1 {
		t.Fatalf("Sessions = %+v, want dev resumed", m.Sessions())
	}
	srv.SetAWSConsole(m, func() awscli.Info { return awscli.Info{Version: "2.33.1", Path: "aws", State: awscli.StateOK} })
	return rec
}

func TestConsoleRefreshAdoptedMintsWithPolicyARNs(t *testing.T) {
	srv, _ := adoptServer(t)
	rec := adoptConsole(t, srv)
	rpcOK(t, srv, "", "aws.console_refresh", map[string]any{"profile": "dev"}, nil)
	if in := rec.last(t); len(in.PolicyARNs) != 0 || in.Policy == "" {
		t.Fatalf("refresh before grants change: PolicyARNs %v, Policy empty %v; want the inline policy", in.PolicyARNs, in.Policy == "")
	}
	adoptGrantsChanged(t, srv, "dev")
	rpcOK(t, srv, "", "aws.console_refresh", map[string]any{"profile": "dev"}, nil)
	in := rec.last(t)
	want := awsdelegation.SessionPolicyARN(grantsP6Account, "dev")
	if !slices.Equal(in.PolicyARNs, []string{want}) {
		t.Errorf("PolicyARNs = %v, want [%s]", in.PolicyARNs, want)
	}
	if in.Policy != "" {
		t.Errorf("Policy = %q, want empty with a managed session policy", in.Policy)
	}
}
