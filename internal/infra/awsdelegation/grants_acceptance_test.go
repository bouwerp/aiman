package awsdelegation

// Acceptance tests for docs/specs/aws-grants.md §1 (piece P1). Children must
// not edit this file.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type grantsFakeCLI struct {
	calls   [][]string
	answers func(args []string) ([]byte, error)
}

func (f *grantsFakeCLI) Run(_ context.Context, args ...string) ([]byte, error) {
	f.calls = append(f.calls, append([]string(nil), args...))
	return f.answers(args)
}

func argValue(args []string, flag string) string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func hasSub(args []string, sub string) bool {
	for _, a := range args {
		if a == sub {
			return true
		}
	}
	return false
}

func TestGrantsNamesAndARN(t *testing.T) {
	if got := SessionPolicyName("acme-dev"); got != "aiman-session-acme-dev" {
		t.Errorf("SessionPolicyName = %q", got)
	}
	if got := SessionPolicyName("a b/c"); got != "aiman-session-a-b-c" {
		t.Errorf("SessionPolicyName sanitised = %q", got)
	}
	if got := SessionPolicyARN("123456789012", "acme-dev"); got != "arn:aws:iam::123456789012:policy/aiman/aiman-session-acme-dev" {
		t.Errorf("SessionPolicyARN = %q", got)
	}
}

