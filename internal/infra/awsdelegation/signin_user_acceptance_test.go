package awsdelegation

// Acceptance test for P5 of docs/specs/aws-console-login.md: `aiman aws
// signin-user-apply` creates the dedicated IAM user console sign-in uses
// (D2, D9) and lets it assume the delegated role, through the AWS CLI.
//
// API this test fixes:
//
//	const DefaultSigninUserName = "aiman-signin"
//	const SignInLocalDevelopmentPolicyARN = "arn:aws:iam::aws:policy/SignInLocalDevelopmentAccess"
//	type SigninUserSpec struct {
//		Profile  string // admin profile the AWSCLI runs under (informational here)
//		Account  string // empty: sts get-caller-identity
//		Name     string // empty: DefaultSigninUserName
//		RoleName string // empty: DefaultDelegatedRoleName
//		DryRun   bool   // read calls only
//	}
//	type SigninUserResult struct {
//		Account      string
//		UserName     string
//		UserARN      string
//		RoleARN      string
//		CreatedUser  bool
//		TrustUpdated bool
//		ConsoleURL   string   // https://<account>.signin.aws.amazon.com/console
//		ManualSteps  []string // set a console password; add MFA
//	}
//	func ApplySigninUser(ctx context.Context, cli AWSCLI, spec SigninUserSpec) (SigninUserResult, error)
//
// The user never gets access keys or a password from aiman: the operator sets
// the password and MFA in the console.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// suAWS is a fake AWSCLI holding the IAM state one account answers from.
type suAWS struct {
	t           *testing.T
	calls       [][]string
	account     string
	callerARN   string
	users       map[string]string // user name -> ARN
	attached    map[string][]string
	inline      map[string]map[string]string // user -> policy name -> document
	roles       map[string]string            // role name -> trust document JSON
	trustWrites int
}

func newSUAWS(t *testing.T) *suAWS {
	return &suAWS{
		t:         t,
		account:   "420259807815",
		callerARN: "arn:aws:iam::420259807815:user/lab-admin",
		users:     map[string]string{},
		attached:  map[string][]string{},
		inline:    map[string]map[string]string{},
		roles: map[string]string{
			"TemporaryDelegatedRole": `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":"arn:aws:iam::120345345908:user/lab-admin"},"Action":"sts:AssumeRole"}]}`,
		},
	}
}

// suOp returns "<service> <subcommand>", skipping global flags and values.
func suOp(args []string) string {
	var words []string
	for i := 0; i < len(args) && len(words) < 2; i++ {
		if strings.HasPrefix(args[i], "--") {
			i++
			continue
		}
		words = append(words, args[i])
	}
	return strings.Join(words, " ")
}

