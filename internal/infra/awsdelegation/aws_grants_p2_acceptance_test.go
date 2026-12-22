package awsdelegation

// Acceptance tests for docs/specs/aws-grants.md §2 (piece P2). Children must not edit this file.
//
// API these tests fix (internal/infra/awsdelegation):
//
//	// CredentialOptions gains PolicyARNs: managed session policies passed as
//	// --policy-arns arn=<a> (one value per ARN). Non-empty means assume-role
//	// runs with no --policy, even when SessionPolicy is also set. Empty keeps
//	// today's argv exactly. When the root fallback (GetSessionToken) would run,
//	// GetTemporaryCredentials returns an error naming root instead.
//	PolicyARNs []string
//
//	// SigninAssumePolicy(roleARN) keeps its signature and adds a statement
//	// allowing iam:GetPolicy and iam:GetPolicyVersion on
//	// arn:aws:iam::<account of roleARN>:policy/aiman/aiman-session-*.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	p2RoleARN   = "arn:aws:iam::123456789012:role/aiman-delegated"
	p2PolicyARN = "arn:aws:iam::123456789012:policy/aiman/aiman-session-acme"
	p2Inline    = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:*","Resource":"*"}]}`
	p2Creds     = `{"Credentials":{"AccessKeyId":"ASIAP2TEST","SecretAccessKey":"p2secret","SessionToken":"p2token","Expiration":"2026-12-22T12:00:00Z"}}`
)

// p2RecordAWS replaces runAWS and records every argv. answer decides each reply.
func p2RecordAWS(t *testing.T, answer func(args []string) ([]byte, error)) func() [][]string {
	t.Helper()
	var mu sync.Mutex
	var calls [][]string
	prev := runAWS
	t.Cleanup(func() { runAWS = prev })
	runAWS = func(_ context.Context, args ...string) ([]byte, error) {
		mu.Lock()
		calls = append(calls, append([]string(nil), args...))
		mu.Unlock()
		return answer(args)
	}
	return func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(calls)
	}
}

// p2PolicyARNValues returns every arn=<a> value given to --policy-arns, in
// either form: one flag with several values, or the flag repeated.
func p2PolicyARNValues(argv []string) []string {
	var out []string
	for i := 0; i < len(argv); i++ {
		if argv[i] != "--policy-arns" {
			continue
		}
		for j := i + 1; j < len(argv) && strings.HasPrefix(argv[j], "arn="); j++ {
			out = append(out, strings.TrimPrefix(argv[j], "arn="))
		}
	}
	return out
}

func p2IsAssumeRole(argv []string) bool {
	return slices.Contains(argv, "assume-role")
}

func TestPolicyARNAssumeRoleArgs(t *testing.T) {
	calls := p2RecordAWS(t, func([]string) ([]byte, error) { return []byte(p2Creds), nil })
	creds, err := GetTemporaryCredentials(context.Background(), "lab", CredentialOptions{
		RoleARN:    p2RoleARN,
		PolicyARNs: []string{p2PolicyARN},
	})
	if err != nil {
		t.Fatalf("GetTemporaryCredentials: %v", err)
	}
	if creds == nil || creds.AccessKeyID != "ASIAP2TEST" || creds.RootSession {
		t.Fatalf("creds = %+v, want the assumed role's", creds)
	}
	got := calls()
	if len(got) != 1 || !p2IsAssumeRole(got[0]) {
		t.Fatalf("aws calls = %v, want one sts assume-role", got)
	}
	argv := got[0]
	if v := p2PolicyARNValues(argv); !slices.Equal(v, []string{p2PolicyARN}) {
		t.Errorf("--policy-arns values = %v, want [%s]; argv %v", v, p2PolicyARN, argv)
	}
	i := slices.Index(argv, "--policy-arns")
	if i < 0 || i+1 >= len(argv) || argv[i+1] != "arn="+p2PolicyARN {
		t.Errorf("argv %v: want --policy-arns followed by arn=%s", argv, p2PolicyARN)
	}
	if slices.Contains(argv, "--policy") {
		t.Errorf("argv %v carries --policy with PolicyARNs set", argv)
	}
}

