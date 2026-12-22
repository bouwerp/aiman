package main

// Acceptance tests for docs/specs/aws-grants.md §5, the CLI (piece P3):
// aiman aws grant show|add|remove|set|clear --remote R [--delegation P].
// Children must not edit this file.
//
// Seam these tests fix (cmd/aiman/aws_grant_cmd.go):
//
//	type awsGrantDeps struct {
//		// Config is the laptop config, loaded by the caller. The command
//		// writes a missing session_policy_arn onto the delegation and saves
//		// it with Config.Save.
//		Config *config.Config
//		// CLI builds the aws runner for the operator's credentials. profile
//		// is --profile (empty with --access-key-id). env is extra
//		// environment for the aws child only: with --access-key-id it holds
//		// AWS_ACCESS_KEY_ID=<id> and AWS_SECRET_ACCESS_KEY=<secret read
//		// from the first line of stdin>. The secret never goes on argv.
//		CLI func(profile string, env []string) awsdelegation.AWSCLI
//		// RPC calls serve on the named remote (config name) and returns the
//		// result object.
//		RPC func(remote, method string, params any) (json.RawMessage, error)
//		Getenv func(string) string
//	}
//
//	// runAWSGrant runs one aws grant subcommand and returns the exit code.
//	// runAWS routes "grant" here with real deps.
//	func runAWSGrant(ctx context.Context, args []string, deps awsGrantDeps,
//		stdin io.Reader, stdout, stderr io.Writer) int
//
// Flags: --remote R, --delegation P, --profile P | --access-key-id ID,
// add: --action A --resource R [--sid S] (repeatable action and resource),
// remove: --sid S, --yes (no prompt), --dry-run, --no-reissue.
//
// Flow: AIMAN_ENV=1 is needs_operator before anything else. Then
// aws.session_policy_spec (policy ARN, lock statements), SessionPolicyStore.Read
// with the CLI, GrantDiff printed one line per change, a y/N prompt on stdin
// unless --yes, SessionPolicyStore.Write, aws.grants_changed {profile,
// version, statements (the grant count), sha256 (hex of the written doc)},
// then re-issue by the aws.status row's owner (sso pushes nothing and says
// so) unless --no-reissue.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
)

const (
	grantAccount = "420259807815"
	grantProfile = "beta"
	grantRemote  = "devbox"
	grantSecret  = "s3cr3tvalue-should-not-print"
	grantKeyID   = "AKIAEXAMPLE"
	grantAction  = "lambda:InvokeFunction"
	grantRes     = "arn:aws:lambda:eu-west-1:420259807815:function:orders"
)

var grantRegions = []string{"eu-west-1"}

// grantFakeAWS is the operator's aws CLI as SessionPolicyStore drives it.
type grantFakeAWS struct {
	mu        sync.Mutex
	factory   []grantFactoryCall
	calls     [][]string
	exists    bool
	doc       string
	version   int
	written   []string
	failWrite bool
}

type grantFactoryCall struct {
	profile string
	env     []string
}

type grantFakeRunner struct{ f *grantFakeAWS }

func (r grantFakeRunner) Run(_ context.Context, args ...string) ([]byte, error) {
	return r.f.run(args)
}

func (f *grantFakeAWS) newCLI(profile string, env []string) awsdelegation.AWSCLI {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.factory = append(f.factory, grantFactoryCall{profile, slices.Clone(env)})
	return grantFakeRunner{f}
}

