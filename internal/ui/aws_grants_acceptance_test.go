package ui

// Acceptance tests for piece P7 of docs/specs/aws-grants.md §5: the TUI grants
// page, opened with g on an AWS credentials row. Children must not edit this
// file.
//
// What these tests fix (internal/ui/aws_grants.go):
//
//	// AWSGrantsModel is the grants page. AWSCredentialsModel holds it while it
//	// is open: keys go to it, and AWSCredentialsModel.viewString (and View)
//	// render it in place of the table.
//	type AWSGrantsModel struct{ ... }
//
//	// awsGrantsRPC calls one aws.* method on the row's remote agent API
//	// (aws.session_policy_spec, aws.status, aws.grants_changed,
//	// aws.console_refresh). Tests replace it. Production: usecase.ServeRPC.
//	var awsGrantsRPC = func(ctx context.Context, r config.Remote, method string, params any) (json.RawMessage, error)
//
//	// awsGrantsCLI builds the AWS CLI the page reads and writes the session
//	// policy with (awsdelegation.SessionPolicyStore). profile is the
//	// delegation's source_profile, or "" when the operator typed an access
//	// key; env then holds AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY and goes
//	// only into the aws child's environment, never argv. Tests replace it.
//	var awsGrantsCLI = func(profile string, env []string) awsdelegation.AWSCLI
//
//	// awsGrantsReissueLaptop re-issues a laptop-owned profile after a write:
//	// mint with policyARNs (CredentialOptions.PolicyARNs, no inline policy),
//	// then push. A mint error (the root fallback refuses) stops before the
//	// push. Tests replace it.
//	var awsGrantsReissueLaptop = func(ctx context.Context, r config.Remote, d *config.AWSDelegation, remoteProfile string, policyARNs []string) (time.Time, error)
//
// Behaviour:
//   - g on a row whose delegation has account_id and regions opens the page.
//     It calls aws.session_policy_spec {profile} (profile is the delegation's
//     Profile), reads the policy with SessionPolicyStore.Read through
//     awsGrantsCLI(source_profile, nil), and lists the grants by Sid. A missing
//     policy lists "no grants". A row without account_id or regions does not
//     open the page; the message names what is missing.
//   - a opens the add form: the action input first, tab to the resource
//     input, enter shows GrantDiff ("+ <Sid> ...") and writes nothing. y
//     confirms; esc drops the change. Every key typed into an input goes to
//     the input.
//   - d on the selected grant shows "- <Sid>" and writes nothing; y confirms,
//     esc writes nothing.
//   - A write is SessionPolicyStore.Write of a document whose first
//     statements are the spec's lock_statements byte for byte, followed by the
//     grants. Then aws.grants_changed {profile, version, statements (the grant
//     count), sha256 (hex of the document)}. The page names the new version.
//   - Re-issue by the owner aws.status reports for the profile: console calls
//     aws.console_refresh {profile}; laptop calls awsGrantsReissueLaptop with
//     the spec's policy_arn, and a refusal naming root is shown; sso pushes
//     nothing; phone tells the operator to mint on the phone.
//   - A delegation with no source_profile asks for an access key id and a
//     secret. The secret never shows in any rendered view and never reaches
//     argv.
//   - Every message the page's commands produce reaches it while the
//     dashboard shows another view (gotcha #9).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/charmbracelet/x/ansi"
)

const (
	grantsAccount   = "420259807815"
	grantsPolicyARN = "arn:aws:iam::420259807815:policy/aiman/aiman-session-dev"
	grantsKeyID     = "AKIAIOSFODNN7EXAMPLE"
	grantsSecret    = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYzQ9vT3pLs"
	// The spec's lock statements are deliberately not what P1 would build, so
	// a client that rebuilds the lock instead of copying it fails.
	grantsLock0 = `{"Sid":"AimanLockFromServe","Effect":"Deny","NotAction":["iam:*","sts:*"],"Resource":"*","Condition":{"StringNotEquals":{"aws:RequestedRegion":["us-east-2"]}}}`
	grantsLock1 = `{"Sid":"AimanGuard","Effect":"Deny","Action":["iam:CreatePolicyVersion"],"Resource":"arn:aws:iam::*:policy/aiman/*"}`
)

