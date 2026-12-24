package awsdelegation

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const (
	// DefaultSigninUserName is the IAM user console sign-in uses.
	DefaultSigninUserName = "aiman-signin"
	// SignInLocalDevelopmentPolicyARN is the AWS managed policy that lets a
	// user start a console sign-in session for local development.
	SignInLocalDevelopmentPolicyARN = "arn:aws:iam::aws:policy/SignInLocalDevelopmentAccess"

	// SigninAssumePolicyName is the inline policy that lets the sign-in user
	// assume the delegated role and nothing else.
	SigninAssumePolicyName = "aiman-assume-delegated-role"
)

// SigninAssumePolicy is the inline policy document of the sign-in user: it may
// assume the one delegated role and read the session policies of its account,
// which a mint names with --policy-arns. ApplySigninUser and the CloudShell
// setup script share it, so the two paths write the same text.
func SigninAssumePolicy(roleARN string) ([]byte, error) {
	statements := []map[string]any{{
		"Effect": "Allow", "Action": "sts:AssumeRole", "Resource": roleARN,
	}}
	if account := roleAccount(roleARN); account != "" {
		statements = append(statements, map[string]any{
			"Effect":   "Allow",
			"Action":   []string{"iam:GetPolicy", "iam:GetPolicyVersion"},
			"Resource": "arn:aws:iam::" + account + ":policy" + SessionPolicyPath + SessionPolicyPrefix + "*",
		})
	}
	return json.Marshal(map[string]any{
		"Version":   "2012-10-17",
		"Statement": statements,
	})
}

// roleAccount is the account id field of an IAM role ARN, or "".
func roleAccount(roleARN string) string {
	parts := strings.Split(strings.TrimSpace(roleARN), ":")
	if len(parts) < 6 || parts[2] != "iam" {
		return ""
	}
	return parts[4]
}

// SigninUserSpec selects the account, user and delegated role.
type SigninUserSpec struct {
	Profile  string // admin profile the AWSCLI runs under (informational here)
	Account  string // empty: sts get-caller-identity
	Name     string // empty: DefaultSigninUserName
	RoleName string // empty: DefaultDelegatedRoleName
	DryRun   bool   // read calls only
}

// SigninUserResult is what ApplySigninUser did and what the operator still
// has to do by hand.
type SigninUserResult struct {
	Account      string
	UserName     string
	UserARN      string
	RoleARN      string
	CreatedUser  bool
	TrustUpdated bool
	ConsoleURL   string
	ManualSteps  []string
}

