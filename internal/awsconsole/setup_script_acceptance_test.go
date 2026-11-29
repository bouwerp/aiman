package awsconsole

// Acceptance test for P1 of docs/specs/aws-signin-setup.md: serve builds a
// bash script the operator pastes into AWS CloudShell, signed in as an admin
// in the browser, so admin credentials never reach the host (D1). The script
// creates the sign-in IAM user with the same policy texts as
// awsdelegation.ApplySigninUser (D2) and retries the trust update while IAM
// catches up (D5).
//
// API this test fixes:
//
//	type SetupSpec struct {
//		Account  string // 12 digits, required
//		Region   string // CloudShell region; empty: us-east-1
//		RoleName string // empty: awsdelegation.DefaultDelegatedRoleName
//		UserName string // empty: awsdelegation.DefaultSigninUserName
//	}
//	type Setup struct {
//		Script        string // bash, set -euo pipefail, idempotent
//		CloudShellURL string // https://<region>.console.aws.amazon.com/cloudshell/home?region=<region>
//		IAMURL        string // the IAM console page of the user's security credentials
//		UserName      string
//	}
//	func SetupScript(SetupSpec) (Setup, error) // invalid account, region, role or user name: error
//
// The script needs only bash builtins, aws, jq and sleep. It reads aws JSON
// output (a --query of a plain dotted path is also understood by the fake).
// It never creates access keys, a login profile or an MFA device.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
)

const (
	setupAccount = "420259807815"
	setupRegion  = "us-east-2"
	setupRole    = "TemporaryDelegatedRole"
	setupUser    = "aiman-signin"
	setupUserARN = "arn:aws:iam::420259807815:user/aiman-signin"
	setupRoleARN = "arn:aws:iam::420259807815:role/TemporaryDelegatedRole"
	// The role's trust before setup: the laptop's admin may assume it.
	setupTrust = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":"arn:aws:iam::120345345908:user/lab-admin"},"Action":"sts:AssumeRole"},{"Effect":"Allow","Principal":{"Service":"lambda.amazonaws.com"},"Action":"sts:AssumeRole"}]}`
)

func setupSpec() SetupSpec {
	return SetupSpec{Account: setupAccount, Region: setupRegion, RoleName: setupRole, UserName: setupUser}
}

func TestSetupScriptURLsAndDefaults(t *testing.T) {
	s, err := SetupScript(setupSpec())
	if err != nil {
		t.Fatalf("SetupScript: %v", err)
	}
	if want := "https://us-east-2.console.aws.amazon.com/cloudshell/home?region=us-east-2"; s.CloudShellURL != want {
		t.Errorf("CloudShellURL = %q, want %q", s.CloudShellURL, want)
	}
	for _, part := range []string{"https://", "console.aws.amazon.com/iam/home", "users/details/aiman-signin", "section=security_credentials"} {
		if !strings.Contains(s.IAMURL, part) {
			t.Errorf("IAMURL = %q, want it to contain %q", s.IAMURL, part)
		}
	}
	if s.UserName != setupUser {
		t.Errorf("UserName = %q, want %q", s.UserName, setupUser)
	}
	if !strings.Contains(s.Script, "set -euo pipefail") {
		t.Error("script lacks set -euo pipefail")
	}
	for _, v := range []string{setupAccount, setupRole, setupUser, awsdelegation.SignInLocalDevelopmentPolicyARN, "aiman-signin ready", s.IAMURL} {
		if !strings.Contains(s.Script, v) {
			t.Errorf("script does not mention %q", v)
		}
	}
	for _, bad := range []string{"create-access-key", "create-login-profile", "mfa-device", "AWS_SECRET_ACCESS_KEY"} {
		if strings.Contains(s.Script, bad) {
			t.Errorf("script mentions %q", bad)
		}
	}
	bashSyntax(t, s.Script)

	d, err := SetupScript(SetupSpec{Account: setupAccount, Region: setupRegion})
	if err != nil {
		t.Fatalf("SetupScript with defaults: %v", err)
	}
	if d.UserName != awsdelegation.DefaultSigninUserName {
		t.Errorf("default UserName = %q, want %q", d.UserName, awsdelegation.DefaultSigninUserName)
	}
	if !strings.Contains(d.Script, awsdelegation.DefaultDelegatedRoleName) {
		t.Errorf("default script does not name role %s", awsdelegation.DefaultDelegatedRoleName)
	}

	o, err := SetupScript(SetupSpec{Account: setupAccount, Region: setupRegion, UserName: "ops-signin"})
	if err != nil {
		t.Fatalf("SetupScript ops-signin: %v", err)
	}
	if o.UserName != "ops-signin" || !strings.Contains(o.IAMURL, "users/details/ops-signin") {
		t.Errorf("override = %q / %q, want user ops-signin", o.UserName, o.IAMURL)
	}
}

