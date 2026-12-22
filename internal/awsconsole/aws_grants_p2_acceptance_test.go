package awsconsole

// Acceptance tests for docs/specs/aws-grants.md §2 (piece P2). Children must not edit this file.
//
// API these tests fix (internal/awsconsole):
//
//	// Delegation gains the customer managed session policy (from
//	// config.ServeAWSDelegation.SessionPolicyARN; serve's login_start and
//	// resumeAWSConsole copy it).
//	SessionPolicyARN string
//
//	// AssumeRoleInput gains the managed policies of one mint.
//	PolicyARNs []string
//
// Behaviour:
//   - Every mint (the first and each refresh) of a delegation with
//     SessionPolicyARN sends PolicyARNs == [SessionPolicyARN] and Policy == "",
//     even when SessionPolicy or Regions are also set. Without it, today's
//     Policy and no PolicyARNs.
//   - CLI.AssumeRole passes --policy-arns arn=<a> per ARN and no --policy when
//     PolicyARNs is set.
//   - SetupScript's sign-in user policy carries iam:GetPolicy and
//     iam:GetPolicyVersion on arn:aws:iam::<account>:policy/aiman/aiman-session-*.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
)

const p2ConsolePolicyARN = "arn:aws:iam::420259807815:policy/aiman/aiman-session-dev"

func p2ARNDelegation() Delegation {
	d := devDelegation()
	d.SessionPolicyARN = p2ConsolePolicyARN
	return d
}

func p2SignIn(t *testing.T, d Delegation) *harness {
	t.Helper()
	h := newHarness(t, readTranscript(t, "aws-login-remote-first.transcript"))
	l := h.start(d)
	if _, err := h.m.SubmitCode(l.ID, consoleCode); err != nil {
		t.Fatal(err)
	}
	h.awaitState(l.ID, StateDone)
	return h
}

func p2CheckARNInput(t *testing.T, what string, in AssumeRoleInput) {
	t.Helper()
	if !slices.Equal(in.PolicyARNs, []string{p2ConsolePolicyARN}) {
		t.Errorf("%s PolicyARNs = %v, want [%s]", what, in.PolicyARNs, p2ConsolePolicyARN)
	}
	if in.Policy != "" {
		t.Errorf("%s Policy = %q, want empty with a managed session policy", what, in.Policy)
	}
}

func TestPolicyARNConsoleMintRequest(t *testing.T) {
	for _, tc := range []struct {
		name string
		d    Delegation
	}{
		{"region lock and arn", p2ARNDelegation()},
		{"inline policy and arn", func() Delegation {
			d := p2ARNDelegation()
			d.SessionPolicy = `{"Version":"2012-10-17","Statement":[]}`
			return d
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := p2SignIn(t, tc.d)
			assumes, writes, _, _ := h.snapshot()
			if len(assumes) != 1 || len(writes) != 1 {
				t.Fatalf("assume-role %d, writes %d; want 1 and 1", len(assumes), len(writes))
			}
			p2CheckARNInput(t, "first mint", assumes[0].in)
			if want := "arn:aws:iam::420259807815:role/TemporaryDelegatedRole"; assumes[0].in.RoleARN != want {
				t.Errorf("RoleARN = %q, want %q", assumes[0].in.RoleARN, want)
			}
		})
	}
}

// Without a session policy ARN the mint is today's: the region policy, no ARNs.
func TestPolicyARNConsoleUnsetKeepsInlinePolicy(t *testing.T) {
	h := p2SignIn(t, devDelegation())
	assumes, _, _, _ := h.snapshot()
	if len(assumes) != 1 {
		t.Fatalf("assume-role calls = %d, want 1", len(assumes))
	}
	in := assumes[0].in
	if len(in.PolicyARNs) != 0 {
		t.Errorf("PolicyARNs = %v, want none", in.PolicyARNs)
	}
	if want := awsdelegation.BuildRegionPolicy([]string{"us-east-2"}); in.Policy != want {
		t.Errorf("Policy = %q, want the region policy %q", in.Policy, want)
	}
}

