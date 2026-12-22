package awsdelegation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// SessionCredentials matches the fields returned by `aws sts get-session-token` or `assume-role`.
type SessionCredentials struct {
	AccessKeyID     string `json:"AccessKeyId"`
	SecretAccessKey string `json:"SecretAccessKey"`
	SessionToken    string `json:"SessionToken"`
	// Expiration is when STS says these tokens stop working. It is recorded in the
	// remote credentials file (see ExpiryKey) so the credentials manager can show a
	// time-to-expiry without minting anything.
	Expiration time.Time `json:"Expiration"`
	// RootSession is set when the source profile is the account root. Root cannot
	// call sts:AssumeRole, so these credentials come from sts:GetSessionToken and
	// are not the delegated role.
	RootSession bool `json:"-"`
}

// RootSessionNotice is shown after a refresh that had to skip AssumeRole.
const RootSessionNotice = "account root session (1h max): root cannot assume a role, so the delegated role and its region lock were not applied"

// rootSessionMaxDuration is the longest sts:GetSessionToken AWS allows for the account root.
const rootSessionMaxDuration = 3600

// runAWS executes the AWS CLI. Tests replace it.
var runAWS = func(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "aws", args...) // #nosec G204
	return cmd.CombinedOutput()
}

type getSessionTokenOutput struct {
	Credentials SessionCredentials `json:"Credentials"`
}

// DefaultDurationSeconds is the credential lifetime used when no duration is configured (12 hours).
const DefaultDurationSeconds = 43200

// CredentialOptions carries optional restrictions for temporary credential minting.
// When RoleARN or SessionPolicy are set, assume-role is used.
// DurationSeconds alone (without RoleARN/SessionPolicy) passes --duration-seconds to get-session-token.
type CredentialOptions struct {
	// SessionPolicy is an inline JSON IAM policy that further restricts the
	// temporary credentials. Requires RoleARN — get-session-token does not
	// support inline session policies. Passed as --policy to sts assume-role.
	SessionPolicy string
	// DurationSeconds is the credential lifetime (900–43200). 0 uses DefaultDurationSeconds (43200).
	DurationSeconds int
	// RoleARN, when set, causes assume-role to be used instead of get-session-token.
	// Required when SessionPolicy is set.
	RoleARN string
	// SessionName is the role session name for assume-role (defaults to "aiman" when empty).
	SessionName string
	// PolicyARNs are managed session policies, passed as --policy-arns
	// arn=<a>. Non-empty means assume-role runs with no --policy, and the
	// root fallback refuses: GetSessionToken cannot carry a managed policy.
	PolicyARNs []string
}

