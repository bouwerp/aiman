package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
)

func TestAWSGrantParseArgsRefusals(t *testing.T) {
	cases := map[string][]string{
		"no subcommand":     {},
		"unknown":           {"frob", "--remote", "x"},
		"no remote":         {"show"},
		"profile and key":   {"show", "--remote", "x", "--profile", "p", "--access-key-id", "k"},
		"add no resource":   {"add", "--remote", "x", "--action", "s3:GetObject"},
		"add file and flag": {"add", "--remote", "x", "--statement-file", "f", "--action", "a"},
		"remove no sid":     {"remove", "--remote", "x"},
		"set no file":       {"set", "--remote", "x"},
		"extra argument":    {"show", "--remote", "x", "stray"},
	}
	for name, args := range cases {
		if _, err := parseAWSGrantArgs(args); err == nil {
			t.Errorf("%s: no error for %v", name, args)
		}
	}
	o, err := parseAWSGrantArgs([]string{"add", "--remote", "x", "--action", "a:B", "--action", "a:C", "--resource", "*"})
	if err != nil || !slices.Equal(o.actions, []string{"a:B", "a:C"}) {
		t.Errorf("repeated --action = %v, %v", o.actions, err)
	}
}

func TestAWSGrantSetFromFile(t *testing.T) {
	r := newGrantRun(t)
	r.seedPolicy(t, mustGrant(t, "s3:GetObject", "arn:aws:s3:::orders/*", "AimanGrantOld"))
	file := filepath.Join(t.TempDir(), "grants.json")
	body := `[{"Sid":"AimanGrantNew","Effect":"Allow","Action":"sqs:SendMessage","Resource":["arn:aws:sqs:eu-west-1:420259807815:q"]}]`
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	r.run(t, "", "set", "--remote", grantRemote, "--delegation", grantProfile, "--profile", "p", "--file", file, "--yes")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.output())
	}
	if d := grantDiffLines(r.stdout.String()); len(d) != 2 {
		t.Errorf("diff = %q, want - old and + new", d)
	}
	_, _, written := r.aws.snapshot()
	grants, err := awsdelegation.ParseSessionPolicy(written[0])
	if err != nil || len(grants) != 1 || grants[0].Sid != "AimanGrantNew" {
		t.Errorf("written grants = %+v (%v)", grants, err)
	}
}

func TestAWSGrantSetFromPolicyDocumentKeepsOnlyGrants(t *testing.T) {
	doc, err := awsdelegation.BuildSessionPolicy(grantRegions, []awsdelegation.Grant{
		mustGrant(t, grantAction, grantRes, "AimanGrantA"),
	})
	if err != nil {
		t.Fatal(err)
	}
	grants, err := parseGrantList([]byte(doc))
	if err != nil || len(grants) != 1 || grants[0].Sid != "AimanGrantA" {
		t.Errorf("parseGrantList(doc) = %+v, %v", grants, err)
	}
	if _, err := parseGrantList([]byte(`[{"Sid":"AimanGrantX","Effect":"Deny","Action":"*","Resource":"*"}]`)); err == nil {
		t.Error("a Deny statement was accepted")
	}
	if _, err := parseGrantList([]byte(`[{"Sid":"AimanGrantX","Action":"a:B","Resource":"*"},{"Sid":"AimanGrantX","Action":"a:C","Resource":"*"}]`)); err == nil {
		t.Error("a duplicate sid was accepted")
	}
}

func TestAWSGrantAddStatementFileKeepsCondition(t *testing.T) {
	r := newGrantRun(t)
	file := filepath.Join(t.TempDir(), "stmt.json")
	body := `{"Action":["s3:GetObject"],"Resource":"arn:aws:s3:::b/*","Condition":{"Bool":{"aws:SecureTransport":"true"}}}`
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	r.run(t, "", "add", "--remote", grantRemote, "--profile", "p", "--statement-file", file, "--sid", "AimanGrantTls", "--yes")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.output())
	}
	_, _, written := r.aws.snapshot()
	grants, err := awsdelegation.ParseSessionPolicy(written[0])
	if err != nil || len(grants) != 1 || grants[0].Sid != "AimanGrantTls" || grants[0].Condition == nil {
		t.Errorf("written grants = %+v (%v)", grants, err)
	}
}