func TestSetupScriptRefusesBadInput(t *testing.T) {
	for name, spec := range map[string]SetupSpec{
		"empty account":     {Region: setupRegion},
		"short account":     {Account: "12345", Region: setupRegion},
		"letters account":   {Account: "42025980781x", Region: setupRegion},
		"injected account":  {Account: "420259807815;id", Region: setupRegion},
		"bad user":          {Account: setupAccount, Region: setupRegion, UserName: "bad name"},
		"quote user":        {Account: setupAccount, Region: setupRegion, UserName: "a'b"},
		"dollar user":       {Account: setupAccount, Region: setupRegion, UserName: "$(id)"},
		"long user":         {Account: setupAccount, Region: setupRegion, UserName: strings.Repeat("u", 65)},
		"bad role":          {Account: setupAccount, Region: setupRegion, RoleName: "role`id`"},
		"bad region":        {Account: setupAccount, Region: "us-east-2; id"},
		"region with slash": {Account: setupAccount, Region: "us-east-2/x"},
	} {
		t.Run(name, func(t *testing.T) {
			if s, err := SetupScript(spec); err == nil {
				t.Fatalf("SetupScript(%+v) = %q, want an error", spec, s.Script)
			}
		})
	}
}

// ---- running the script against a fake aws ----

func bashSyntax(t *testing.T, script string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "setup.sh")
	if err := os.WriteFile(p, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("bash", "-n", p).CombinedOutput(); err != nil {
		t.Fatalf("bash -n: %v\n%s", err, out)
	}
}

// iamFake is one account's IAM state behind a bash aws script.
type iamFake struct {
	t     *testing.T
	state string // state files and call records
	bin   string // PATH: aws, jq, sleep
}