var (
	grantLogs = awsdelegation.Grant{Sid: "AimanGrantLogs", Effect: "Allow", Action: []string{"s3:GetObject"}, Resource: []string{"arn:aws:s3:::logs/*"}}
	grantJobs = awsdelegation.Grant{Sid: "AimanGrantJobs", Effect: "Allow", Action: []string{"sqs:SendMessage"}, Resource: []string{"arn:aws:sqs:us-east-2:420259807815:jobs"}}
)

// --- fakes ---

// grantsRPC answers awsGrantsRPC like serve.
type grantsRPC struct {
	mu     sync.Mutex
	owner  string
	calls  []string
	params []map[string]any
}

func installGrantsRPC(t *testing.T, owner string) *grantsRPC {
	t.Helper()
	f := &grantsRPC{owner: owner}
	prev := awsGrantsRPC
	awsGrantsRPC = func(_ context.Context, _ config.Remote, method string, params any) (json.RawMessage, error) {
		b, _ := json.Marshal(params)
		var p map[string]any
		_ = json.Unmarshal(b, &p)
		f.mu.Lock()
		f.calls = append(f.calls, method)
		f.params = append(f.params, p)
		owner := f.owner
		f.mu.Unlock()
		var res any
		switch method {
		case "aws.session_policy_spec":
			res = map[string]any{
				"type": "aws_session_policy_spec", "profile": "dev",
				"policy_name": "aiman-session-dev", "path": "/aiman/", "policy_arn": grantsPolicyARN,
				"lock_statements": []json.RawMessage{json.RawMessage(grantsLock0), json.RawMessage(grantsLock1)},
				"max_bytes":       6144,
			}
		case "aws.status":
			res = map[string]any{"type": "aws_status", "profiles": []map[string]any{
				{"profile": "other", "status": "valid", "owner": "laptop"},
				{"profile": "dev", "status": "valid", "owner": owner},
			}}
		case "aws.grants_changed":
			res = map[string]any{"type": "aws_grants_changed"}
		case "aws.console_refresh":
			res = map[string]any{"type": "aws_console_refresh", "profile": "dev", "expires_at": "2099-01-01T00:00:00Z"}
		default:
			return nil, errors.New("unexpected " + method)
		}
		return json.Marshal(res)
	}
	t.Cleanup(func() { awsGrantsRPC = prev })
	return f
}

func (f *grantsRPC) callsOf(method string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for i, c := range f.calls {
		if c == method {
			out = append(out, f.params[i])
		}
	}
	return out
}

// grantsIAM is the operator's AWS account as the IAM CLI sees it.
type grantsIAM struct {
	mu       sync.Mutex
	exists   bool
	doc      string
	calls    [][]string
	profiles []string
	envs     [][]string
	written  []string // every --policy-document sent to create-policy*
}

type grantsIAMRunner struct{ f *grantsIAM }

func installGrantsIAM(t *testing.T, exists bool, grants ...awsdelegation.Grant) *grantsIAM {
	t.Helper()
	f := &grantsIAM{exists: exists}
	if exists {
		doc, err := awsdelegation.BuildSessionPolicy([]string{"us-east-2"}, grants)
		if err != nil {
			t.Fatal(err)
		}
		f.doc = doc
	}
	prev := awsGrantsCLI
	awsGrantsCLI = func(profile string, env []string) awsdelegation.AWSCLI {
		f.mu.Lock()
		f.profiles = append(f.profiles, profile)
		f.envs = append(f.envs, slices.Clone(env))
		f.mu.Unlock()
		return grantsIAMRunner{f}
	}
	t.Cleanup(func() { awsGrantsCLI = prev })
	return f
}