// PolicyARNs wins over an inline SessionPolicy: no --policy at all.
func TestPolicyARNWinsOverInlinePolicy(t *testing.T) {
	calls := p2RecordAWS(t, func([]string) ([]byte, error) { return []byte(p2Creds), nil })
	if _, err := GetTemporaryCredentials(context.Background(), "lab", CredentialOptions{
		RoleARN:       p2RoleARN,
		SessionPolicy: p2Inline,
		PolicyARNs:    []string{p2PolicyARN},
	}); err != nil {
		t.Fatalf("GetTemporaryCredentials: %v", err)
	}
	got := calls()
	if len(got) != 1 {
		t.Fatalf("aws calls = %v, want one", got)
	}
	argv := got[0]
	if slices.Contains(argv, "--policy") || strings.Contains(strings.Join(argv, " "), p2Inline) {
		t.Errorf("argv %v carries the inline policy with PolicyARNs set", argv)
	}
	if v := p2PolicyARNValues(argv); !slices.Equal(v, []string{p2PolicyARN}) {
		t.Errorf("--policy-arns values = %v, want [%s]", v, p2PolicyARN)
	}
}

func TestPolicyARNSeveral(t *testing.T) {
	second := "arn:aws:iam::123456789012:policy/aiman/aiman-session-other"
	calls := p2RecordAWS(t, func([]string) ([]byte, error) { return []byte(p2Creds), nil })
	if _, err := GetTemporaryCredentials(context.Background(), "lab", CredentialOptions{
		RoleARN:    p2RoleARN,
		PolicyARNs: []string{p2PolicyARN, second},
	}); err != nil {
		t.Fatalf("GetTemporaryCredentials: %v", err)
	}
	got := calls()
	if len(got) != 1 {
		t.Fatalf("aws calls = %v, want one", got)
	}
	if v := p2PolicyARNValues(got[0]); !slices.Equal(v, []string{p2PolicyARN, second}) {
		t.Errorf("--policy-arns values = %v, want both ARNs in order; argv %v", v, got[0])
	}
}

// Empty PolicyARNs keeps today's argv exactly, with and without an inline policy.
func TestPolicyARNEmptyKeepsArgv(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts CredentialOptions
		want []string
	}{
		{
			name: "inline policy",
			opts: CredentialOptions{RoleARN: p2RoleARN, SessionPolicy: p2Inline, DurationSeconds: 3600},
			want: []string{"sts", "assume-role", "--role-arn", p2RoleARN, "--role-session-name", "aiman", "--output", "json",
				"--profile", "lab", "--policy", p2Inline,
				"--region", "us-east-1", "--endpoint-url", "https://sts.us-east-1.amazonaws.com",
				"--duration-seconds", "3600"},
		},
		{
			name: "role only",
			opts: CredentialOptions{RoleARN: p2RoleARN, DurationSeconds: 3600, PolicyARNs: []string{}},
			want: []string{"sts", "assume-role", "--role-arn", p2RoleARN, "--role-session-name", "aiman", "--output", "json",
				"--profile", "lab",
				"--region", "us-east-1", "--endpoint-url", "https://sts.us-east-1.amazonaws.com",
				"--duration-seconds", "3600"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := p2RecordAWS(t, func([]string) ([]byte, error) { return []byte(p2Creds), nil })
			if _, err := GetTemporaryCredentials(context.Background(), "lab", tc.opts); err != nil {
				t.Fatalf("GetTemporaryCredentials: %v", err)
			}
			got := calls()
			if len(got) != 1 || !slices.Equal(got[0], tc.want) {
				t.Errorf("argv =\n%v\nwant\n%v", got, tc.want)
			}
		})
	}
}

// The MaxSessionDuration retry keeps the managed policy and adds no inline one.
func TestPolicyARNKeptOnDurationRetry(t *testing.T) {
	calls := p2RecordAWS(t, func(args []string) ([]byte, error) {
		if slices.Contains(args, "--duration-seconds") {
			return []byte("An error occurred (ValidationError): The requested DurationSeconds exceeds the MaxSessionDuration set for this role."), fmt.Errorf("exit status 254")
		}
		return []byte(p2Creds), nil
	})
	if _, err := GetTemporaryCredentials(context.Background(), "lab", CredentialOptions{
		RoleARN:    p2RoleARN,
		PolicyARNs: []string{p2PolicyARN},
	}); err != nil {
		t.Fatalf("GetTemporaryCredentials: %v", err)
	}
	got := calls()
	if len(got) != 2 {
		t.Fatalf("aws calls = %v, want the default duration then a retry without it", got)
	}
	for i, argv := range got {
		if v := p2PolicyARNValues(argv); !slices.Equal(v, []string{p2PolicyARN}) {
			t.Errorf("call %d --policy-arns = %v, want [%s]", i, v, p2PolicyARN)
		}
		if slices.Contains(argv, "--policy") {
			t.Errorf("call %d carries --policy: %v", i, argv)
		}
	}
}