func TestAWSGrantUnchangedWritesNothing(t *testing.T) {
	r := newGrantRun(t)
	r.seedPolicy(t, mustGrant(t, grantAction, grantRes, ""))
	r.run(t, "", "add", "--remote", grantRemote, "--profile", "p", "--action", grantAction, "--resource", grantRes, "--yes")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.output())
	}
	_, calls, _ := r.aws.snapshot()
	if w := grantWriteCalls(calls); len(w) != 0 {
		t.Errorf("IAM writes for an unchanged grant: %v", w)
	}
	if !strings.Contains(r.output(), "No change") {
		t.Errorf("output %q", r.output())
	}
}

func TestAWSGrantRemoveUnknownSid(t *testing.T) {
	r := newGrantRun(t)
	r.seedPolicy(t, mustGrant(t, grantAction, grantRes, "AimanGrantKeep"))
	r.run(t, "", "remove", "--remote", grantRemote, "--profile", "p", "--sid", "AimanGrantNope", "--yes")
	if r.code == 0 || !strings.Contains(r.output(), "AimanGrantNope") {
		t.Errorf("exit %d, output %q", r.code, r.output())
	}
}

func TestAWSGrantDefaultCredentialsAreSourceProfile(t *testing.T) {
	r := newGrantRun(t)
	r.run(t, "", "show", "--remote", grantRemote)
	factory, _, _ := r.aws.snapshot()
	if r.code != 0 || len(factory) != 1 || factory[0].profile != "beta-admin" {
		t.Errorf("exit %d, factory %+v, output %q", r.code, factory, r.output())
	}
}

func TestAWSGrantAmbiguousDelegation(t *testing.T) {
	r := newGrantRun(t)
	rem := &r.cfg.Remotes[0]
	rem.AWSDelegations = append(rem.AWSDelegations, &config.AWSDelegation{Profile: "gamma", AccountID: grantAccount})
	r.run(t, "", "show", "--remote", grantRemote, "--profile", "p")
	if r.code == 0 || !strings.Contains(r.output(), "--delegation") {
		t.Errorf("exit %d, output %q", r.code, r.output())
	}
}

func TestAWSGrantReissueByOwner(t *testing.T) {
	cases := []struct {
		owner, want string
		push        bool
		method      string
	}{
		{owner: "laptop", want: "Pushed new credentials", push: true},
		{owner: "console", want: "Console session", method: "aws.console_refresh"},
		{owner: "phone", want: "on the phone"},
		{owner: "", want: "Mint again"},
	}
	for _, c := range cases {
		t.Run(c.owner, func(t *testing.T) {
			r := newGrantRun(t)
			r.serve.owner = c.owner
			var pushed *config.AWSDelegation
			deps := awsGrantDeps{
				Config: r.cfg,
				CLI:    r.aws.newCLI,
				RPC: func(remote, method string, params any) (json.RawMessage, error) {
					if method == "aws.console_refresh" {
						r.serve.mu.Lock()
						r.serve.calls = append(r.serve.calls, grantRPCCall{remote: remote, method: method})
						r.serve.mu.Unlock()
						return json.RawMessage(`{"type":"aws_console_refresh","expires_at":"2026-12-22T12:00:00Z"}`), nil
					}
					return r.serve.rpc(remote, method, params)
				},
				Getenv: func(string) string { return "" },
				PushLaptop: func(_ context.Context, _ config.Remote, d *config.AWSDelegation) (time.Time, string, error) {
					pushed = d
					return time.Now(), "", nil
				},
			}
			r.code = runAWSGrant(context.Background(), []string{"add", "--remote", grantRemote, "--profile", "p",
				"--action", grantAction, "--resource", grantRes, "--yes"}, deps, strings.NewReader(""), &r.stdout, &r.stderr)
			if r.code != 0 {
				t.Fatalf("exit %d: %s", r.code, r.output())
			}
			if !strings.Contains(r.output(), c.want) {
				t.Errorf("output %q lacks %q", r.output(), c.want)
			}
			if c.push {
				if pushed == nil || pushed.SessionPolicyARN != awsdelegation.SessionPolicyARN(grantAccount, grantProfile) {
					t.Errorf("laptop push got %+v, want the delegation with the policy ARN", pushed)
				}
			} else if pushed != nil {
				t.Error("pushed from the laptop for another owner")
			}
			if c.method != "" {
				if _, ok := r.serve.last(c.method); !ok {
					t.Errorf("%s not called", c.method)
				}
			}
		})
	}
}