func argAfter(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func (r grantsIAMRunner) Run(_ context.Context, args ...string) ([]byte, error) {
	f := r.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, slices.Clone(args))
	if len(args) < 2 || args[0] != "iam" {
		return nil, fmt.Errorf("unexpected aws %v", args)
	}
	switch args[1] {
	case "get-policy":
		if argAfter(args, "--policy-arn") != grantsPolicyARN {
			return nil, fmt.Errorf("get-policy of %q, want %s", argAfter(args, "--policy-arn"), grantsPolicyARN)
		}
		if !f.exists {
			return nil, errors.New("aws iam get-policy: An error occurred (NoSuchEntity) when calling the GetPolicy operation: Policy " + grantsPolicyARN + " was not found.")
		}
		return []byte(`{"Policy":{"PolicyName":"aiman-session-dev","DefaultVersionId":"v2"}}`), nil
	case "get-policy-version":
		b, _ := json.Marshal(map[string]any{"PolicyVersion": map[string]any{"Document": f.doc, "VersionId": "v2", "IsDefaultVersion": true}})
		return b, nil
	case "list-policy-versions":
		return []byte(`{"Versions":[{"VersionId":"v2","IsDefaultVersion":true,"CreateDate":"2026-12-02T00:00:00Z"},{"VersionId":"v1","IsDefaultVersion":false,"CreateDate":"2026-12-01T00:00:00Z"}]}`), nil
	case "create-policy-version":
		d := argAfter(args, "--policy-document")
		f.written = append(f.written, d)
		f.doc = d
		return []byte(`{"PolicyVersion":{"VersionId":"v3","IsDefaultVersion":true}}`), nil
	case "create-policy":
		d := argAfter(args, "--policy-document")
		f.written = append(f.written, d)
		f.doc, f.exists = d, true
		return []byte(`{"Policy":{"PolicyName":"aiman-session-dev","DefaultVersionId":"v1"}}`), nil
	}
	return nil, fmt.Errorf("unexpected aws %v", args)
}

func (f *grantsIAM) writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.written)
}

func (f *grantsIAM) called(sub string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if len(c) > 1 && c[1] == sub {
			return true
		}
	}
	return false
}

func (f *grantsIAM) mutatingCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if len(c) > 1 && (strings.HasPrefix(c[1], "create-") || strings.HasPrefix(c[1], "delete-") || strings.HasPrefix(c[1], "set-")) {
			out = append(out, c[1])
		}
	}
	return out
}

// reissueRecorder replaces awsGrantsReissueLaptop.
type reissueRecorder struct {
	mu    sync.Mutex
	calls [][]string
	err   error
}

func installReissue(t *testing.T, err error) *reissueRecorder {
	t.Helper()
	r := &reissueRecorder{err: err}
	prev := awsGrantsReissueLaptop
	awsGrantsReissueLaptop = func(_ context.Context, _ config.Remote, _ *config.AWSDelegation, _ string, policyARNs []string) (time.Time, error) {
		r.mu.Lock()
		r.calls = append(r.calls, slices.Clone(policyARNs))
		r.mu.Unlock()
		if r.err != nil {
			return time.Time{}, r.err
		}
		return time.Now().Add(time.Hour), nil
	}
	t.Cleanup(func() { awsGrantsReissueLaptop = prev })
	return r
}

func (r *reissueRecorder) got() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

// --- model and driving ---

// grantsModel is one row for profile dev. withSource sets a source_profile.
// The remote host does not resolve, so nothing can reach a real host.
func grantsModel(withSource bool) AWSCredentialsModel {
	del := &config.AWSDelegation{Profile: "dev", SyncCredentials: true, AccountID: grantsAccount, Regions: []string{"us-east-2"}}
	if withSource {
		del.SourceProfile = "lab-admin"
	}
	m := NewAWSCredentialsModel(&config.Config{}, nil)
	m.localNames = nil
	m.entries = []awsHostEntry{{key: "k1", userAtHost: "code@grants-host.invalid", remoteProfile: "dev", status: awsCredStatusValid,
		del: del, remote: config.Remote{Name: "grants", Host: "grants-host.invalid", User: "code"}}}
	return m
}

var cmdType = reflect.TypeOf(tea.Cmd(nil))

// runGrantsCmd runs cmd and every command a batch or sequence holds. A
// command that does not answer within a short time (a tick, a cursor blink)
// is dropped, so only the page's own work comes back.
func runGrantsCmd(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	ch := make(chan tea.Msg, 1)
	go func() { ch <- cmd() }()
	var msg tea.Msg
	select {
	case msg = <-ch:
	case <-time.After(300 * time.Millisecond):
		return nil
	}
	if msg == nil {
		return nil
	}
	if rv := reflect.ValueOf(msg); rv.Kind() == reflect.Slice && rv.Type().Elem() == cmdType {
		var out []tea.Msg
		for i := 0; i < rv.Len(); i++ {
			c, _ := rv.Index(i).Interface().(tea.Cmd)
			out = append(out, runGrantsCmd(c)...)
		}
		return out
	}
	return []tea.Msg{msg}
}