// A session policy ARN alone is a region lock: the managed policy holds it.
func TestPolicyARNConsoleWithoutRegions(t *testing.T) {
	d := p2ARNDelegation()
	d.Regions = nil
	h := p2SignIn(t, d)
	assumes, _, _, _ := h.snapshot()
	if len(assumes) != 1 {
		t.Fatalf("assume-role calls = %d, want 1", len(assumes))
	}
	p2CheckARNInput(t, "mint", assumes[0].in)
}

// The refresh loop mints with the same managed policy.
func TestPolicyARNConsoleRefreshLoop(t *testing.T) {
	h := p2SignIn(t, p2ARNDelegation())
	refreshWait := time.Hour - RefreshBefore
	for round := 0; round < 2; round++ {
		w := h.clock.waitFor(t, refreshWait)
		h.clock.fire(w)
		want := round + 2
		deadline := time.Now().Add(waitLimit)
		for {
			assumes, writes, _, _ := h.snapshot()
			if len(assumes) >= want && len(writes) >= want {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("round %d: assume-role %d, writes %d; want %d", round, len(assumes), len(writes), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	assumes, _, _, _ := h.snapshot()
	for i, a := range assumes {
		p2CheckARNInput(t, fmt.Sprintf("mint %d", i), a.in)
	}
}

// CLI.AssumeRole puts the ARNs on argv as --policy-arns arn=<a>, never --policy.
func TestPolicyARNConsoleCLIArgs(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsFile + "\n" +
		`echo '{"Credentials":{"AccessKeyId":"ASIAP2CLI","SecretAccessKey":"s","SessionToken":"t","Expiration":"2026-12-22T12:00:00Z"}}'` + "\n"
	bin := filepath.Join(dir, "aws")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil { // #nosec G306 -- test script must be executable
		t.Fatal(err)
	}
	cli := CLI{Home: t.TempDir(), AWSPath: func() string { return bin }}
	creds, err := cli.AssumeRole(context.Background(), "aiman-console-dev", AssumeRoleInput{
		RoleARN: "arn:aws:iam::420259807815:role/TemporaryDelegatedRole", SessionName: "aiman-console-dev",
		PolicyARNs: []string{p2ConsolePolicyARN}, DurationSeconds: 3600,
	})
	if err != nil {
		t.Fatalf("AssumeRole: %v", err)
	}
	if creds == nil || creds.AccessKeyID != "ASIAP2CLI" {
		t.Fatalf("creds = %+v", creds)
	}
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if slices.Contains(argv, "--policy") {
		t.Errorf("argv %v carries --policy with PolicyARNs set", argv)
	}
	i := slices.Index(argv, "--policy-arns")
	if i < 0 || i+1 >= len(argv) || argv[i+1] != "arn="+p2ConsolePolicyARN {
		t.Errorf("argv %v: want --policy-arns arn=%s", argv, p2ConsolePolicyARN)
	}
	if !slices.Contains(argv, "assume-role") || argValue(argv, "--profile") != "aiman-console-dev" {
		t.Errorf("argv %v: want sts assume-role --profile aiman-console-dev", argv)
	}
}

// The CloudShell setup script grants the sign-in user read access to the
// session policies, so a console mint can name them.
func TestPolicyARNSetupScriptReadsSessionPolicy(t *testing.T) {
	s, err := SetupScript(setupSpec())
	if err != nil {
		t.Fatalf("SetupScript: %v", err)
	}
	for _, want := range []string{
		"iam:GetPolicy",
		"iam:GetPolicyVersion",
		"arn:aws:iam::" + setupAccount + ":policy/aiman/aiman-session-*",
	} {
		if !strings.Contains(s.Script, want) {
			t.Errorf("setup script lacks %q", want)
		}
	}
}