// ApplySigninUser creates the sign-in IAM user, lets it assume the delegated
// role and adds it to that role's trust policy. It never creates access
// keys, a login profile or an MFA device: the operator sets those in the
// console. A rerun changes nothing that is already in place.
func ApplySigninUser(ctx context.Context, cli AWSCLI, spec SigninUserSpec) (SigninUserResult, error) {
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		name = DefaultSigninUserName
	}
	roleName := strings.TrimSpace(spec.RoleName)
	if roleName == "" {
		roleName = DefaultDelegatedRoleName
	}
	account := strings.TrimSpace(spec.Account)
	if account == "" {
		out, err := cli.Run(ctx, "sts", "get-caller-identity")
		if err != nil {
			return SigninUserResult{}, err
		}
		var id struct{ Account string }
		if err := json.Unmarshal(out, &id); err != nil || id.Account == "" {
			return SigninUserResult{}, fmt.Errorf("sts get-caller-identity: no account in the answer")
		}
		account = id.Account
	}

	res := SigninUserResult{
		Account:    account,
		UserName:   name,
		UserARN:    fmt.Sprintf("arn:aws:iam::%s:user/%s", account, name),
		RoleARN:    fmt.Sprintf("arn:aws:iam::%s:role/%s", account, roleName),
		ConsoleURL: fmt.Sprintf("https://%s.signin.aws.amazon.com/console", account),
		ManualSteps: []string{
			fmt.Sprintf("Set a console password for IAM user %s (IAM console, Security credentials, Console sign-in).", name),
			fmt.Sprintf("Register an MFA device for IAM user %s (Security credentials, Multi-factor authentication).", name),
		},
	}

	// The role comes first, so a missing one changes nothing.
	roleOut, err := cli.Run(ctx, "iam", "get-role", "--role-name", roleName)
	if err != nil {
		return res, fmt.Errorf("delegated role %s: %w", roleName, err)
	}
	var role struct {
		Role struct {
			Arn                      string
			AssumeRolePolicyDocument json.RawMessage
		}
	}
	if err := json.Unmarshal(roleOut, &role); err != nil {
		return res, fmt.Errorf("iam get-role %s: %w", roleName, err)
	}
	if role.Role.Arn != "" {
		res.RoleARN = role.Role.Arn
	}

	userOut, err := cli.Run(ctx, "iam", "get-user", "--user-name", name)
	exists := err == nil
	if err != nil && !strings.Contains(err.Error(), "NoSuchEntity") {
		return res, err
	}
	if exists {
		var u struct{ User struct{ Arn string } }
		if json.Unmarshal(userOut, &u) == nil && u.User.Arn != "" {
			res.UserARN = u.User.Arn
		}
	}

	trust, changed, err := trustWithPrincipal(role.Role.AssumeRolePolicyDocument, res.UserARN)
	if err != nil {
		return res, fmt.Errorf("role %s trust policy: %w", roleName, err)
	}
	if spec.DryRun {
		res.CreatedUser = !exists
		res.TrustUpdated = changed
		return res, nil
	}

	if !exists {
		out, err := cli.Run(ctx, "iam", "create-user", "--user-name", name)
		if err != nil {
			return res, err
		}
		var u struct{ User struct{ Arn string } }
		if json.Unmarshal(out, &u) == nil && u.User.Arn != "" {
			res.UserARN = u.User.Arn
			trust, changed, err = trustWithPrincipal(role.Role.AssumeRolePolicyDocument, res.UserARN)
			if err != nil {
				return res, err
			}
		}
		res.CreatedUser = true
	}

	attached := false
	if exists {
		out, err := cli.Run(ctx, "iam", "list-attached-user-policies", "--user-name", name)
		if err != nil {
			return res, err
		}
		var l struct{ AttachedPolicies []struct{ PolicyArn string } }
		if err := json.Unmarshal(out, &l); err != nil {
			return res, fmt.Errorf("iam list-attached-user-policies: %w", err)
		}
		attached = slices.ContainsFunc(l.AttachedPolicies, func(p struct{ PolicyArn string }) bool {
			return p.PolicyArn == SignInLocalDevelopmentPolicyARN
		})
	}
	if !attached {
		if _, err := cli.Run(ctx, "iam", "attach-user-policy", "--user-name", name, "--policy-arn", SignInLocalDevelopmentPolicyARN); err != nil {
			return res, err
		}
	}

	doc, err := SigninAssumePolicy(res.RoleARN)
	if err != nil {
		return res, err
	}
	if _, err := cli.Run(ctx, "iam", "put-user-policy", "--user-name", name,
		"--policy-name", SigninAssumePolicyName, "--policy-document", string(doc)); err != nil {
		return res, err
	}

	if changed {
		if _, err := cli.Run(ctx, "iam", "update-assume-role-policy", "--role-name", roleName, "--policy-document", string(trust)); err != nil {
			return res, err
		}
		res.TrustUpdated = true
	}
	return res, nil
}

// trustWithPrincipal returns the trust document with arn among the AWS
// principals of an Allow sts:AssumeRole statement, every other field kept.
// changed is false when arn is already there.
func trustWithPrincipal(raw json.RawMessage, arn string) (doc []byte, changed bool, err error) {
	var d map[string]any
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, false, err
	}
	stmts, err := trustStatements(d)
	if err != nil {
		return nil, false, err
	}
	target := -1
	for i, s := range stmts {
		st, ok := s.(map[string]any)
		if !ok {
			continue
		}
		p, _ := st["Principal"].(map[string]any)
		if st["Effect"] != "Allow" || !hasAction(st["Action"], "sts:AssumeRole") || p == nil {
			continue
		}
		aws, has := p["AWS"]
		if !has {
			continue
		}
		if slices.Contains(principalList(aws), arn) {
			out, err := json.Marshal(d)
			return out, false, err
		}
		if target < 0 {
			target = i
		}
	}
	if target >= 0 {
		p := stmts[target].(map[string]any)["Principal"].(map[string]any)
		p["AWS"] = append(principalList(p["AWS"]), arn)
	} else {
		stmts = append(stmts, map[string]any{
			"Effect": "Allow", "Action": "sts:AssumeRole",
			"Principal": map[string]any{"AWS": arn},
		})
		d["Statement"] = stmts
	}
	out, err := json.Marshal(d)
	return out, true, err
}

func trustStatements(d map[string]any) ([]any, error) {
	switch s := d["Statement"].(type) {
	case []any:
		return s, nil
	case map[string]any:
		d["Statement"] = []any{s}
		return d["Statement"].([]any), nil
	case nil:
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected Statement shape")
}

func hasAction(v any, want string) bool {
	return slices.Contains(principalList(v), want)
}

func principalList(v any) []string {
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