func grantsView(m AWSCredentialsModel) string { return ansi.Strip(m.viewString()) }

func grantsFeed(t *testing.T, m AWSCredentialsModel, msg tea.Msg) (AWSCredentialsModel, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(msg)
	return next.(AWSCredentialsModel), cmd
}

// grantsDrive feeds every message cmd yields back to the model, and the
// commands those produce, until done holds or the rounds run out. check runs
// on every model along the way.
func grantsDrive(t *testing.T, m AWSCredentialsModel, cmd tea.Cmd, done func(AWSCredentialsModel) bool, check func(AWSCredentialsModel)) AWSCredentialsModel {
	t.Helper()
	for i := 0; i < 8 && !done(m); i++ {
		var next []tea.Cmd
		for _, msg := range runGrantsCmd(cmd) {
			var c tea.Cmd
			m, c = grantsFeed(t, m, msg)
			if check != nil {
				check(m)
			}
			if c != nil {
				next = append(next, c)
			}
		}
		if len(next) == 0 {
			break
		}
		cmd = tea.Batch(next...)
	}
	if !done(m) {
		t.Fatalf("condition not reached; view:\n%s", grantsView(m))
	}
	return m
}

// typeText presses each rune of s; the commands they return (cursor blinks)
// are not needed.
func grantsType(t *testing.T, m AWSCredentialsModel, s string, check func(AWSCredentialsModel)) AWSCredentialsModel {
	t.Helper()
	for _, r := range s {
		m, _ = grantsFeed(t, m, pressRune(r))
		if check != nil {
			check(m)
		}
	}
	return m
}

func viewHas(subs ...string) func(AWSCredentialsModel) bool {
	return func(m AWSCredentialsModel) bool {
		v := grantsView(m)
		for _, s := range subs {
			if !strings.Contains(v, s) {
				return false
			}
		}
		return true
	}
}

// openGrants presses g and drives until both grants are listed.
func openGrants(t *testing.T, m AWSCredentialsModel) AWSCredentialsModel {
	t.Helper()
	m, cmd := grantsFeed(t, m, pressKey("g"))
	if cmd == nil {
		t.Fatalf("g did not start reading the grants; view:\n%s", grantsView(m))
	}
	return grantsDrive(t, m, cmd, viewHas("AimanGrantLogs", "AimanGrantJobs"), nil)
}

// addGrant opens the add form, fills it and presses enter for the diff.
func addGrant(t *testing.T, m AWSCredentialsModel, action, resource string) AWSCredentialsModel {
	t.Helper()
	m, _ = grantsFeed(t, m, pressKey("a"))
	m = grantsType(t, m, action, nil)
	m, _ = grantsFeed(t, m, pressKey("tab"))
	m = grantsType(t, m, resource, nil)
	m, _ = grantsFeed(t, m, pressKey("enter"))
	return m
}

// writtenDoc checks a written document: the spec's lock statements first, byte
// for byte, then only grant statements. It returns the grants.
func writtenDoc(t *testing.T, doc string) []awsdelegation.Grant {
	t.Helper()
	var p struct {
		Version   string            `json:"Version"`
		Statement []json.RawMessage `json:"Statement"`
	}
	if err := json.Unmarshal([]byte(doc), &p); err != nil {
		t.Fatalf("written document is not JSON: %v\n%s", err, doc)
	}
	if p.Version != "2012-10-17" {
		t.Errorf("Version = %q", p.Version)
	}
	if len(p.Statement) < 2 || string(p.Statement[0]) != grantsLock0 || string(p.Statement[1]) != grantsLock1 {
		t.Fatalf("the document must start with the spec's lock_statements byte for byte:\n%s", doc)
	}
	grants, err := awsdelegation.ParseSessionPolicy(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Statement) != 2+len(grants) {
		t.Fatalf("the document holds %d statements beside the lock and %d grants; only grants may follow the lock:\n%s",
			len(p.Statement)-2, len(grants), doc)
	}
	return grants
}

func sids(gs []awsdelegation.Grant) []string {
	var out []string
	for _, g := range gs {
		out = append(out, g.Sid)
	}
	slices.Sort(out)
	return out
}