// Root cannot assume a role, and GetSessionToken cannot carry a managed
// policy: with PolicyARNs set the fallback refuses instead of minting an
// unrestricted root session.
func TestPolicyARNRootFallbackRefuses(t *testing.T) {
	calls := p2RecordAWS(t, func(args []string) ([]byte, error) {
		if p2IsAssumeRole(args) {
			return []byte("An error occurred (AccessDenied) when calling the AssumeRole operation: Roles may not be assumed by root accounts."), fmt.Errorf("exit status 254")
		}
		return []byte(p2Creds), nil
	})
	creds, err := GetTemporaryCredentials(context.Background(), "lab", CredentialOptions{
		RoleARN:    p2RoleARN,
		PolicyARNs: []string{p2PolicyARN},
	})
	if err == nil {
		t.Fatalf("want an error, got creds %+v", creds)
	}
	if creds != nil {
		t.Errorf("creds = %+v alongside the error, want nil", creds)
	}
	if !strings.Contains(strings.ToLower(err.Error()), "root") {
		t.Errorf("error %q does not name root", err)
	}
	for _, argv := range calls() {
		if slices.Contains(argv, "get-session-token") {
			t.Errorf("get-session-token ran with PolicyARNs set: %v", argv)
		}
	}
}

// Without PolicyARNs the root fallback still mints a session token.
func TestPolicyARNEmptyRootFallbackUnchanged(t *testing.T) {
	p2RecordAWS(t, func(args []string) ([]byte, error) {
		if p2IsAssumeRole(args) {
			return []byte("An error occurred (AccessDenied) when calling the AssumeRole operation: Roles may not be assumed by root accounts."), fmt.Errorf("exit status 254")
		}
		return []byte(p2Creds), nil
	})
	creds, err := GetTemporaryCredentials(context.Background(), "lab", CredentialOptions{RoleARN: p2RoleARN, SessionPolicy: p2Inline})
	if err != nil || creds == nil || !creds.RootSession {
		t.Fatalf("creds = %+v, err = %v; want a root session token", creds, err)
	}
}

func TestPolicyARNSigninAssumePolicyReadsSessionPolicy(t *testing.T) {
	doc, err := SigninAssumePolicy(p2RoleARN)
	if err != nil {
		t.Fatalf("SigninAssumePolicy: %v", err)
	}
	var parsed struct {
		Version   string
		Statement []struct {
			Effect   string
			Action   any
			Resource any
		}
	}
	if err := json.Unmarshal(doc, &parsed); err != nil {
		t.Fatalf("policy is not JSON: %v\n%s", err, doc)
	}
	if parsed.Version != "2012-10-17" {
		t.Errorf("Version = %q", parsed.Version)
	}
	list := func(v any) []string {
		switch x := v.(type) {
		case string:
			return []string{x}
		case []any:
			var out []string
			for _, e := range x {
				if s, ok := e.(string); ok {
					out = append(out, s)
				}
			}
			return out
		}
		return nil
	}
	wantResource := "arn:aws:iam::123456789012:policy/aiman/aiman-session-*"
	var assume, read bool
	for _, st := range parsed.Statement {
		if st.Effect != "Allow" {
			continue
		}
		acts, res := list(st.Action), list(st.Resource)
		if slices.Contains(acts, "sts:AssumeRole") && slices.Contains(res, p2RoleARN) {
			assume = true
		}
		if slices.Contains(acts, "iam:GetPolicy") && slices.Contains(acts, "iam:GetPolicyVersion") {
			read = true
			if !slices.Equal(res, []string{wantResource}) {
				t.Errorf("GetPolicy statement Resource = %v, want [%s]", res, wantResource)
			}
			for _, a := range acts {
				if a != "iam:GetPolicy" && a != "iam:GetPolicyVersion" {
					t.Errorf("GetPolicy statement also allows %q", a)
				}
			}
		}
	}
	if !assume {
		t.Errorf("policy lost the sts:AssumeRole statement on %s:\n%s", p2RoleARN, doc)
	}
	if !read {
		t.Errorf("policy has no Allow statement for iam:GetPolicy and iam:GetPolicyVersion:\n%s", doc)
	}
}