func grantArg(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// grantSub is the subcommand after the service, e.g. "iam get-policy".
func grantSub(args []string) string {
	for i, a := range args {
		if (a == "iam" || a == "sts") && i+1 < len(args) {
			return a + " " + args[i+1]
		}
	}
	return strings.Join(args, " ")
}

func (f *grantFakeAWS) run(args []string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, slices.Clone(args))
	arn := awsdelegation.SessionPolicyARN(grantAccount, grantProfile)
	switch grantSub(args) {
	case "sts get-caller-identity":
		return []byte(`{"Account":"` + grantAccount + `","Arn":"arn:aws:iam::` + grantAccount + `:user/admin","UserId":"AIDAEXAMPLE"}`), nil
	case "iam get-policy":
		if !f.exists {
			return nil, errors.New("aws iam get-policy: An error occurred (NoSuchEntity) when calling the GetPolicy operation: Policy " + arn + " was not found.")
		}
		return []byte(fmt.Sprintf(`{"Policy":{"Arn":%q,"DefaultVersionId":"v%d"}}`, arn, f.version)), nil
	case "iam get-policy-version":
		if !f.exists {
			return nil, errors.New("aws iam get-policy-version: An error occurred (NoSuchEntity)")
		}
		b, _ := json.Marshal(map[string]any{"PolicyVersion": map[string]any{
			"Document": f.doc, "VersionId": fmt.Sprintf("v%d", f.version), "IsDefaultVersion": true,
		}})
		return b, nil
	case "iam create-policy":
		if f.failWrite {
			return nil, errors.New("aws iam create-policy: AccessDenied")
		}
		f.exists, f.version, f.doc = true, 1, grantArg(args, "--policy-document")
		f.written = append(f.written, f.doc)
		return []byte(fmt.Sprintf(`{"Policy":{"Arn":%q,"DefaultVersionId":"v1"}}`, arn)), nil
	case "iam list-policy-versions":
		return []byte(fmt.Sprintf(`{"Versions":[{"VersionId":"v%d","IsDefaultVersion":true,"CreateDate":"2026-12-01T00:00:00Z"}]}`, f.version)), nil
	case "iam create-policy-version":
		if f.failWrite {
			return nil, errors.New("aws iam create-policy-version: AccessDenied")
		}
		f.version++
		f.doc = grantArg(args, "--policy-document")
		f.written = append(f.written, f.doc)
		return []byte(fmt.Sprintf(`{"PolicyVersion":{"VersionId":"v%d","IsDefaultVersion":true}}`, f.version)), nil
	}
	return nil, fmt.Errorf("unexpected aws call: %v", args)
}

func (f *grantFakeAWS) snapshot() (factory []grantFactoryCall, calls [][]string, written []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.factory), slices.Clone(f.calls), slices.Clone(f.written)
}

// writeCalls are the calls that change IAM.
func grantWriteCalls(calls [][]string) []string {
	var out []string
	for _, c := range calls {
		switch s := grantSub(c); s {
		case "iam create-policy", "iam create-policy-version", "iam delete-policy-version",
			"iam delete-policy", "iam set-default-policy-version", "sts assume-role":
			out = append(out, s)
		}
	}
	return out
}

type grantRPCCall struct {
	remote, method string
	params         map[string]any
	raw            string
}

// grantFakeServe answers the serve methods the command uses.
type grantFakeServe struct {
	mu    sync.Mutex
	owner string
	calls []grantRPCCall
}

func (s *grantFakeServe) rpc(remote, method string, params any) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	s.mu.Lock()
	s.calls = append(s.calls, grantRPCCall{remote, method, m, string(raw)})
	owner := s.owner
	s.mu.Unlock()
	switch method {
	case "aws.session_policy_spec":
		stmts, err := awsdelegation.SessionLockStatements(grantRegions)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{
			"type":            "aws_session_policy_spec",
			"profile":         grantProfile,
			"policy_name":     awsdelegation.SessionPolicyName(grantProfile),
			"path":            awsdelegation.SessionPolicyPath,
			"policy_arn":      awsdelegation.SessionPolicyARN(grantAccount, grantProfile),
			"lock_statements": stmts,
			"max_bytes":       awsdelegation.MaxManagedPolicyBytes,
		})
	case "aws.grants_changed":
		return json.RawMessage(`{"type":"aws_grants_changed"}`), nil
	case "aws.status":
		return json.Marshal(map[string]any{"type": "aws_status", "profiles": []map[string]any{
			{"profile": grantProfile, "status": "valid", "owner": owner, "sso_ready": true},
		}})
	}
	return nil, fmt.Errorf("unexpected serve call %s", method)
}

func (s *grantFakeServe) snapshot() []grantRPCCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

func (s *grantFakeServe) methods() []string {
	var out []string
	for _, c := range s.snapshot() {
		out = append(out, c.method)
	}
	return out
}

func (s *grantFakeServe) last(method string) (grantRPCCall, bool) {
	calls := s.snapshot()
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].method == method {
			return calls[i], true
		}
	}
	return grantRPCCall{}, false
}