// --- tests ---

func TestAWSGrantsOpenListsGrants(t *testing.T) {
	rpc := installGrantsRPC(t, "sso")
	iam := installGrantsIAM(t, true, grantLogs, grantJobs)

	openGrants(t, grantsModel(true))

	specs := rpc.callsOf("aws.session_policy_spec")
	if len(specs) != 1 || specs[0]["profile"] != "dev" {
		t.Fatalf("aws.session_policy_spec params = %v, want one call with profile dev", specs)
	}
	iam.mu.Lock()
	profiles, envs := slices.Clone(iam.profiles), slices.Clone(iam.envs)
	iam.mu.Unlock()
	if len(profiles) == 0 || profiles[0] != "lab-admin" {
		t.Fatalf("CLI profiles = %v, want the delegation's source_profile lab-admin", profiles)
	}
	for _, env := range envs {
		for _, kv := range env {
			if strings.HasPrefix(kv, "AWS_SECRET_ACCESS_KEY=") {
				t.Fatal("a source_profile read must not pass a typed secret")
			}
		}
	}
	if !iam.called("get-policy") || !iam.called("get-policy-version") {
		t.Fatal("the page must read the policy with get-policy and get-policy-version")
	}
	if w := iam.mutatingCalls(); len(w) != 0 {
		t.Fatalf("opening the page wrote %v", w)
	}
	if n := len(rpc.callsOf("aws.grants_changed")); n != 0 {
		t.Fatalf("opening the page reported %d grants changes", n)
	}
}

func TestAWSGrantsNeedsAccountAndRegions(t *testing.T) {
	rpc := installGrantsRPC(t, "sso")
	installGrantsIAM(t, true, grantLogs)

	for _, tc := range []struct {
		name string
		edit func(*config.AWSDelegation)
		want string
	}{
		{"no account", func(d *config.AWSDelegation) { d.AccountID = "" }, "account_id"},
		{"no regions", func(d *config.AWSDelegation) { d.Regions = nil }, "regions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := grantsModel(true)
			tc.edit(m.entries[0].del)
			m, cmd := grantsFeed(t, m, pressKey("g"))
			runGrantsCmd(cmd)
			if !strings.Contains(grantsView(m), tc.want) {
				t.Fatalf("g on a row without %s must say so:\n%s", tc.want, grantsView(m))
			}
		})
	}
	if n := len(rpc.callsOf("aws.session_policy_spec")); n != 0 {
		t.Fatalf("a row that cannot have grants called aws.session_policy_spec %d times", n)
	}
}

func TestAWSGrantsAddShowsDiffThenWrites(t *testing.T) {
	rpc := installGrantsRPC(t, "sso")
	iam := installGrantsIAM(t, true, grantLogs, grantJobs)
	reissue := installReissue(t, nil)

	const action, resource = "dynamodb:GetItem", "arn:aws:dynamodb:us-east-2:420259807815:table/orders"
	want, err := awsdelegation.NewGrant([]string{action}, []string{resource}, "")
	if err != nil {
		t.Fatal(err)
	}

	m := openGrants(t, grantsModel(true))
	m = addGrant(t, m, action, resource)
	if v := grantsView(m); !strings.Contains(v, "+ "+want.Sid) {
		t.Fatalf("enter must show the diff with + %s:\n%s", want.Sid, v)
	}
	if w := iam.mutatingCalls(); len(w) != 0 {
		t.Fatalf("the diff step wrote %v before confirm", w)
	}

	m, cmd := grantsFeed(t, m, pressKey("y"))
	if cmd == nil {
		t.Fatal("y did not write")
	}
	m = grantsDrive(t, m, cmd, func(m AWSCredentialsModel) bool {
		return len(rpc.callsOf("aws.grants_changed")) > 0 && strings.Contains(grantsView(m), "v3")
	}, nil)

	if !iam.called("create-policy-version") || iam.called("create-policy") {
		t.Fatal("an existing policy gets a new default version, not a new policy")
	}
	writes := iam.writes()
	if len(writes) != 1 {
		t.Fatalf("documents written = %d, want 1", len(writes))
	}
	got := writtenDoc(t, writes[0])
	if s := sids(got); !slices.Equal(s, sids([]awsdelegation.Grant{grantLogs, grantJobs, want})) {
		t.Fatalf("written grants = %v, want the two existing plus %s", s, want.Sid)
	}
	for _, g := range got {
		if g.Sid == want.Sid && (!slices.Equal(g.Action, []string{action}) || !slices.Equal(g.Resource, []string{resource})) {
			t.Fatalf("new grant = %+v, want %s on %s", g, action, resource)
		}
	}

	changed := rpc.callsOf("aws.grants_changed")
	if len(changed) != 1 {
		t.Fatalf("aws.grants_changed calls = %d, want 1", len(changed))
	}
	sum := sha256.Sum256([]byte(writes[0]))
	p := changed[0]
	if p["profile"] != "dev" || p["version"] != "v3" || p["statements"] != float64(3) || p["sha256"] != hex.EncodeToString(sum[:]) {
		t.Fatalf("aws.grants_changed params = %v, want profile dev, version v3, statements 3, sha256 of the document", p)
	}
	if n := len(reissue.got()); n != 0 {
		t.Fatalf("an sso-owned profile must push nothing; laptop re-issue ran %d times", n)
	}
	if n := len(rpc.callsOf("aws.console_refresh")); n != 0 {
		t.Fatalf("an sso-owned profile must push nothing; console_refresh ran %d times", n)
	}
}