func TestGrantsNewGrant(t *testing.T) {
	g, err := NewGrant([]string{" lambda:InvokeFunction "}, []string{"arn:aws:lambda:eu-west-1:1:function:f"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(g.Sid, GrantSidPrefix) || len(g.Sid) != len(GrantSidPrefix)+8 {
		t.Errorf("derived Sid = %q", g.Sid)
	}
	if g.Effect != "Allow" || g.Action[0] != "lambda:InvokeFunction" {
		t.Errorf("grant = %+v", g)
	}
	g2, _ := NewGrant([]string{"lambda:InvokeFunction"}, []string{"arn:aws:lambda:eu-west-1:1:function:f"}, "")
	if g2.Sid != g.Sid {
		t.Errorf("derived Sid not stable: %q vs %q", g.Sid, g2.Sid)
	}
	for _, c := range []struct {
		actions, resources []string
		sid                string
	}{
		{nil, []string{"*"}, ""},
		{[]string{"lambda:InvokeFunction"}, nil, ""},
		{[]string{"notanaction"}, []string{"*"}, ""},
		{[]string{"s3:GetObject"}, []string{"*"}, "Other1"},
		{[]string{"s3:GetObject"}, []string{"*"}, "AimanGrant-x"},
	} {
		if _, err := NewGrant(c.actions, c.resources, c.sid); err == nil {
			t.Errorf("NewGrant(%v, %v, %q) = nil error", c.actions, c.resources, c.sid)
		}
	}
	if g, err := NewGrant([]string{"s3:GetObject"}, []string{"*"}, "AimanGrantReports"); err != nil || g.Sid != "AimanGrantReports" {
		t.Errorf("explicit Sid: %v %+v", err, g)
	}
}

func TestGrantsBuildKeepsLockAndGuard(t *testing.T) {
	g, _ := NewGrant([]string{"lambda:InvokeFunction"}, []string{"arn:aws:lambda:eu-west-1:1:function:f"}, "")
	doc, err := BuildSessionPolicy([]string{"eu-west-1"}, []Grant{g})
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Version   string
		Statement []map[string]any
	}
	if err := json.Unmarshal([]byte(doc), &parsed); err != nil {
		t.Fatalf("doc is not JSON: %v", err)
	}
	if parsed.Version != "2012-10-17" {
		t.Errorf("Version = %q", parsed.Version)
	}
	lock := regionPolicyDocument([]string{"eu-west-1"})
	n := len(lock.Statement)
	if len(parsed.Statement) != n+2 {
		t.Fatalf("statements = %d, want lock %d + guard + grant", len(parsed.Statement), n)
	}
	lockJSON, _ := json.Marshal(lock.Statement)
	gotLock, _ := json.Marshal(parsed.Statement[:n])
	var a, b any
	_ = json.Unmarshal(lockJSON, &a)
	_ = json.Unmarshal(gotLock, &b)
	if fmt.Sprint(a) != fmt.Sprint(b) {
		t.Errorf("lock statements changed:\n%s\nwant\n%s", gotLock, lockJSON)
	}
	guard := parsed.Statement[n]
	if guard["Sid"] != "AimanGuard" || guard["Effect"] != "Deny" {
		t.Errorf("guard = %v", guard)
	}
	guardJSON, _ := json.Marshal(guard)
	for _, want := range []string{"iam:CreatePolicyVersion", "iam:SetDefaultPolicyVersion", "iam:DeletePolicy", "arn:aws:iam::*:policy/aiman/*"} {
		if !strings.Contains(string(guardJSON), want) {
			t.Errorf("guard lacks %s: %s", want, guardJSON)
		}
	}
	if parsed.Statement[n+1]["Sid"] != g.Sid {
		t.Errorf("grant not last: %v", parsed.Statement[n+1])
	}
	stmts, err := SessionLockStatements([]string{"eu-west-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(stmts) != n+1 {
		t.Fatalf("SessionLockStatements = %d, want %d", len(stmts), n+1)
	}
	for _, s := range stmts {
		if !strings.Contains(doc, string(s)) {
			t.Errorf("lock statement not byte for byte in doc: %s", s)
		}
	}
}

func TestGrantsBuildRefusals(t *testing.T) {
	g, _ := NewGrant([]string{"s3:GetObject"}, []string{"*"}, "AimanGrantA")
	if _, err := BuildSessionPolicy(nil, []Grant{g}); err == nil {
		t.Error("no regions: want error")
	}
	if _, err := BuildSessionPolicy([]string{"eu-west-1"}, []Grant{g, g}); err == nil {
		t.Error("duplicate Sid: want error")
	}
	deny := g
	deny.Sid, deny.Effect = "AimanGrantB", "Deny"
	if _, err := BuildSessionPolicy([]string{"eu-west-1"}, []Grant{deny}); err == nil {
		t.Error("Deny grant: want error")
	}
	bad := g
	bad.Sid = "Other"
	if _, err := BuildSessionPolicy([]string{"eu-west-1"}, []Grant{bad}); err == nil {
		t.Error("Sid without prefix: want error")
	}
	var many []Grant
	for i := 0; i < 60; i++ {
		gi, _ := NewGrant([]string{"lambda:InvokeFunction"}, []string{fmt.Sprintf("arn:aws:lambda:eu-west-1:123456789012:function:function-number-%03d", i)}, "")
		many = append(many, gi)
	}
	_, err := BuildSessionPolicy([]string{"eu-west-1"}, many)
	if err == nil || !strings.Contains(err.Error(), "6144") {
		t.Errorf("over cap: err = %v, want one naming 6144", err)
	}
}

func TestGrantsParseRoundTrip(t *testing.T) {
	g1, _ := NewGrant([]string{"lambda:InvokeFunction"}, []string{"arn:aws:lambda:eu-west-1:1:function:f"}, "")
	g2, _ := NewGrant([]string{"sqs:SendMessage", "sqs:GetQueueUrl"}, []string{"*"}, "AimanGrantQueue")
	doc, err := BuildSessionPolicy([]string{"eu-west-1", "eu-west-2"}, []Grant{g1, g2})
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseSessionPolicy(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Sid != g1.Sid || got[1].Sid != "AimanGrantQueue" || len(got[1].Action) != 2 {
		t.Errorf("parsed = %+v", got)
	}
	empty, err := ParseSessionPolicy(BuildRegionPolicy([]string{"eu-west-1"}))
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("no grants: %v %#v", err, empty)
	}
	str, err := ParseSessionPolicy(`{"Version":"2012-10-17","Statement":[{"Sid":"AimanGrantX","Effect":"Allow","Action":"s3:GetObject","Resource":"*"}]}`)
	if err != nil || len(str) != 1 || str[0].Action[0] != "s3:GetObject" || str[0].Resource[0] != "*" {
		t.Errorf("string Action/Resource: %v %+v", err, str)
	}
	if _, err := ParseSessionPolicy("{"); err == nil {
		t.Error("bad JSON: want error")
	}
}

func TestGrantsDiff(t *testing.T) {
	a, _ := NewGrant([]string{"s3:GetObject"}, []string{"*"}, "AimanGrantA")
	b, _ := NewGrant([]string{"lambda:InvokeFunction"}, []string{"arn:f"}, "AimanGrantB")
	b2 := b
	b2.Resource = []string{"arn:g"}
	if d := GrantDiff([]Grant{a, b}, []Grant{a, b}); d != "" {
		t.Errorf("equal diff = %q", d)
	}
	d := GrantDiff([]Grant{a, b}, []Grant{b2})
	want := "- AimanGrantA Allow s3:GetObject on *\n- AimanGrantB Allow lambda:InvokeFunction on arn:f\n+ AimanGrantB Allow lambda:InvokeFunction on arn:g\n"
	if d != want {
		t.Errorf("diff =\n%s\nwant\n%s", d, want)
	}
}

func TestGrantsStoreReadMissing(t *testing.T) {
	f := &grantsFakeCLI{answers: func(args []string) ([]byte, error) {
		return nil, errors.New("aws iam get-policy: An error occurred (NoSuchEntity) when calling the GetPolicy operation")
	}}
	_, _, exists, err := SessionPolicyStore{CLI: f, AccountID: "123456789012"}.Read(context.Background(), "acme")
	if err != nil || exists {
		t.Errorf("missing policy: exists=%v err=%v", exists, err)
	}
}

func TestGrantsStoreReadDefaultVersion(t *testing.T) {
	f := &grantsFakeCLI{answers: func(args []string) ([]byte, error) {
		switch {
		case hasSub(args, "get-policy"):
			return []byte(`{"Policy":{"DefaultVersionId":"v3"}}`), nil
		case hasSub(args, "get-policy-version"):
			if argValue(args, "--version-id") != "v3" {
				return nil, errors.New("wrong version")
			}
			return []byte(`{"PolicyVersion":{"Document":"%7B%22Version%22%3A%222012-10-17%22%7D","VersionId":"v3"}}`), nil
		}
		return nil, errors.New("unexpected")
	}}
	doc, ver, exists, err := SessionPolicyStore{CLI: f, AccountID: "123456789012"}.Read(context.Background(), "acme")
	if err != nil || !exists || ver != "v3" || doc != `{"Version":"2012-10-17"}` {
		t.Errorf("Read = %q %q %v %v", doc, ver, exists, err)
	}
	if argValue(f.calls[0], "--policy-arn") != "arn:aws:iam::123456789012:policy/aiman/aiman-session-acme" {
		t.Errorf("get-policy argv = %v", f.calls[0])
	}
}

func TestGrantsStoreCreate(t *testing.T) {
	f := &grantsFakeCLI{answers: func(args []string) ([]byte, error) {
		if hasSub(args, "get-policy") {
			return nil, errors.New("NoSuchEntity")
		}
		if hasSub(args, "create-policy") {
			return []byte(`{"Policy":{"DefaultVersionId":"v1"}}`), nil
		}
		return nil, fmt.Errorf("unexpected %v", args)
	}}
	ver, created, err := SessionPolicyStore{CLI: f, AccountID: "1"}.Write(context.Background(), "acme", `{"Version":"2012-10-17"}`)
	if err != nil || !created || ver != "v1" {
		t.Fatalf("Write = %q %v %v", ver, created, err)
	}
	last := f.calls[len(f.calls)-1]
	if argValue(last, "--policy-name") != "aiman-session-acme" || argValue(last, "--path") != "/aiman/" || argValue(last, "--policy-document") != `{"Version":"2012-10-17"}` {
		t.Errorf("create-policy argv = %v", last)
	}
}

func TestGrantsStorePrunesOldestAtFiveVersions(t *testing.T) {
	f := &grantsFakeCLI{answers: func(args []string) ([]byte, error) {
		switch {
		case hasSub(args, "get-policy"):
			return []byte(`{"Policy":{"DefaultVersionId":"v5"}}`), nil
		case hasSub(args, "list-policy-versions"):
			return []byte(`{"Versions":[
				{"VersionId":"v5","IsDefaultVersion":true,"CreateDate":"2026-12-05T00:00:00Z"},
				{"VersionId":"v4","IsDefaultVersion":false,"CreateDate":"2026-12-04T00:00:00Z"},
				{"VersionId":"v2","IsDefaultVersion":false,"CreateDate":"2026-12-02T00:00:00Z"},
				{"VersionId":"v3","IsDefaultVersion":false,"CreateDate":"2026-12-03T00:00:00Z"},
				{"VersionId":"v1","IsDefaultVersion":false,"CreateDate":"2026-12-01T00:00:00Z"}]}`), nil
		case hasSub(args, "delete-policy-version"):
			return []byte(`{}`), nil
		case hasSub(args, "create-policy-version"):
			return []byte(`{"PolicyVersion":{"VersionId":"v6","IsDefaultVersion":true}}`), nil
		}
		return nil, fmt.Errorf("unexpected %v", args)
	}}
	ver, created, err := SessionPolicyStore{CLI: f, AccountID: "1"}.Write(context.Background(), "acme", `{}`)
	if err != nil || created || ver != "v6" {
		t.Fatalf("Write = %q %v %v", ver, created, err)
	}
	var delIdx, createIdx = -1, -1
	for i, c := range f.calls {
		if hasSub(c, "delete-policy-version") {
			delIdx = i
			if argValue(c, "--version-id") != "v1" {
				t.Errorf("deleted %v, want v1", c)
			}
		}
		if hasSub(c, "create-policy-version") {
			createIdx = i
			if !hasSub(c, "--set-as-default") {
				t.Errorf("create-policy-version without --set-as-default: %v", c)
			}
		}
	}
	if delIdx < 0 || createIdx < 0 || delIdx > createIdx {
		t.Errorf("want delete before create: calls %v", f.calls)
	}
}

func TestGrantsStoreNoPruneUnderFive(t *testing.T) {
	f := &grantsFakeCLI{answers: func(args []string) ([]byte, error) {
		switch {
		case hasSub(args, "get-policy"):
			return []byte(`{"Policy":{"DefaultVersionId":"v1"}}`), nil
		case hasSub(args, "list-policy-versions"):
			return []byte(`{"Versions":[{"VersionId":"v1","IsDefaultVersion":true,"CreateDate":"2026-12-01T00:00:00Z"}]}`), nil
		case hasSub(args, "create-policy-version"):
			return []byte(`{"PolicyVersion":{"VersionId":"v2"}}`), nil
		}
		return nil, fmt.Errorf("unexpected %v", args)
	}}
	if _, _, err := (SessionPolicyStore{CLI: f, AccountID: "1"}).Write(context.Background(), "acme", `{}`); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls {
		if hasSub(c, "delete-policy-version") {
			t.Errorf("pruned under five versions: %v", c)
		}
	}
}