// grantLaptopConfig writes a laptop config under a temp HOME whose remote has
// the beta delegation without a session_policy_arn, and loads it.
func grantLaptopConfig(t *testing.T) *config.Config {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".aiman")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := "remotes:\n  - name: devbox\n    host: devbox.example\n    user: code\n    root: /home/code/repos\n" +
		"    aws_delegations:\n      - profile: beta\n        account_id: \"" + grantAccount + "\"\n" +
		"        source_profile: beta-admin\n        sync_credentials: true\n        regions: [eu-west-1]\n" +
		"active_remote: devbox\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return cfg
}

func grantDelegation(t *testing.T, cfg *config.Config) *config.AWSDelegation {
	t.Helper()
	for _, r := range cfg.Remotes {
		if r.Name != grantRemote {
			continue
		}
		for _, d := range r.AllDelegations() {
			if d != nil && d.Profile == grantProfile {
				return d
			}
		}
	}
	t.Fatalf("no %s delegation on %s", grantProfile, grantRemote)
	return nil
}

type grantRun struct {
	cfg            *config.Config
	aws            *grantFakeAWS
	serve          *grantFakeServe
	env            map[string]string
	stdout, stderr bytes.Buffer
	code           int
}

func newGrantRun(t *testing.T) *grantRun {
	t.Helper()
	return &grantRun{
		cfg:   grantLaptopConfig(t),
		aws:   &grantFakeAWS{},
		serve: &grantFakeServe{owner: "sso"},
		env:   map[string]string{},
	}
}

func (r *grantRun) run(t *testing.T, stdin string, args ...string) {
	t.Helper()
	deps := awsGrantDeps{
		Config: r.cfg,
		CLI:    r.aws.newCLI,
		RPC:    r.serve.rpc,
		Getenv: func(k string) string { return r.env[k] },
	}
	r.code = runAWSGrant(context.Background(), args, deps, strings.NewReader(stdin), &r.stdout, &r.stderr)
}

func (r *grantRun) output() string { return r.stdout.String() + r.stderr.String() }

// diffLines are the output lines that look like GrantDiff lines.
func grantDiffLines(out string) []string {
	var lines []string
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(l, "+ "+awsdelegation.GrantSidPrefix) || strings.HasPrefix(l, "- "+awsdelegation.GrantSidPrefix) {
			lines = append(lines, l)
		}
	}
	return lines
}