// newIAMFake writes the fake. account is what sts get-caller-identity answers;
// role is the one role that exists ("" for none).
func newIAMFake(t *testing.T, account, role string) *iamFake {
	t.Helper()
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("jq not on PATH")
	}
	root := t.TempDir()
	f := &iamFake{t: t, state: filepath.Join(root, "state"), bin: filepath.Join(root, "bin")}
	for _, d := range []string{f.state, f.bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.put("account", account)
	f.put("n", "0")
	f.put("trust_fail", "0")
	if role != "" {
		f.put("role_name", role)
		f.put("trust.json", setupTrust)
	}
	if err := os.Symlink(jq, filepath.Join(f.bin, "jq")); err != nil {
		t.Fatal(err)
	}
	sleep := "#!/bin/bash\nprintf '%s\\n' \"$*\" >> " + shq(filepath.Join(f.state, "sleeps")) + "\n"
	if err := os.WriteFile(filepath.Join(f.bin, "sleep"), []byte(sleep), 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/bash\nS=" + shq(f.state) + "\n" + iamFakeBody
	if err := os.WriteFile(filepath.Join(f.bin, "aws"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

// iamFakeBody records argv as call.NNNN, then answers from the state files.
const iamFakeBody = `n=$(( $(<"$S/n") + 1 )); printf '%s' "$n" > "$S/n"
printf -v rec '%s/call.%04d' "$S" "$n"; printf '%s\n' "$@" > "$rec"
declare -A opt; op=""; args=("$@"); i=0
while [ "$i" -lt "${#args[@]}" ]; do
  a=${args[$i]}
  case "$a" in
  --no-cli-pager|--no-paginate|--debug|--no-verify-ssl|--no-sign-request|--no-cli-auto-prompt) ;;
  --*=*) k=${a#--}; opt[${k%%=*}]=${k#*=} ;;
  --*) opt[${a#--}]=${args[$((i+1))]}; i=$((i+1)) ;;
  *) op="$op $a" ;;
  esac
  i=$((i+1))
done
op=${op# }
err() { printf '\nAn error occurred (%s) when calling the %s operation: %s\n' "$1" "$2" "$3" >&2; exit 254; }
out() {
  if [ -n "${opt[query]:-}" ]; then
    if [ "${opt[output]:-}" = text ]; then jq -r ".${opt[query]}" <<<"$1"; else jq ".${opt[query]}" <<<"$1"; fi
  else printf '%s\n' "$1"; fi
}
doc() { local d=${opt[policy-document]:-}; case "$d" in file://*) d=$(<"${d#file://}");; esac; printf '%s' "$d"; }
acct=$(<"$S/account")
user=${opt[user-name]:-}
case "$op" in
"sts get-caller-identity")
  out "{\"UserId\":\"AIDAEXAMPLEADMIN\",\"Account\":\"$acct\",\"Arn\":\"arn:aws:iam::$acct:user/lab-admin\"}" ;;
"iam get-role")
  [ -f "$S/trust.json" ] && [ "${opt[role-name]:-}" = "$(<"$S/role_name")" ] || err NoSuchEntity GetRole "The role with name ${opt[role-name]:-} cannot be found."
  out "$(jq -c -n --arg n "${opt[role-name]}" --arg a "arn:aws:iam::$acct:role/${opt[role-name]}" --argjson d "$(<"$S/trust.json")" '{Role:{Path:"/",RoleName:$n,Arn:$a,AssumeRolePolicyDocument:$d}}')" ;;
"iam get-user")
  [ -f "$S/user.$user" ] || err NoSuchEntity GetUser "The user with name $user cannot be found."
  out "{\"User\":{\"Path\":\"/\",\"UserName\":\"$user\",\"Arn\":\"arn:aws:iam::$acct:user/$user\"}}" ;;
"iam create-user")
  [ -f "$S/user.$user" ] && err EntityAlreadyExists CreateUser "User with name $user already exists."
  : > "$S/user.$user"
  out "{\"User\":{\"Path\":\"/\",\"UserName\":\"$user\",\"Arn\":\"arn:aws:iam::$acct:user/$user\"}}" ;;
"iam attach-user-policy")
  [ -f "$S/user.$user" ] || err NoSuchEntity AttachUserPolicy "The user with name $user cannot be found."
  printf '%s\n' "${opt[policy-arn]}" >> "$S/attached.$user" ;;
"iam list-attached-user-policies")
  l=""; if [ -f "$S/attached.$user" ]; then while IFS= read -r p; do l="$l{\"PolicyName\":\"${p##*/}\",\"PolicyArn\":\"$p\"},"; done < "$S/attached.$user"; fi
  out "{\"AttachedPolicies\":[${l%,}]}" ;;
"iam put-user-policy")
  [ -f "$S/user.$user" ] || err NoSuchEntity PutUserPolicy "The user with name $user cannot be found."
  d=$(doc); jq -e . >/dev/null 2>&1 <<<"$d" || err MalformedPolicyDocument PutUserPolicy "Syntax errors in policy."
  printf '%s' "$d" > "$S/inline.$user.${opt[policy-name]}" ;;
"iam list-user-policies")
  l=""; for p in "$S"/inline."$user".*; do [ -f "$p" ] && l="$l\"${p##*/inline.$user.}\","; done
  out "{\"PolicyNames\":[${l%,}]}" ;;
"iam update-assume-role-policy")
  [ -f "$S/trust.json" ] || err NoSuchEntity UpdateAssumeRolePolicy "The role cannot be found."
  f=$(<"$S/trust_fail")
  if [ "$f" -gt 0 ]; then printf '%s' "$((f-1))" > "$S/trust_fail"; err MalformedPolicyDocument UpdateAssumeRolePolicy "Invalid principal in policy: \"AWS\":\"arn:aws:iam::$acct:user/aiman-signin\""; fi
  d=$(doc); jq -e . >/dev/null 2>&1 <<<"$d" || err MalformedPolicyDocument UpdateAssumeRolePolicy "Syntax errors in policy."
  printf '%s' "$d" > "$S/trust.json" ;;
*)
  printf 'fake aws: unexpected %s\n' "$op" >&2; exit 2 ;;
esac
`

func (f *iamFake) put(name, v string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.state, name), []byte(v), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *iamFake) read(name string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(f.state, name))
	if err != nil {
		return "", false
	}
	return string(b), true
}

// calls lists argv per call, in order.
func (f *iamFake) calls() [][]string {
	f.t.Helper()
	names, _ := filepath.Glob(filepath.Join(f.state, "call.*"))
	sort.Strings(names)
	var out [][]string
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil {
			f.t.Fatal(err)
		}
		out = append(out, strings.Split(strings.TrimRight(string(b), "\n"), "\n"))
	}
	return out
}

// callOp is "<service> <subcommand>" of one argv.
func callOp(argv []string) string {
	var words []string
	for i := 0; i < len(argv) && len(words) < 2; i++ {
		a := argv[i]
		if strings.HasPrefix(a, "--") {
			if !strings.Contains(a, "=") && !slices.Contains([]string{"--no-cli-pager", "--no-paginate", "--debug", "--no-cli-auto-prompt"}, a) {
				i++
			}
			continue
		}
		words = append(words, a)
	}
	return strings.Join(words, " ")
}

func (f *iamFake) ops() []string {
	var out []string
	for _, c := range f.calls() {
		out = append(out, callOp(c))
	}
	return out
}

func (f *iamFake) count(op string) int {
	n := 0
	for _, o := range f.ops() {
		if o == op {
			n++
		}
	}
	return n
}

var mutatingOps = []string{
	"iam create-user", "iam attach-user-policy", "iam put-user-policy", "iam update-assume-role-policy",
}

// assertNeverSecrets fails on any call that would mint a secret or touch MFA.
func (f *iamFake) assertNeverSecrets() {
	f.t.Helper()
	for _, op := range f.ops() {
		if strings.Contains(op, "access-key") || strings.Contains(op, "login-profile") || strings.Contains(op, "mfa") || strings.HasPrefix(op, "iam delete-") {
			f.t.Errorf("script ran aws %s", op)
		}
	}
}

// run executes the script with only the fake on PATH.
func (f *iamFake) run(script string) (stdout, stderr string, code int) {
	f.t.Helper()
	p := filepath.Join(f.t.TempDir(), "setup.sh")
	if err := os.WriteFile(p, []byte(script), 0o600); err != nil {
		f.t.Fatal(err)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		f.t.Skip("no bash")
	}
	cmd := exec.Command(bash, p) //nolint:gosec // test script
	cmd.Env = []string{"PATH=" + f.bin, "HOME=" + f.t.TempDir(), "LANG=C"}
	var o, e strings.Builder
	cmd.Stdout, cmd.Stderr = &o, &e
	err = cmd.Run()
	code = 0
	if err != nil {
		code = -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
	}
	return o.String(), e.String(), code
}

// applyAssumePolicy is the user policy document ApplySigninUser writes for the
// same account and role: the one source of truth the script must match.
func applyAssumePolicy(t *testing.T) any {
	t.Helper()
	cli := &recordCLI{}
	if _, err := awsdelegation.ApplySigninUser(context.Background(), cli, awsdelegation.SigninUserSpec{
		Account: setupAccount, Name: setupUser, RoleName: setupRole,
	}); err != nil {
		t.Fatalf("ApplySigninUser: %v", err)
	}
	if cli.userPolicy == "" {
		t.Fatal("ApplySigninUser wrote no user policy")
	}
	return mustJSON(t, cli.userPolicy)
}

type recordCLI struct{ userPolicy string }

func (c *recordCLI) Run(_ context.Context, args ...string) ([]byte, error) {
	switch callOp(args) {
	case "iam get-role":
		return []byte(`{"Role":{"Arn":"` + setupRoleARN + `","AssumeRolePolicyDocument":` + setupTrust + `}}`), nil
	case "iam get-user":
		return nil, fmt.Errorf("aws iam get-user: An error occurred (NoSuchEntity)")
	case "iam create-user":
		return []byte(`{"User":{"Arn":"` + setupUserARN + `"}}`), nil
	case "iam put-user-policy":
		c.userPolicy = argValue(args, "--policy-document")
	}
	return []byte(`{}`), nil
}

func mustJSON(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, s)
	}
	return v
}