// GetTemporaryCredentials obtains temporary AWS credentials locally.
//
// Decision table:
//   - RoleARN set OR SessionPolicy set → `aws sts assume-role` (role must exist and trust caller).
//     SessionPolicy alone without a RoleARN is rejected with an actionable error.
//   - Otherwise → `aws sts get-session-token`.
//
// DurationSeconds defaults to DefaultDurationSeconds (43200 = 12 h) when not set.
func GetTemporaryCredentials(ctx context.Context, profile string, opts ...CredentialOptions) (*SessionCredentials, error) {
	var o CredentialOptions
	if len(opts) > 0 {
		o = opts[0]
	}

	// assume-role is needed only when we are switching identity (RoleARN) or
	// further restricting permissions via an inline session policy.
	// DurationSeconds alone can be passed directly to get-session-token.
	useAssumeRole := strings.TrimSpace(o.RoleARN) != "" || strings.TrimSpace(o.SessionPolicy) != "" || len(o.PolicyARNs) > 0

	if useAssumeRole {
		roleARN := strings.TrimSpace(o.RoleARN)
		if roleARN == "" {
			return nil, errors.New(
				"session_policy requires a role_arn / account_id so that assume-role can be used " +
					"(get-session-token does not support inline policies); " +
					"set account_id in the AWS delegation config or remove the regions / session_policy restriction")
		}
		sessionName := strings.TrimSpace(o.SessionName)
		if sessionName == "" {
			sessionName = "aiman"
		}
		// Apply DefaultDurationSeconds when no explicit duration is configured.
		// If the role's MaxSessionDuration is shorter, AWS returns a ValidationError —
		// in that case we retry without the flag so the role's own maximum is used.
		dur := o.DurationSeconds
		if dur <= 0 {
			dur = DefaultDurationSeconds
		}
		policy := sessionPolicyArgs(o.SessionPolicy, o.PolicyARNs)
		creds, err := getAssumeRoleCreds(ctx, roleARN, sessionName, profile, policy, dur)
		if err != nil && strings.Contains(err.Error(), "MaxSessionDuration") && o.DurationSeconds <= 0 {
			// Role's MaxSessionDuration is less than our default; fall back to the role's own max.
			creds, err = getAssumeRoleCreds(ctx, roleARN, sessionName, profile, policy, 0)
		}
		if err != nil && assumeRoleDeniedByRoot(err) && len(o.PolicyARNs) > 0 {
			// An unrestricted root session would bypass the managed session policy.
			return nil, fmt.Errorf("%s; refusing to mint without the session policy %s: %w",
				RootSessionNotice, strings.Join(o.PolicyARNs, ", "), err)
		}
		if err != nil && assumeRoleDeniedByRoot(err) {
			// Root can mint its own session token. It cannot assume a role, and
			// GetSessionToken does not accept a session policy, so the region lock
			// is not applied. Root's maximum duration is one hour.
			creds, ferr := getSessionTokenCreds(ctx, profile, rootSessionDuration(o.DurationSeconds))
			if ferr != nil {
				return nil, fmt.Errorf("root cannot assume %s, and get-session-token failed: %w", roleARN, ferr)
			}
			creds.RootSession = true
			return creds, nil
		}
		return creds, err
	}

	dur := o.DurationSeconds
	if dur <= 0 {
		dur = DefaultDurationSeconds
	}
	return getSessionTokenCreds(ctx, profile, dur)
}

func assumeRoleDeniedByRoot(err error) bool {
	return err != nil && strings.Contains(err.Error(), "may not be assumed by root")
}

func rootSessionDuration(requested int) int {
	if requested <= 0 || requested > rootSessionMaxDuration {
		return rootSessionMaxDuration
	}
	return requested
}

func getSessionTokenCreds(ctx context.Context, profile string, dur int) (*SessionCredentials, error) {
	p := strings.TrimSpace(profile)
	args := []string{"sts", "get-session-token", "--output", "json"}
	if p != "" {
		args = append(args, "--profile", p)
	}
	if dur > 0 {
		args = append(args, "--duration-seconds", fmt.Sprintf("%d", dur))
	}

	out, err := runAWS(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("aws sts get-session-token: %w — %s", err, strings.TrimSpace(string(out)))
	}

	var tok getSessionTokenOutput
	if err := json.Unmarshal(out, &tok); err != nil {
		return nil, fmt.Errorf("parse aws JSON: %w", err)
	}
	return &tok.Credentials, nil
}

// GetAssumeRoleCredentials runs `aws sts assume-role` locally to obtain temporary tokens for a specific role.
func GetAssumeRoleCredentials(ctx context.Context, roleARN, sessionName, profile string) (*SessionCredentials, error) {
	return getAssumeRoleCreds(ctx, roleARN, sessionName, profile, nil, 0)
}

// sessionPolicyArgs is the assume-role restriction: --policy-arns for managed
// policies when any are named, else --policy for an inline one.
func sessionPolicyArgs(inline string, arns []string) []string {
	if len(arns) > 0 {
		args := []string{"--policy-arns"}
		for _, a := range arns {
			args = append(args, "arn="+a)
		}
		return args
	}
	if sp := strings.TrimSpace(inline); sp != "" {
		return []string{"--policy", sp}
	}
	return nil
}