func suFlag(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func suJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func (s *suAWS) Run(_ context.Context, args ...string) ([]byte, error) {
	s.calls = append(s.calls, append([]string(nil), args...))
	out, err := s.handle(args)
	return []byte(out), err
}

func noSuchEntity(op, what string) error {
	return fmt.Errorf("aws iam %s: An error occurred (NoSuchEntity) when calling the %s operation: %s cannot be found.", op, op, what)
}

func (s *suAWS) handle(args []string) (string, error) {
	switch suOp(args) {
	case "sts get-caller-identity":
		return suJSON(map[string]string{"Account": s.account, "Arn": s.callerARN, "UserId": "AIDAEXAMPLE"})
	case "iam get-user":
		name := suFlag(args, "--user-name")
		arn, ok := s.users[name]
		if !ok {
			return "", noSuchEntity("GetUser", "The user with name "+name)
		}
		return suJSON(map[string]any{"User": map[string]string{"UserName": name, "Arn": arn, "UserId": "AIDAUSER"}})
	case "iam create-user":
		name := suFlag(args, "--user-name")
		if _, ok := s.users[name]; ok {
			return "", fmt.Errorf("An error occurred (EntityAlreadyExists) when calling the CreateUser operation: User with name %s already exists.", name)
		}
		arn := "arn:aws:iam::" + s.account + ":user/" + name
		s.users[name] = arn
		return suJSON(map[string]any{"User": map[string]string{"UserName": name, "Arn": arn, "UserId": "AIDAUSER"}})
	case "iam attach-user-policy":
		name := suFlag(args, "--user-name")
		if _, ok := s.users[name]; !ok {
			return "", noSuchEntity("AttachUserPolicy", "The user with name "+name)
		}
		arn := suFlag(args, "--policy-arn")
		if !slices.Contains(s.attached[name], arn) {
			s.attached[name] = append(s.attached[name], arn)
		}
		return "", nil
	case "iam list-attached-user-policies":
		name := suFlag(args, "--user-name")
		var list []map[string]string
		for _, arn := range s.attached[name] {
			list = append(list, map[string]string{"PolicyArn": arn, "PolicyName": arn[strings.LastIndex(arn, "/")+1:]})
		}
		return suJSON(map[string]any{"AttachedPolicies": list})
	case "iam put-user-policy":
		name := suFlag(args, "--user-name")
		if _, ok := s.users[name]; !ok {
			return "", noSuchEntity("PutUserPolicy", "The user with name "+name)
		}
		if s.inline[name] == nil {
			s.inline[name] = map[string]string{}
		}
		s.inline[name][suFlag(args, "--policy-name")] = suFlag(args, "--policy-document")
		return "", nil
	case "iam get-user-policy":
		name, pol := suFlag(args, "--user-name"), suFlag(args, "--policy-name")
		doc, ok := s.inline[name][pol]
		if !ok {
			return "", noSuchEntity("GetUserPolicy", "The user policy with name "+pol)
		}
		var v any
		_ = json.Unmarshal([]byte(doc), &v)
		return suJSON(map[string]any{"UserName": name, "PolicyName": pol, "PolicyDocument": v})
	case "iam list-user-policies":
		name := suFlag(args, "--user-name")
		var names []string
		for n := range s.inline[name] {
			names = append(names, n)
		}
		return suJSON(map[string]any{"PolicyNames": names})
	case "iam get-role":
		name := suFlag(args, "--role-name")
		doc, ok := s.roles[name]
		if !ok {
			return "", noSuchEntity("GetRole", "The role with name "+name)
		}
		var v any
		if err := json.Unmarshal([]byte(doc), &v); err != nil {
			return "", err
		}
		// The CLI prints the trust document decoded, as a JSON object.
		return suJSON(map[string]any{"Role": map[string]any{
			"RoleName": name, "Arn": "arn:aws:iam::" + s.account + ":role/" + name,
			"AssumeRolePolicyDocument": v,
		}})
	case "iam update-assume-role-policy":
		name := suFlag(args, "--role-name")
		if _, ok := s.roles[name]; !ok {
			return "", noSuchEntity("UpdateAssumeRolePolicy", "The role with name "+name)
		}
		doc := suFlag(args, "--policy-document")
		var v any
		if err := json.Unmarshal([]byte(doc), &v); err != nil {
			return "", fmt.Errorf("MalformedPolicyDocument: %v", err)
		}
		s.roles[name] = doc
		s.trustWrites++
		return "", nil
	}
	return "", errors.New("unexpected aws call: " + strings.Join(args, " "))
}

func (s *suAWS) ops() []string {
	out := make([]string, 0, len(s.calls))
	for _, c := range s.calls {
		out = append(out, suOp(c))
	}
	return out
}

func (s *suAWS) callsOf(name string) [][]string {
	var out [][]string
	for _, c := range s.calls {
		if suOp(c) == name {
			out = append(out, c)
		}
	}
	return out
}

func (s *suAWS) index(name string) int {
	return slices.Index(s.ops(), name)
}

// mutating is every IAM call that changes state; secrets are listed so a
// call to any of them fails loudly.
var suMutating = []string{
	"iam create-user", "iam attach-user-policy", "iam put-user-policy",
	"iam update-assume-role-policy", "iam create-access-key", "iam create-login-profile",
	"iam update-login-profile", "iam create-virtual-mfa-device", "iam enable-mfa-device",
	"iam create-role", "iam delete-user", "iam delete-role",
}

var suSecretOps = []string{
	"iam create-access-key", "iam create-login-profile", "iam update-login-profile",
	"iam create-virtual-mfa-device", "iam enable-mfa-device", "iam create-service-specific-credential",
}

func (s *suAWS) assertNoSecrets(res SigninUserResult) {
	s.t.Helper()
	for _, o := range s.ops() {
		if slices.Contains(suSecretOps, o) {
			s.t.Errorf("called %s: aiman must never create keys, passwords or MFA devices", o)
		}
	}
	text := fmt.Sprintf("%+v", res)
	for _, banned := range []string{"AKIA", "ASIA", "SecretAccessKey", "Password\":"} {
		if strings.Contains(text, banned) {
			s.t.Errorf("result carries %q: %s", banned, text)
		}
	}
}

// trustPrincipals collects the AWS and Service principals of every Allow
// statement whose action includes sts:AssumeRole.
func trustPrincipals(t *testing.T, doc string) (aws, service []string) {
	t.Helper()
	var d struct {
		Version   string `json:"Version"`
		Statement []struct {
			Effect    string          `json:"Effect"`
			Action    json.RawMessage `json:"Action"`
			Principal map[string]any  `json:"Principal"`
		} `json:"Statement"`
	}
	if err := json.Unmarshal([]byte(doc), &d); err != nil {
		t.Fatalf("trust document is not JSON: %v\n%s", err, doc)
	}
	if d.Version != "2012-10-17" {
		t.Errorf("trust Version = %q, want 2012-10-17", d.Version)
	}
	strs := func(v any) []string {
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
	for _, st := range d.Statement {
		var action any
		_ = json.Unmarshal(st.Action, &action)
		if st.Effect != "Allow" || !slices.Contains(strs(action), "sts:AssumeRole") {
			continue
		}
		aws = append(aws, strs(st.Principal["AWS"])...)
		service = append(service, strs(st.Principal["Service"])...)
	}
	return aws, service
}

func assertSigninPolicy(t *testing.T, doc, roleARN string) {
	t.Helper()
	var d struct {
		Statement []struct {
			Effect   string          `json:"Effect"`
			Action   json.RawMessage `json:"Action"`
			Resource json.RawMessage `json:"Resource"`
		} `json:"Statement"`
	}
	if err := json.Unmarshal([]byte(doc), &d); err != nil {
		t.Fatalf("user policy is not JSON: %v\n%s", err, doc)
	}
	// aws-grants P2 adds a second statement: read the session policies.
	if len(d.Statement) != 2 {
		t.Fatalf("user policy has %d statements, want assume-role and session policy read: %s", len(d.Statement), doc)
	}
	read := d.Statement[1]
	wantRead := `["iam:GetPolicy","iam:GetPolicyVersion"]`
	if read.Effect != "Allow" || string(read.Action) != wantRead ||
		!strings.HasSuffix(string(read.Resource), `:policy/aiman/aiman-session-*"`) {
		t.Errorf("second statement %+v, want the session policy read", read)
	}
	st := d.Statement[0]
	if st.Effect != "Allow" {
		t.Errorf("user policy effect %q", st.Effect)
	}
	var action, resource any
	_ = json.Unmarshal(st.Action, &action)
	_ = json.Unmarshal(st.Resource, &resource)
	okOne := func(v any, want string) bool {
		switch x := v.(type) {
		case string:
			return x == want
		case []any:
			return len(x) == 1 && x[0] == want
		}
		return false
	}
	if !okOne(action, "sts:AssumeRole") {
		t.Errorf("user policy action = %v, want only sts:AssumeRole", action)
	}
	if !okOne(resource, roleARN) {
		t.Errorf("user policy resource = %v, want only %s", resource, roleARN)
	}
	// The only wildcard is the session policy name in the read statement.
	if strings.Contains(string(st.Action)+string(st.Resource)+string(read.Action), "*") {
		t.Errorf("user policy holds a wildcard: %s", doc)
	}
}

func TestApplySigninUserCreatesUserAndExtendsTrust(t *testing.T) {
	fake := newSUAWS(t)
	res, err := ApplySigninUser(context.Background(), fake, SigninUserSpec{Profile: "dev-admin"})
	if err != nil {
		t.Fatalf("ApplySigninUser: %v\ncalls: %v", err, fake.ops())
	}

	const (
		user    = "arn:aws:iam::420259807815:user/aiman-signin"
		roleARN = "arn:aws:iam::420259807815:role/TemporaryDelegatedRole"
	)
	if DefaultSigninUserName != "aiman-signin" {
		t.Errorf("DefaultSigninUserName = %q", DefaultSigninUserName)
	}
	if SignInLocalDevelopmentPolicyARN != "arn:aws:iam::aws:policy/SignInLocalDevelopmentAccess" {
		t.Errorf("SignInLocalDevelopmentPolicyARN = %q", SignInLocalDevelopmentPolicyARN)
	}

	// Order: account first; the role is checked before anything changes; the
	// user exists before it is named as a principal.
	if fake.index("sts get-caller-identity") != 0 {
		t.Errorf("first call should be sts get-caller-identity: %v", fake.ops())
	}
	for _, need := range []string{"iam get-user", "iam create-user", "iam attach-user-policy", "iam put-user-policy", "iam get-role", "iam update-assume-role-policy"} {
		if fake.index(need) < 0 {
			t.Fatalf("missing %s in %v", need, fake.ops())
		}
	}
	if fake.index("iam get-role") > fake.index("iam create-user") {
		t.Errorf("get-role must come before create-user, so a missing role changes nothing: %v", fake.ops())
	}
	if fake.index("iam create-user") > fake.index("iam update-assume-role-policy") {
		t.Errorf("create-user must come before update-assume-role-policy: %v", fake.ops())
	}
	if fake.index("iam create-user") > fake.index("iam attach-user-policy") || fake.index("iam create-user") > fake.index("iam put-user-policy") {
		t.Errorf("policies attached before the user exists: %v", fake.ops())
	}
	if got := len(fake.callsOf("iam create-user")); got != 1 {
		t.Errorf("create-user ran %d times", got)
	}
	if c := fake.callsOf("iam create-user")[0]; suFlag(c, "--user-name") != "aiman-signin" {
		t.Errorf("create-user args %v", c)
	}

	attach := fake.callsOf("iam attach-user-policy")
	if len(attach) != 1 || suFlag(attach[0], "--policy-arn") != SignInLocalDevelopmentPolicyARN || suFlag(attach[0], "--user-name") != "aiman-signin" {
		t.Errorf("attach-user-policy calls %v", attach)
	}
	if got := fake.attached["aiman-signin"]; len(got) != 1 {
		t.Errorf("user has managed policies %v, want only SignInLocalDevelopmentAccess", got)
	}

	put := fake.callsOf("iam put-user-policy")
	if len(put) != 1 || suFlag(put[0], "--user-name") != "aiman-signin" || suFlag(put[0], "--policy-name") == "" {
		t.Fatalf("put-user-policy calls %v", put)
	}
	assertSigninPolicy(t, suFlag(put[0], "--policy-document"), roleARN)

	aws, _ := trustPrincipals(t, fake.roles["TemporaryDelegatedRole"])
	for _, want := range []string{"arn:aws:iam::120345345908:user/lab-admin", user} {
		if !slices.Contains(aws, want) {
			t.Errorf("trust principals %v lack %s", aws, want)
		}
	}
	if fake.trustWrites != 1 {
		t.Errorf("trust written %d times", fake.trustWrites)
	}

	if res.Account != "420259807815" || res.UserName != "aiman-signin" || res.UserARN != user || res.RoleARN != roleARN {
		t.Errorf("result identity = %+v", res)
	}
	if !res.CreatedUser || !res.TrustUpdated {
		t.Errorf("result flags = created %v trust %v, want both true", res.CreatedUser, res.TrustUpdated)
	}
	if res.ConsoleURL != "https://420259807815.signin.aws.amazon.com/console" {
		t.Errorf("ConsoleURL = %q", res.ConsoleURL)
	}
	assertManualSteps(t, res)
	fake.assertNoSecrets(res)
}

func assertManualSteps(t *testing.T, res SigninUserResult) {
	t.Helper()
	if len(res.ManualSteps) != 2 {
		t.Fatalf("ManualSteps = %q, want two (password, MFA)", res.ManualSteps)
	}
	if !strings.Contains(strings.ToLower(res.ManualSteps[0]), "password") {
		t.Errorf("first manual step %q should be the console password", res.ManualSteps[0])
	}
	if !strings.Contains(res.ManualSteps[1], "MFA") {
		t.Errorf("second manual step %q should be MFA", res.ManualSteps[1])
	}
	all := strings.Join(res.ManualSteps, "\n")
	if !strings.Contains(all, res.UserName) {
		t.Errorf("manual steps should name the user %q: %q", res.UserName, all)
	}
}

func TestApplySigninUserIsIdempotent(t *testing.T) {
	fake := newSUAWS(t)
	if _, err := ApplySigninUser(context.Background(), fake, SigninUserSpec{}); err != nil {
		t.Fatalf("first run: %v", err)
	}
	trust := fake.roles["TemporaryDelegatedRole"]
	fake.calls = nil
	fake.trustWrites = 0

	res, err := ApplySigninUser(context.Background(), fake, SigninUserSpec{})
	if err != nil {
		t.Fatalf("second run: %v\ncalls %v", err, fake.ops())
	}
	if n := len(fake.callsOf("iam create-user")); n != 0 {
		t.Errorf("rerun created the user again (%d calls)", n)
	}
	if n := len(fake.callsOf("iam update-assume-role-policy")); n != 0 {
		t.Errorf("rerun rewrote the trust with the principal already present (%d calls)", n)
	}
	if fake.roles["TemporaryDelegatedRole"] != trust {
		t.Errorf("trust changed on rerun:\n%s\n->\n%s", trust, fake.roles["TemporaryDelegatedRole"])
	}
	if res.CreatedUser || res.TrustUpdated {
		t.Errorf("rerun flags created %v trust %v, want false", res.CreatedUser, res.TrustUpdated)
	}
	if res.UserARN != "arn:aws:iam::420259807815:user/aiman-signin" {
		t.Errorf("rerun UserARN %q (read it from get-user)", res.UserARN)
	}
	if got := fake.attached["aiman-signin"]; len(got) != 1 {
		t.Errorf("managed policies after rerun %v", got)
	}
	aws, _ := trustPrincipals(t, fake.roles["TemporaryDelegatedRole"])
	n := 0
	for _, p := range aws {
		if p == res.UserARN {
			n++
		}
	}
	if n != 1 {
		t.Errorf("user ARN appears %d times in trust %v", n, aws)
	}
	assertManualSteps(t, res)
	fake.assertNoSecrets(res)
}

func TestApplySigninUserKeepsOtherTrustPrincipals(t *testing.T) {
	fake := newSUAWS(t)
	fake.account = "120345345908"
	fake.roles["TemporaryDelegatedRole"] = `{"Version":"2012-10-17","Statement":[` +
		`{"Effect":"Allow","Principal":{"AWS":["arn:aws:iam::120345345908:user/lab-admin","arn:aws:iam::120345345908:role/ci"]},"Action":"sts:AssumeRole"},` +
		`{"Effect":"Allow","Principal":{"Service":"ec2.amazonaws.com"},"Action":["sts:AssumeRole"]}]}`

	res, err := ApplySigninUser(context.Background(), fake, SigninUserSpec{Account: "120345345908"})
	if err != nil {
		t.Fatalf("ApplySigninUser: %v", err)
	}
	if n := len(fake.callsOf("sts get-caller-identity")); n != 0 {
		t.Errorf("Account was given; get-caller-identity ran %d times", n)
	}
	aws, service := trustPrincipals(t, fake.roles["TemporaryDelegatedRole"])
	for _, want := range []string{
		"arn:aws:iam::120345345908:user/lab-admin",
		"arn:aws:iam::120345345908:role/ci",
		"arn:aws:iam::120345345908:user/aiman-signin",
	} {
		if !slices.Contains(aws, want) {
			t.Errorf("trust AWS principals %v lack %s", aws, want)
		}
	}
	if !slices.Contains(service, "ec2.amazonaws.com") {
		t.Errorf("trust lost the ec2 service principal: %s", fake.roles["TemporaryDelegatedRole"])
	}
	if res.ConsoleURL != "https://120345345908.signin.aws.amazon.com/console" {
		t.Errorf("ConsoleURL = %q", res.ConsoleURL)
	}
	fake.assertNoSecrets(res)
}

func TestApplySigninUserCustomNames(t *testing.T) {
	fake := newSUAWS(t)
	fake.roles["OpsRole"] = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":"arn:aws:iam::420259807815:root"},"Action":"sts:AssumeRole"}]}`

	res, err := ApplySigninUser(context.Background(), fake, SigninUserSpec{Name: "ops-signin", RoleName: "OpsRole"})
	if err != nil {
		t.Fatalf("ApplySigninUser: %v", err)
	}
	if res.UserARN != "arn:aws:iam::420259807815:user/ops-signin" || res.RoleARN != "arn:aws:iam::420259807815:role/OpsRole" {
		t.Errorf("result = %+v", res)
	}
	put := fake.callsOf("iam put-user-policy")
	if len(put) != 1 {
		t.Fatalf("put-user-policy calls %v", put)
	}
	assertSigninPolicy(t, suFlag(put[0], "--policy-document"), "arn:aws:iam::420259807815:role/OpsRole")
	if fake.roles["TemporaryDelegatedRole"] != newSUAWS(t).roles["TemporaryDelegatedRole"] {
		t.Errorf("the default role was touched when RoleName names another")
	}
	aws, _ := trustPrincipals(t, fake.roles["OpsRole"])
	if !slices.Contains(aws, "arn:aws:iam::420259807815:root") || !slices.Contains(aws, res.UserARN) {
		t.Errorf("OpsRole trust %v", aws)
	}
}

func TestApplySigninUserDryRunChangesNothing(t *testing.T) {
	fake := newSUAWS(t)
	before := fake.roles["TemporaryDelegatedRole"]
	res, err := ApplySigninUser(context.Background(), fake, SigninUserSpec{DryRun: true})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	for _, o := range fake.ops() {
		if slices.Contains(suMutating, o) {
			t.Errorf("dry run called %s", o)
		}
	}
	if len(fake.users) != 0 || fake.roles["TemporaryDelegatedRole"] != before {
		t.Errorf("dry run changed state: users %v", fake.users)
	}
	if res.ConsoleURL != "https://420259807815.signin.aws.amazon.com/console" {
		t.Errorf("dry run ConsoleURL = %q", res.ConsoleURL)
	}
	if res.UserARN != "arn:aws:iam::420259807815:user/aiman-signin" {
		t.Errorf("dry run UserARN = %q (derive it from account and name)", res.UserARN)
	}
	assertManualSteps(t, res)
	fake.assertNoSecrets(res)
}

func TestApplySigninUserMissingRoleChangesNothing(t *testing.T) {
	fake := newSUAWS(t)
	delete(fake.roles, "TemporaryDelegatedRole")
	_, err := ApplySigninUser(context.Background(), fake, SigninUserSpec{})
	if err == nil {
		t.Fatal("a missing role must fail")
	}
	if !strings.Contains(err.Error(), "TemporaryDelegatedRole") {
		t.Errorf("error should name the role: %v", err)
	}
	for _, o := range fake.ops() {
		if slices.Contains(suMutating, o) {
			t.Errorf("called %s although the role is missing", o)
		}
	}
	if len(fake.users) != 0 {
		t.Errorf("user created although the role is missing: %v", fake.users)
	}
}
