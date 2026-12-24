package awsconsole

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
)

// SetupSpec selects the account, delegated role and sign-in user a CloudShell
// setup script works on.
type SetupSpec struct {
	Account  string // 12 digits, required
	Region   string // CloudShell region; empty: us-east-1
	RoleName string // empty: awsdelegation.DefaultDelegatedRoleName
	UserName string // empty: awsdelegation.DefaultSigninUserName
}

// Setup is what the operator needs to run the script and finish the user's
// password and MFA in the IAM console.
type Setup struct {
	Script        string // bash, set -euo pipefail, idempotent
	CloudShellURL string
	IAMURL        string
	UserName      string
}

var (
	setupAccountRe = regexp.MustCompile(`^[0-9]{12}$`)
	setupRegionRe  = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$`)
	// IAM's own name alphabet; it holds no shell metacharacter.
	setupNameRe = regexp.MustCompile(`^[A-Za-z0-9+=,.@_-]{1,64}$`)
)

const (
	setupDefaultRegion = "us-east-1"
	setupTrustTries    = 5
	setupTrustWait     = 4 // seconds between trust update attempts
)

// SetupScript builds the bash script the operator pastes into AWS CloudShell,
// where the browser holds their admin sign-in, so admin credentials never reach
// the host. It creates the sign-in IAM user, attaches the sign-in policy, lets
// the user assume the delegated role and adds the user to that role's trust.
// It needs only bash builtins, aws, jq and sleep, creates no access key, login
// profile or MFA device, and a rerun changes nothing already in place.
func SetupScript(spec SetupSpec) (Setup, error) {
	account := strings.TrimSpace(spec.Account)
	if !setupAccountRe.MatchString(account) {
		return Setup{}, fmt.Errorf("account must be 12 digits")
	}
	region := strings.TrimSpace(spec.Region)
	if region == "" {
		region = setupDefaultRegion
	}
	if !setupRegionRe.MatchString(region) {
		return Setup{}, fmt.Errorf("invalid region %q", region)
	}
	role := strings.TrimSpace(spec.RoleName)
	if role == "" {
		role = awsdelegation.DefaultDelegatedRoleName
	}
	user := strings.TrimSpace(spec.UserName)
	if user == "" {
		user = awsdelegation.DefaultSigninUserName
	}
	for _, n := range []string{role, user} {
		if !setupNameRe.MatchString(n) {
			return Setup{}, fmt.Errorf("invalid IAM name %q", n)
		}
	}

	iamURL := "https://console.aws.amazon.com/iam/home#/users/details/" + url.PathEscape(user) + "?section=security_credentials"
	// The policy text comes from the one Go source ApplySigninUser uses. The
	// role ARN (which may carry a path) is read from IAM at run time and put
	// in place of the marker; the account is known now, so the session policy
	// read statement carries it.
	pathless := "arn:aws:iam::" + account + ":role/" + role
	doc, err := awsdelegation.SigninAssumePolicy(pathless)
	if err != nil {
		return Setup{}, err
	}
	policy := strings.Replace(string(doc), `"`+pathless+`"`, `"`+roleARNMarker+`"`, 1)
	r := strings.NewReplacer(
		"@ACCOUNT@", account,
		"@ROLE@", role,
		"@USER@", user,
		"@POLICY_ARN@", awsdelegation.SignInLocalDevelopmentPolicyARN,
		"@POLICY_NAME@", awsdelegation.SigninAssumePolicyName,
		"@POLICY_DOC@", shellSingleQuote(policy),
		"@MARKER@", roleARNMarker,
		"@IAM_URL@", shellSingleQuote(iamURL),
		"@TRIES@", fmt.Sprint(setupTrustTries),
		"@WAIT@", fmt.Sprint(setupTrustWait),
	)
	return Setup{
		Script:        r.Replace(setupScriptTemplate),
		CloudShellURL: fmt.Sprintf("https://%s.console.aws.amazon.com/cloudshell/home?region=%s", region, region),
		IAMURL:        iamURL,
		UserName:      user,
	}, nil
}

// roleARNMarker stands for the delegated role's ARN inside the policy text.
const roleARNMarker = "__AIMAN_ROLE_ARN__"

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

const setupScriptTemplate = `#!/bin/bash
# Aiman: create the console sign-in IAM user. Paste into AWS CloudShell, signed
# in as an admin of the account. Creates no access key, password or MFA device.
set -euo pipefail

account=@ACCOUNT@
role=@ROLE@
user=@USER@

got=$(aws sts get-caller-identity --query Account --output text)
if [ "$got" != "$account" ]; then
  echo "This CloudShell is in account $got; sign in to account $account and run it again." >&2
  exit 1
fi

if ! role_json=$(aws iam get-role --role-name "$role" --output json 2>&1); then
  echo "Delegated role $role was not found in account $account; nothing was changed." >&2
  echo "$role_json" >&2
  exit 1
fi
role_arn=$(jq -r '.Role.Arn' <<<"$role_json")

if out=$(aws iam get-user --user-name "$user" --query User.Arn --output text 2>&1); then
  user_arn=$out
elif [[ $out == *NoSuchEntity* ]]; then
  user_arn=$(aws iam create-user --user-name "$user" --query User.Arn --output text)
else
  echo "$out" >&2
  exit 1
fi

aws iam attach-user-policy --user-name "$user" --policy-arn @POLICY_ARN@

policy=@POLICY_DOC@
policy=${policy//@MARKER@/$role_arn}
aws iam put-user-policy --user-name "$user" --policy-name @POLICY_NAME@ --policy-document "$policy"

trust=$(jq -c '.Role.AssumeRolePolicyDocument' <<<"$role_json")
if jq -e --arg arn "$user_arn" '
  def L: if type == "array" then . elif . == null then [] else [.] end;
  [(.Statement | L)[] | select(.Effect == "Allow" and ((.Action | L) | index("sts:AssumeRole")) != null and (.Principal | type) == "object") | (.Principal.AWS | L)[]] | index($arn) != null
' <<<"$trust" >/dev/null; then
  :
else
  new_trust=$(jq -c --arg arn "$user_arn" '
    def L: if type == "array" then . elif . == null then [] else [.] end;
    (.Statement | L) as $s
    | ($s | map(.Effect == "Allow" and ((.Action | L) | index("sts:AssumeRole")) != null and (.Principal | type) == "object" and .Principal.AWS != null) | index(true)) as $i
    | .Statement = (if $i == null
        then $s + [{Effect: "Allow", Action: "sts:AssumeRole", Principal: {AWS: $arn}}]
        else ($s | .[$i].Principal.AWS = ((.[$i].Principal.AWS | L) + [$arn])) end)
  ' <<<"$trust")
  done_trust=0
  for ((try = 1; try <= @TRIES@; try++)); do
    if aws iam update-assume-role-policy --role-name "$role" --policy-document "$new_trust"; then
      done_trust=1
      break
    fi
    echo "Trust update refused (attempt $try of @TRIES@); IAM may still be catching up." >&2
    if [ "$try" -lt @TRIES@ ]; then sleep @WAIT@; fi
  done
  if [ "$done_trust" != 1 ]; then
    echo "Could not add $user to the trust policy of $role; run the script again." >&2
    exit 1
  fi
fi

echo "@USER@ ready"
echo "Next: set a console password and register an MFA device for $user:"
echo @IAM_URL@
`