// getAssumeRoleCreds is the shared implementation for assume-role calls.
// policyArgs comes from sessionPolicyArgs.
func getAssumeRoleCreds(ctx context.Context, roleARN, sessionName, profile string, policyArgs []string, durationSeconds int) (*SessionCredentials, error) {
	args := []string{"sts", "assume-role",
		"--role-arn", roleARN,
		"--role-session-name", sessionName,
		"--output", "json",
	}
	if p := strings.TrimSpace(profile); p != "" {
		args = append(args, "--profile", p)
	}
	args = append(args, policyArgs...)
	args = append(args, regionalSTSArgs(roleARN)...)
	if durationSeconds > 0 {
		args = append(args, "--duration-seconds", fmt.Sprintf("%d", durationSeconds))
	}

	out, err := runAWS(ctx, args...)
	if err != nil {
		errMsg := strings.TrimSpace(string(out))
		if strings.Contains(errMsg, "AccessDenied") || strings.Contains(errMsg, "is not authorized") {
			return nil, explainAssumeRoleFailure(profile, roleARN, errMsg)
		}
		return nil, fmt.Errorf("aws sts assume-role: %w — %s", err, errMsg)
	}

	var o getSessionTokenOutput
	if err := json.Unmarshal(out, &o); err != nil {
		return nil, fmt.Errorf("parse aws JSON: %w", err)
	}
	return &o.Credentials, nil
}

// explainAssumeRoleFailure turns an STS AccessDenied into the next step that can
// actually succeed. Root credentials are rejected by AWS before the role's trust
// policy is evaluated, so the trust-policy hint would send the user the wrong way.
func explainAssumeRoleFailure(profile, roleARN, errMsg string) error {
	if strings.Contains(errMsg, "may not be assumed by root") {
		src := strings.TrimSpace(profile)
		if src == "" {
			src = "the default credential chain"
		} else {
			src = fmt.Sprintf("profile %q", src)
		}
		return fmt.Errorf(
			"aws sts assume-role: %s authenticates as the AWS account root, and root cannot call sts:AssumeRole (role %s). "+
				"Put an IAM user or IAM Identity Center profile in source_profile. "+
				"A trust policy cannot grant this to root. Original error: %s",
			src, roleARN, errMsg)
	}
	return fmt.Errorf(
		"aws sts assume-role: AccessDenied for role %s.\n"+
			"The role must exist in the AWS account and its trust policy must allow your IAM principal.\n"+
			"Either create the role with a trust policy granting your user sts:AssumeRole, "+
			"or set a different role_name in the AWS delegation config.\n"+
			"Original error: %s", roleARN, errMsg)
}

// FormatCredentialsSection returns the [profile] or [default] section for ~/.aws/credentials.
func FormatCredentialsSection(profileName string, creds *SessionCredentials) string {
	if creds == nil {
		return ""
	}
	name := strings.TrimSpace(profileName)
	if name == "" {
		name = "default"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "[%s]\n", name)
	fmt.Fprintf(&b, "aws_access_key_id = %s\n", creds.AccessKeyID)
	fmt.Fprintf(&b, "aws_secret_access_key = %s\n", creds.SecretAccessKey)
	fmt.Fprintf(&b, "aws_session_token = %s\n", creds.SessionToken)
	if !creds.Expiration.IsZero() {
		fmt.Fprintf(&b, "%s = %s\n", ExpiryKey, creds.Expiration.UTC().Format(time.RFC3339))
	}
	return b.String()
}

// regionalSTSRegion is the STS endpoint region for roles in the aws partition.
const regionalSTSRegion = "us-east-1"

// regionalSTSArgs sends assume-role to a regional STS endpoint. The global
// endpoint issues version 1 tokens unless the account opts in to version 2, and
// opt-in regions (af-south-1, ap-east-1, ...) refuse version 1 tokens with
// UnrecognizedClientException. Regional endpoints always issue version 2 tokens.
// Roles in another partition keep the CLI's own endpoint choice.
func regionalSTSArgs(roleARN string) []string {
	if !strings.HasPrefix(strings.TrimSpace(roleARN), "arn:aws:") {
		return nil
	}
	return []string{"--region", regionalSTSRegion, "--endpoint-url", "https://sts." + regionalSTSRegion + ".amazonaws.com"}
}