func TestAWSGrantsAddEscWritesNothing(t *testing.T) {
	rpc := installGrantsRPC(t, "sso")
	iam := installGrantsIAM(t, true, grantLogs, grantJobs)

	m := openGrants(t, grantsModel(true))
	m = addGrant(t, m, "s3:PutObject", "arn:aws:s3:::uploads/*")
	if !strings.Contains(grantsView(m), "+ AimanGrant") {
		t.Fatalf("no diff shown:\n%s", grantsView(m))
	}
	m, cmd := grantsFeed(t, m, pressKey("esc"))
	runGrantsCmd(cmd)
	if w := iam.mutatingCalls(); len(w) != 0 {
		t.Fatalf("esc on the confirm wrote %v", w)
	}
	if n := len(rpc.callsOf("aws.grants_changed")); n != 0 {
		t.Fatal("esc on the confirm reported a change")
	}
	if !viewHas("AimanGrantLogs", "AimanGrantJobs")(m) {
		t.Fatalf("esc on the confirm must keep the page with its grants:\n%s", grantsView(m))
	}
}

// removedSid presses d and returns the Sid the diff removes.
func removedSid(t *testing.T, m AWSCredentialsModel) (AWSCredentialsModel, string) {
	t.Helper()
	m, _ = grantsFeed(t, m, pressKey("d"))
	v := grantsView(m)
	switch {
	case strings.Contains(v, "- AimanGrantLogs") && !strings.Contains(v, "- AimanGrantJobs"):
		return m, "AimanGrantLogs"
	case strings.Contains(v, "- AimanGrantJobs") && !strings.Contains(v, "- AimanGrantLogs"):
		return m, "AimanGrantJobs"
	}
	t.Fatalf("d must show exactly one - <Sid> line:\n%s", v)
	return m, ""
}

func TestAWSGrantsRemoveConfirmWrites(t *testing.T) {
	rpc := installGrantsRPC(t, "sso")
	iam := installGrantsIAM(t, true, grantLogs, grantJobs)

	m := openGrants(t, grantsModel(true))
	m, gone := removedSid(t, m)
	if w := iam.mutatingCalls(); len(w) != 0 {
		t.Fatalf("d wrote %v before confirm", w)
	}
	m, cmd := grantsFeed(t, m, pressKey("y"))
	if cmd == nil {
		t.Fatal("y did not write")
	}
	grantsDrive(t, m, cmd, func(AWSCredentialsModel) bool { return len(rpc.callsOf("aws.grants_changed")) > 0 }, nil)

	writes := iam.writes()
	if len(writes) != 1 {
		t.Fatalf("documents written = %d, want 1", len(writes))
	}
	got := writtenDoc(t, writes[0])
	if len(got) != 1 || got[0].Sid == gone {
		t.Fatalf("written grants = %v, want only the one not removed (%s removed)", sids(got), gone)
	}
	if p := rpc.callsOf("aws.grants_changed")[0]; p["statements"] != float64(1) {
		t.Fatalf("aws.grants_changed statements = %v, want 1", p["statements"])
	}
}