// simAWS answers simulate-principal-policy with a denial.
type simAWS struct{ *grantFakeAWS }

func (s simAWS) Run(ctx context.Context, args ...string) ([]byte, error) {
	if grantSub(args) == "iam simulate-principal-policy" {
		return []byte(`{"EvaluationResults":[{"EvalActionName":"` + grantAction + `","EvalResourceName":"` + grantRes + `","EvalDecision":"implicitDeny"}]}`), nil
	}
	return s.run(args)
}

func TestAWSGrantWarnsWhenRoleDenies(t *testing.T) {
	r := newGrantRun(t)
	deps := awsGrantDeps{
		Config: r.cfg,
		CLI:    func(string, []string) awsdelegation.AWSCLI { return simAWS{r.aws} },
		RPC:    r.serve.rpc,
		Getenv: func(string) string { return "" },
	}
	code := runAWSGrant(context.Background(), []string{"add", "--remote", grantRemote, "--profile", "p",
		"--action", grantAction, "--resource", grantRes, "--dry-run"}, deps, strings.NewReader(""), &r.stdout, &r.stderr)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, r.output())
	}
	if !strings.Contains(r.stderr.String(), "implicitDeny") {
		t.Errorf("stderr %q lacks the denial warning", r.stderr.String())
	}
}

// runInUse runs with a serve that answers in_use on aws.session_policy_spec
// once aws.grants_changed has been called.
func (r *grantRun) runInUse(t *testing.T, args ...string) {
	t.Helper()
	changed := false
	rpc := func(remote, method string, params any) (json.RawMessage, error) {
		raw, err := r.serve.rpc(remote, method, params)
		if err != nil {
			return raw, err
		}
		switch method {
		case "aws.grants_changed":
			changed = true
		case "aws.session_policy_spec":
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				return nil, err
			}
			m["in_use"] = changed
			return json.Marshal(m)
		}
		return raw, nil
	}
	deps := awsGrantDeps{Config: r.cfg, CLI: r.aws.newCLI, RPC: rpc, Getenv: func(k string) string { return r.env[k] }}
	r.code = runAWSGrant(context.Background(), args, deps, strings.NewReader(""), &r.stdout, &r.stderr)
}

func TestAWSGrantFirstUseInUseSkipsPushStep(t *testing.T) {
	r := newGrantRun(t)
	r.runInUse(t, "add", "--remote", grantRemote, "--profile", "p", "--action", grantAction, "--resource", grantRes, "--yes")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.output())
	}
	if strings.Contains(r.output(), "Push the serve config") {
		t.Errorf("push step printed while serve already mints with the policy: %s", r.output())
	}
	d := r.cfg.Remotes[0].AllDelegations()[0]
	if want := awsdelegation.SessionPolicyARN(grantAccount, grantProfile); d.SessionPolicyARN != want {
		t.Errorf("laptop session_policy_arn = %q, want %q", d.SessionPolicyARN, want)
	}
}

func TestAWSGrantFirstUseNoInUseKeepsPushStep(t *testing.T) {
	r := newGrantRun(t)
	r.run(t, "", "add", "--remote", grantRemote, "--profile", "p", "--action", grantAction, "--resource", grantRes, "--yes")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.output())
	}
	if !strings.Contains(r.output(), "Push the serve config") {
		t.Errorf("push step missing when serve sends no in_use: %s", r.output())
	}
}