func mustGrant(t *testing.T, action, resource, sid string) awsdelegation.Grant {
	t.Helper()
	g, err := awsdelegation.NewGrant([]string{action}, []string{resource}, sid)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// seedPolicy makes the fake hold a policy with grants at version v1.
func (r *grantRun) seedPolicy(t *testing.T, grants ...awsdelegation.Grant) string {
	t.Helper()
	doc, err := awsdelegation.BuildSessionPolicy(grantRegions, grants)
	if err != nil {
		t.Fatal(err)
	}
	r.aws.exists, r.aws.doc, r.aws.version = true, doc, 1
	return doc
}

func grantSHA(doc string) string {
	sum := sha256.Sum256([]byte(doc))
	return hex.EncodeToString(sum[:])
}

func TestAWSGrantRefusedInsideSession(t *testing.T) {
	r := newGrantRun(t)
	r.env["AIMAN_ENV"] = "1"
	r.run(t, "", "add", "--remote", grantRemote, "--delegation", grantProfile, "--profile", "beta-admin",
		"--action", grantAction, "--resource", grantRes, "--yes")
	if r.code == 0 {
		t.Fatalf("exit 0 inside a session; output %q", r.output())
	}
	if !strings.Contains(r.output(), "needs_operator") {
		t.Errorf("output %q does not name needs_operator", r.output())
	}
	factory, calls, _ := r.aws.snapshot()
	if len(factory) != 0 || len(calls) != 0 {
		t.Errorf("aws used inside a session: factory %v, calls %v", factory, calls)
	}
	if m := r.serve.methods(); len(m) != 0 {
		t.Errorf("serve called inside a session: %v", m)
	}
}

func TestAWSGrantAddCreatesPolicy(t *testing.T) {
	r := newGrantRun(t)
	r.run(t, "", "add", "--remote", grantRemote, "--delegation", grantProfile, "--profile", "beta-admin",
		"--action", grantAction, "--resource", grantRes, "--yes")
	if r.code != 0 {
		t.Fatalf("exit %d; output %q", r.code, r.output())
	}

	diff := grantDiffLines(r.stdout.String())
	if len(diff) != 1 || !strings.HasPrefix(diff[0], "+ AimanGrant") ||
		!strings.Contains(diff[0], grantAction) || !strings.Contains(diff[0], grantRes) {
		t.Errorf("diff lines = %q, want one + AimanGrant… line naming the action and resource", diff)
	}

	factory, calls, written := r.aws.snapshot()
	if len(factory) == 0 || factory[0].profile != "beta-admin" {
		t.Errorf("CLI factory calls = %+v, want profile beta-admin", factory)
	}
	for _, fc := range factory {
		for _, e := range fc.env {
			if strings.HasPrefix(e, "AWS_SECRET_ACCESS_KEY=") {
				t.Errorf("--profile run put a secret in the aws env: %v", fc.env)
			}
		}
	}
	if w := grantWriteCalls(calls); !slices.Equal(w, []string{"iam create-policy"}) {
		t.Fatalf("IAM writes = %v, want [iam create-policy]", w)
	}
	for _, c := range calls {
		if grantSub(c) == "iam create-policy" {
			if got := grantArg(c, "--policy-name"); got != awsdelegation.SessionPolicyName(grantProfile) {
				t.Errorf("--policy-name = %q", got)
			}
			if got := grantArg(c, "--path"); got != awsdelegation.SessionPolicyPath {
				t.Errorf("--path = %q", got)
			}
		}
	}
	doc := written[0]
	lock, err := awsdelegation.SessionLockStatements(grantRegions)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range lock {
		if !strings.Contains(doc, string(s)) {
			t.Errorf("written doc lacks lock statement %s\n%s", s, doc)
		}
	}
	if !strings.Contains(doc, `"AimanGuard"`) {
		t.Errorf("written doc lacks the AimanGuard statement: %s", doc)
	}
	grants, err := awsdelegation.ParseSessionPolicy(doc)
	if err != nil {
		t.Fatalf("written doc does not parse: %v", err)
	}
	if len(grants) != 1 || !slices.Equal(grants[0].Action, []string{grantAction}) || !slices.Equal(grants[0].Resource, []string{grantRes}) {
		t.Errorf("written grants = %+v", grants)
	}

	gc, ok := r.serve.last("aws.grants_changed")
	if !ok {
		t.Fatalf("aws.grants_changed not called; serve calls %v", r.serve.methods())
	}
	if gc.remote != grantRemote {
		t.Errorf("grants_changed remote = %q, want %s", gc.remote, grantRemote)
	}
	if gc.params["profile"] != grantProfile || gc.params["version"] != "v1" ||
		gc.params["statements"] != float64(1) || gc.params["sha256"] != grantSHA(doc) {
		t.Errorf("grants_changed params = %v, want profile %s version v1 statements 1 sha256 %s", gc.params, grantProfile, grantSHA(doc))
	}
	if strings.Contains(gc.raw, "Statement") {
		t.Errorf("grants_changed carries the document: %s", gc.raw)
	}

	// First use: the laptop delegation now names the managed policy, in
	// memory and on disk.
	wantARN := awsdelegation.SessionPolicyARN(grantAccount, grantProfile)
	if got := grantDelegation(t, r.cfg).SessionPolicyARN; got != wantARN {
		t.Errorf("config SessionPolicyARN = %q, want %q", got, wantARN)
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got := grantDelegation(t, saved).SessionPolicyARN; got != wantARN {
		t.Errorf("saved SessionPolicyARN = %q, want %q", got, wantARN)
	}

	// Owner sso: nothing is pushed and the output says so.
	for _, m := range r.serve.methods() {
		if m == "aws.credentials_put" || m == "aws.console_refresh" {
			t.Errorf("owner sso re-issued through %s", m)
		}
	}
	if !strings.Contains(strings.ToLower(r.output()), "sso") {
		t.Errorf("output %q does not say the sso owner gets nothing pushed", r.output())
	}
}

func TestAWSGrantDeclinedWritesNothing(t *testing.T) {
	r := newGrantRun(t)
	r.run(t, "n\n", "add", "--remote", grantRemote, "--delegation", grantProfile, "--profile", "beta-admin",
		"--action", grantAction, "--resource", grantRes)
	if d := grantDiffLines(r.stdout.String()); len(d) != 1 || !strings.HasPrefix(d[0], "+ AimanGrant") {
		t.Errorf("diff lines = %q, want the + line before the prompt", d)
	}
	_, calls, _ := r.aws.snapshot()
	if w := grantWriteCalls(calls); len(w) != 0 {
		t.Errorf("IAM writes after n = %v", w)
	}
	if slices.Contains(r.serve.methods(), "aws.grants_changed") {
		t.Error("aws.grants_changed called after n")
	}
}

func TestAWSGrantDryRun(t *testing.T) {
	r := newGrantRun(t)
	path := filepath.Join(os.Getenv("HOME"), ".aiman", "config.yaml")
	before, _ := os.ReadFile(path)
	r.run(t, "", "add", "--remote", grantRemote, "--delegation", grantProfile, "--profile", "beta-admin",
		"--action", grantAction, "--resource", grantRes, "--dry-run")
	if r.code != 0 {
		t.Fatalf("exit %d; output %q", r.code, r.output())
	}
	if d := grantDiffLines(r.stdout.String()); len(d) != 1 || !strings.HasPrefix(d[0], "+ AimanGrant") {
		t.Errorf("diff lines = %q", d)
	}
	_, calls, _ := r.aws.snapshot()
	if w := grantWriteCalls(calls); len(w) != 0 {
		t.Errorf("IAM writes on --dry-run = %v", w)
	}
	for _, m := range r.serve.methods() {
		if m == "aws.grants_changed" || m == "aws.credentials_put" || m == "aws.console_refresh" {
			t.Errorf("--dry-run called %s", m)
		}
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Errorf("--dry-run changed the laptop config:\n%s", after)
	}
}

func TestAWSGrantRemove(t *testing.T) {
	r := newGrantRun(t)
	keep := mustGrant(t, "s3:GetObject", "arn:aws:s3:::orders/*", "AimanGrantKeep")
	gone := mustGrant(t, grantAction, grantRes, "AimanGrantGone")
	r.seedPolicy(t, keep, gone)
	r.run(t, "", "remove", "--remote", grantRemote, "--delegation", grantProfile, "--profile", "beta-admin",
		"--sid", "AimanGrantGone", "--yes")
	if r.code != 0 {
		t.Fatalf("exit %d; output %q", r.code, r.output())
	}
	d := grantDiffLines(r.stdout.String())
	if len(d) != 1 || !strings.HasPrefix(d[0], "- AimanGrantGone ") {
		t.Errorf("diff lines = %q, want one - AimanGrantGone line", d)
	}
	_, calls, written := r.aws.snapshot()
	if w := grantWriteCalls(calls); !slices.Equal(w, []string{"iam create-policy-version"}) {
		t.Fatalf("IAM writes = %v, want [iam create-policy-version]", w)
	}
	grants, err := awsdelegation.ParseSessionPolicy(written[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(grants) != 1 || grants[0].Sid != "AimanGrantKeep" {
		t.Errorf("written grants = %+v, want only AimanGrantKeep", grants)
	}
	gc, ok := r.serve.last("aws.grants_changed")
	if !ok {
		t.Fatal("aws.grants_changed not called")
	}
	if gc.params["version"] != "v2" || gc.params["statements"] != float64(1) || gc.params["sha256"] != grantSHA(written[0]) {
		t.Errorf("grants_changed params = %v, want version v2 statements 1", gc.params)
	}
}

func TestAWSGrantClear(t *testing.T) {
	r := newGrantRun(t)
	r.seedPolicy(t,
		mustGrant(t, "s3:GetObject", "arn:aws:s3:::orders/*", "AimanGrantOne"),
		mustGrant(t, grantAction, grantRes, "AimanGrantTwo"))
	r.run(t, "", "clear", "--remote", grantRemote, "--delegation", grantProfile, "--profile", "beta-admin", "--yes")
	if r.code != 0 {
		t.Fatalf("exit %d; output %q", r.code, r.output())
	}
	if d := grantDiffLines(r.stdout.String()); len(d) != 2 {
		t.Errorf("diff lines = %q, want two - lines", d)
	}
	_, _, written := r.aws.snapshot()
	if len(written) != 1 {
		t.Fatalf("written = %d docs, want 1", len(written))
	}
	grants, err := awsdelegation.ParseSessionPolicy(written[0])
	if err != nil || len(grants) != 0 {
		t.Errorf("cleared doc grants = %+v (%v), want none", grants, err)
	}
	if !strings.Contains(written[0], `"AimanGuard"`) {
		t.Errorf("cleared doc dropped the guard: %s", written[0])
	}
	if gc, ok := r.serve.last("aws.grants_changed"); !ok || gc.params["statements"] != float64(0) {
		t.Errorf("grants_changed = %+v (called %v), want statements 0", gc.params, ok)
	}
}

func TestAWSGrantShowReadsOnly(t *testing.T) {
	r := newGrantRun(t)
	r.seedPolicy(t, mustGrant(t, grantAction, grantRes, "AimanGrantShown"))
	r.run(t, "", "show", "--remote", grantRemote, "--delegation", grantProfile, "--profile", "beta-admin")
	if r.code != 0 {
		t.Fatalf("exit %d; output %q", r.code, r.output())
	}
	if !strings.Contains(r.stdout.String(), "AimanGrantShown") || !strings.Contains(r.stdout.String(), grantAction) {
		t.Errorf("show output %q lacks the grant", r.stdout.String())
	}
	_, calls, _ := r.aws.snapshot()
	if w := grantWriteCalls(calls); len(w) != 0 {
		t.Errorf("show wrote: %v", w)
	}
	if slices.Contains(r.serve.methods(), "aws.grants_changed") {
		t.Error("show called aws.grants_changed")
	}
}

func TestAWSGrantAccessKeyStaysInChildEnv(t *testing.T) {
	r := newGrantRun(t)
	r.run(t, grantSecret+"\n", "add", "--remote", grantRemote, "--delegation", grantProfile,
		"--access-key-id", grantKeyID, "--action", grantAction, "--resource", grantRes, "--yes")
	if r.code != 0 {
		t.Fatalf("exit %d; output %q", r.code, strings.ReplaceAll(r.output(), grantSecret, "[secret]"))
	}
	factory, calls, _ := r.aws.snapshot()
	if len(factory) == 0 {
		t.Fatal("CLI factory never called")
	}
	for _, fc := range factory {
		if fc.profile != "" {
			t.Errorf("factory profile = %q with an access key, want empty", fc.profile)
		}
		if !slices.Contains(fc.env, "AWS_ACCESS_KEY_ID="+grantKeyID) {
			t.Errorf("factory env lacks AWS_ACCESS_KEY_ID: %v", grantRedact(fc.env))
		}
		if !slices.Contains(fc.env, "AWS_SECRET_ACCESS_KEY="+grantSecret) {
			t.Errorf("factory env lacks AWS_SECRET_ACCESS_KEY: %v", grantRedact(fc.env))
		}
	}
	if strings.Contains(r.stdout.String(), grantSecret) || strings.Contains(r.stderr.String(), grantSecret) {
		t.Error("the secret was printed")
	}
	for _, c := range calls {
		for _, a := range c {
			if strings.Contains(a, grantSecret) {
				t.Errorf("the secret is on aws argv: %v", grantRedact(c))
			}
		}
	}
	for _, c := range r.serve.snapshot() {
		if strings.Contains(c.raw, grantSecret) {
			t.Errorf("the secret went to serve in %s", c.method)
		}
	}
	if _, ok := r.serve.last("aws.grants_changed"); !ok {
		t.Error("aws.grants_changed not called")
	}
}

func grantRedact(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = strings.ReplaceAll(s, grantSecret, "[secret]")
	}
	return out
}

func TestAWSGrantNoReissue(t *testing.T) {
	r := newGrantRun(t)
	r.serve.owner = "laptop"
	r.run(t, "", "add", "--remote", grantRemote, "--delegation", grantProfile, "--profile", "beta-admin",
		"--action", grantAction, "--resource", grantRes, "--yes", "--no-reissue")
	if r.code != 0 {
		t.Fatalf("exit %d; output %q", r.code, r.output())
	}
	if _, ok := r.serve.last("aws.grants_changed"); !ok {
		t.Error("aws.grants_changed not called")
	}
	for _, m := range r.serve.methods() {
		if m == "aws.credentials_put" || m == "aws.console_refresh" {
			t.Errorf("--no-reissue still re-issued through %s", m)
		}
	}
	_, calls, _ := r.aws.snapshot()
	for _, c := range calls {
		if grantSub(c) == "sts assume-role" {
			t.Errorf("--no-reissue minted: %v", c)
		}
	}
}