func TestAWSGrantsRemoveEscWritesNothing(t *testing.T) {
	rpc := installGrantsRPC(t, "sso")
	iam := installGrantsIAM(t, true, grantLogs, grantJobs)

	m := openGrants(t, grantsModel(true))
	m, _ = removedSid(t, m)
	m, cmd := grantsFeed(t, m, pressKey("esc"))
	runGrantsCmd(cmd)
	if w := iam.mutatingCalls(); len(w) != 0 {
		t.Fatalf("esc on the confirm wrote %v", w)
	}
	if n := len(rpc.callsOf("aws.grants_changed")); n != 0 {
		t.Fatal("esc on the confirm reported a change")
	}
	if !viewHas("AimanGrantLogs", "AimanGrantJobs")(m) {
		t.Fatalf("esc on the confirm must keep both grants listed:\n%s", grantsView(m))
	}
}

func TestAWSGrantsAccessKeyPromptMasksSecret(t *testing.T) {
	rpc := installGrantsRPC(t, "sso")
	iam := installGrantsIAM(t, false)

	leaks := func(m AWSCredentialsModel) {
		t.Helper()
		for _, v := range []string{grantsView(m), ansi.Strip(m.View().Content)} {
			for i := 0; i+8 <= len(grantsSecret); i++ {
				if strings.Contains(v, grantsSecret[i:i+8]) {
					t.Fatalf("the view shows part of the secret (%q):\n%s", grantsSecret[i:i+8], v)
				}
			}
		}
	}

	m, cmd := grantsFeed(t, grantsModel(false), pressKey("g"))
	runGrantsCmd(cmd)
	if v := strings.ToLower(grantsView(m)); !strings.Contains(v, "access key") {
		t.Fatalf("a delegation without source_profile must ask for an access key:\n%s", grantsView(m))
	}
	m = grantsType(t, m, grantsKeyID, leaks)
	m, _ = grantsFeed(t, m, pressKey("enter"))
	if v := strings.ToLower(grantsView(m)); !strings.Contains(v, "secret") {
		t.Fatalf("enter after the key id must ask for the secret:\n%s", grantsView(m))
	}
	m = grantsType(t, m, grantsSecret, leaks)
	if iam.called("get-policy") {
		t.Fatal("the page read the policy before the secret was entered")
	}
	m, cmd = grantsFeed(t, m, pressKey("enter"))
	leaks(m)
	if cmd == nil {
		t.Fatal("enter after the secret did not start reading")
	}
	m = grantsDrive(t, m, cmd, func(m AWSCredentialsModel) bool {
		return iam.called("get-policy") && strings.Contains(strings.ToLower(grantsView(m)), "no grants")
	}, leaks)

	m = addGrant(t, m, "s3:GetObject", "arn:aws:s3:::reports/*")
	leaks(m)
	m, cmd = grantsFeed(t, m, pressKey("y"))
	m = grantsDrive(t, m, cmd, func(AWSCredentialsModel) bool { return len(rpc.callsOf("aws.grants_changed")) > 0 }, leaks)
	leaks(m)

	if !iam.called("create-policy") {
		t.Fatal("a missing policy must be created with create-policy")
	}
	iam.mu.Lock()
	defer iam.mu.Unlock()
	for _, c := range iam.calls {
		for _, a := range c {
			if strings.Contains(a, grantsSecret) {
				t.Fatalf("the secret reached argv: %v", c)
			}
		}
	}
	if len(iam.profiles) == 0 {
		t.Fatal("the CLI seam was never built")
	}
	for i, env := range iam.envs {
		if iam.profiles[i] != "" {
			t.Fatalf("a typed key must not name a profile, got %q", iam.profiles[i])
		}
		if !slices.Contains(env, "AWS_ACCESS_KEY_ID="+grantsKeyID) || !slices.Contains(env, "AWS_SECRET_ACCESS_KEY="+grantsSecret) {
			t.Fatalf("the typed key must reach the CLI only through env, got %d entries", len(env))
		}
	}
}