// assumePrincipals returns the AWS principals of the first Allow sts:AssumeRole
// statement that has any, and the statements that are not it.
func assumePrincipals(t *testing.T, trust string) (principals []string, others []any) {
	t.Helper()
	var d struct{ Statement []map[string]any }
	if err := json.Unmarshal([]byte(trust), &d); err != nil {
		t.Fatalf("trust is not JSON: %v\n%s", err, trust)
	}
	found := false
	for _, st := range d.Statement {
		p, _ := st["Principal"].(map[string]any)
		if !found && st["Effect"] == "Allow" && fmt.Sprint(st["Action"]) == "sts:AssumeRole" && p != nil && p["AWS"] != nil {
			found = true
			switch v := p["AWS"].(type) {
			case string:
				principals = []string{v}
			case []any:
				for _, e := range v {
					principals = append(principals, fmt.Sprint(e))
				}
			}
			continue
		}
		others = append(others, st)
	}
	return principals, others
}

func TestSetupScriptRuns(t *testing.T) {
	setup, err := SetupScript(setupSpec())
	if err != nil {
		t.Fatalf("SetupScript: %v", err)
	}

	t.Run("wrong account", func(t *testing.T) {
		f := newIAMFake(t, "111122223333", setupRole)
		out, errOut, code := f.run(setup.Script)
		if code == 0 {
			t.Fatalf("exit 0 in the wrong account; stdout %q", out)
		}
		for _, op := range mutatingOps {
			if n := f.count(op); n != 0 {
				t.Errorf("aws %s ran %d times in the wrong account", op, n)
			}
		}
		if !strings.Contains(out+errOut, "111122223333") && !strings.Contains(out+errOut, setupAccount) {
			t.Errorf("the refusal names neither account: %q %q", out, errOut)
		}
		f.assertNeverSecrets()
	})

	t.Run("missing role", func(t *testing.T) {
		f := newIAMFake(t, setupAccount, "")
		out, errOut, code := f.run(setup.Script)
		if code == 0 {
			t.Fatalf("exit 0 without the role; stdout %q", out)
		}
		for _, op := range mutatingOps {
			if n := f.count(op); n != 0 {
				t.Errorf("aws %s ran %d times without the role", op, n)
			}
		}
		if !strings.Contains(out+errOut, setupRole) {
			t.Errorf("the refusal does not name the role: %q %q", out, errOut)
		}
		f.assertNeverSecrets()
	})

	t.Run("fresh then rerun", func(t *testing.T) {
		f := newIAMFake(t, setupAccount, setupRole)
		out, errOut, code := f.run(setup.Script)
		if code != 0 {
			t.Fatalf("exit %d; stdout %q stderr %q; calls %v", code, out, errOut, f.ops())
		}
		if !strings.Contains(out, "aiman-signin ready") || !strings.Contains(out, setup.IAMURL) {
			t.Errorf("stdout lacks the ready line or the IAM URL:\n%s", out)
		}
		if n := f.count("iam create-user"); n != 1 {
			t.Errorf("create-user ran %d times, want 1", n)
		}
		if _, ok := f.read("user." + setupUser); !ok {
			t.Fatal("user aiman-signin was not created")
		}
		attached, _ := f.read("attached." + setupUser)
		if !slices.Contains(strings.Fields(attached), awsdelegation.SignInLocalDevelopmentPolicyARN) {
			t.Errorf("attached policies %q lack %s", attached, awsdelegation.SignInLocalDevelopmentPolicyARN)
		}
		inline, ok := f.read("inline." + setupUser + ".aiman-assume-delegated-role")
		if !ok {
			t.Fatal("no inline policy aiman-assume-delegated-role")
		}
		if got, want := mustJSON(t, inline), applyAssumePolicy(t); !reflect.DeepEqual(got, want) {
			t.Errorf("inline policy = %s, want the one ApplySigninUser writes: %v", inline, want)
		}
		trust, _ := f.read("trust.json")
		principals, others := assumePrincipals(t, trust)
		if !slices.Contains(principals, "arn:aws:iam::120345345908:user/lab-admin") || !slices.Contains(principals, setupUserARN) {
			t.Errorf("trust principals = %v, want the old admin and %s", principals, setupUserARN)
		}
		_, wantOthers := assumePrincipals(t, setupTrust)
		if !reflect.DeepEqual(others, wantOthers) {
			t.Errorf("other trust statements = %v, want unchanged %v", others, wantOthers)
		}
		if n := f.count("iam update-assume-role-policy"); n != 1 {
			t.Errorf("update-assume-role-policy ran %d times, want 1", n)
		}
		f.assertNeverSecrets()

		before := len(f.calls())
		out, errOut, code = f.run(setup.Script)
		if code != 0 {
			t.Fatalf("rerun exit %d; stdout %q stderr %q", code, out, errOut)
		}
		if !strings.Contains(out, "aiman-signin ready") {
			t.Errorf("rerun stdout lacks the ready line:\n%s", out)
		}
		var rerun []string
		for _, c := range f.calls()[before:] {
			rerun = append(rerun, callOp(c))
		}
		for _, op := range []string{"iam create-user", "iam update-assume-role-policy"} {
			if slices.Contains(rerun, op) {
				t.Errorf("rerun ran aws %s (calls %v)", op, rerun)
			}
		}
		trust2, _ := f.read("trust.json")
		p2, _ := assumePrincipals(t, trust2)
		n := 0
		for _, p := range p2 {
			if p == setupUserARN {
				n++
			}
		}
		if n != 1 {
			t.Errorf("trust lists %s %d times after a rerun", setupUserARN, n)
		}
		f.assertNeverSecrets()
	})

	t.Run("trust update retried", func(t *testing.T) {
		f := newIAMFake(t, setupAccount, setupRole)
		f.put("trust_fail", "2")
		out, errOut, code := f.run(setup.Script)
		if code != 0 {
			t.Fatalf("exit %d after two refused trust updates; stdout %q stderr %q", code, out, errOut)
		}
		if n := f.count("iam update-assume-role-policy"); n != 3 {
			t.Errorf("update-assume-role-policy ran %d times, want 3", n)
		}
		trust, _ := f.read("trust.json")
		if p, _ := assumePrincipals(t, trust); !slices.Contains(p, setupUserARN) {
			t.Errorf("trust principals = %v, want %s", p, setupUserARN)
		}
		if s, _ := f.read("sleeps"); strings.TrimSpace(s) == "" {
			t.Error("the script retried without sleeping")
		}
		if !strings.Contains(out, "aiman-signin ready") {
			t.Errorf("stdout lacks the ready line:\n%s", out)
		}
	})

	t.Run("trust update gives up", func(t *testing.T) {
		f := newIAMFake(t, setupAccount, setupRole)
		f.put("trust_fail", "100")
		out, _, code := f.run(setup.Script)
		if code == 0 {
			t.Fatalf("exit 0 though the trust update never succeeded; stdout %q", out)
		}
		if strings.Contains(out, "aiman-signin ready") {
			t.Error("printed ready though the trust update failed")
		}
		if n := f.count("iam update-assume-role-policy"); n < 2 || n > 6 {
			t.Errorf("update-assume-role-policy ran %d times, want a bounded retry (2-6)", n)
		}
	})
}