func TestAWSGrantsReissueByOwner(t *testing.T) {
	for _, tc := range []struct {
		owner      string
		reissueErr error
		consoleN   int
		laptopN    int
		viewWants  []string
	}{
		{owner: "console", consoleN: 1},
		{owner: "laptop", reissueErr: errors.New("get temporary credentials: the source profile is the account root; root cannot use a managed session policy"),
			laptopN: 1, viewWants: []string{"root"}},
		{owner: "phone", viewWants: []string{"phone"}},
		{owner: "sso"},
	} {
		t.Run(tc.owner, func(t *testing.T) {
			rpc := installGrantsRPC(t, tc.owner)
			installGrantsIAM(t, true, grantLogs, grantJobs)
			reissue := installReissue(t, tc.reissueErr)

			m := openGrants(t, grantsModel(true))
			m = addGrant(t, m, "s3:PutObject", "arn:aws:s3:::uploads/*")
			m, cmd := grantsFeed(t, m, pressKey("y"))
			m = grantsDrive(t, m, cmd, func(m AWSCredentialsModel) bool {
				if len(rpc.callsOf("aws.grants_changed")) == 0 {
					return false
				}
				if len(rpc.callsOf("aws.console_refresh")) < tc.consoleN || len(reissue.got()) < tc.laptopN {
					return false
				}
				return viewHas(tc.viewWants...)(m)
			}, nil)

			if refresh := rpc.callsOf("aws.console_refresh"); len(refresh) != tc.consoleN {
				t.Fatalf("aws.console_refresh calls = %d, want %d", len(refresh), tc.consoleN)
			} else if tc.consoleN > 0 && refresh[0]["profile"] != "dev" {
				t.Fatalf("aws.console_refresh params = %v, want profile dev", refresh[0])
			}
			got := reissue.got()
			if len(got) != tc.laptopN {
				t.Fatalf("laptop re-issues = %d, want %d", len(got), tc.laptopN)
			}
			if tc.laptopN > 0 && !slices.Equal(got[0], []string{grantsPolicyARN}) {
				t.Fatalf("laptop re-issue policy ARNs = %v, want [%s]", got[0], grantsPolicyARN)
			}
			if tc.reissueErr != nil {
				v := strings.ToLower(grantsView(m))
				if !strings.Contains(v, "root") || !strings.Contains(v, "re-issue") {
					t.Fatalf("a refused re-issue must say so and name root:\n%s", grantsView(m))
				}
			}
		})
	}
}

// The page's results reach it while the dashboard shows another view.
func TestAWSGrantsResultsRoutedWhileOffPage(t *testing.T) {
	rpc := installGrantsRPC(t, "sso")
	iam := installGrantsIAM(t, true, grantLogs, grantJobs)

	m := openGrants(t, grantsModel(true))
	m = addGrant(t, m, "s3:PutObject", "arn:aws:s3:::uploads/*")
	m, cmd := grantsFeed(t, m, pressKey("y"))
	if cmd == nil {
		t.Fatal("y did not write")
	}

	dash := &Model{state: viewStateMain, awsCredentials: m}
	update := func(msg tea.Msg) (c tea.Cmd) {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("the dashboard panicked on %T while on another view (not routed to the credentials page): %v", msg, r)
			}
		}()
		next, c := dash.Update(msg)
		dash = next.(*Model)
		return c
	}
	for i := 0; i < 8; i++ {
		if len(rpc.callsOf("aws.grants_changed")) > 0 && strings.Contains(grantsView(dash.awsCredentials), "v3") {
			break
		}
		var next []tea.Cmd
		for _, msg := range runGrantsCmd(cmd) {
			if c := update(msg); c != nil {
				next = append(next, c)
			}
		}
		if len(next) == 0 {
			break
		}
		cmd = tea.Batch(next...)
	}
	if dash.state != viewStateMain {
		t.Fatalf("routing a grants result must not change the view, got %v", dash.state)
	}
	if len(iam.writes()) != 1 {
		t.Fatalf("documents written = %d, want 1", len(iam.writes()))
	}
	if len(rpc.callsOf("aws.grants_changed")) != 1 || !strings.Contains(grantsView(dash.awsCredentials), "v3") {
		t.Fatalf("the write result was dropped off the page; grants_changed calls %d, page:\n%s",
			len(rpc.callsOf("aws.grants_changed")), grantsView(dash.awsCredentials))
	}
}
