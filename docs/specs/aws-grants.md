# aws-grants: operator-edited session policy grants

**Rev 3** · project · approved 2026-12-22 ("Approve"; rev 3 adds TUI and phone editing at the operator's request) · design `.aiman_design.md` (published as the `feat-client-aws-policy` design page)

The operator adds or removes IAM statements ("grants") in the session policy that a host's delegated credentials get. The grants and the region lock live in one customer managed policy per delegation. Clients edit it with the operator's own AWS credentials. Serve never edits it.

## 1. Session policy document (piece P1, `internal/infra/awsdelegation/grants.go`)

```go
const (
    SessionPolicyPath     = "/aiman/"
    SessionPolicyPrefix   = "aiman-session-"
    GrantSidPrefix        = "AimanGrant"
    MaxManagedPolicyBytes = 6144
)

// Grant is one Allow statement the operator added.
type Grant struct {
    Sid       string         `json:"Sid"`
    Effect    string         `json:"Effect"` // always "Allow"
    Action    []string       `json:"Action"`
    Resource  []string       `json:"Resource"`
    Condition map[string]any `json:"Condition,omitempty"`
}

func SessionPolicyName(profile string) string             // "aiman-session-" + profile, chars outside [A-Za-z0-9+=,.@_-] become "-", cut to 128
func SessionPolicyARN(accountID, profile string) string   // "arn:aws:iam::<account>:policy/aiman/<SessionPolicyName>"
func NewGrant(actions, resources []string, sid string) (Grant, error)
func BuildSessionPolicy(regions []string, grants []Grant) (string, error)
func ParseSessionPolicy(doc string) ([]Grant, error)
func SessionLockStatements(regions []string) ([]json.RawMessage, error)
func GrantDiff(before, after []Grant) string
```

- `NewGrant`: actions and resources trimmed, empty ones dropped, each list non-empty, else an error. An action is `service:Name` (wildcards allowed) or `*`. An empty `sid` derives `AimanGrant` + the first 8 hex of sha256 of the sorted actions and resources joined with `\n`. A given `sid` must match `^AimanGrant[A-Za-z0-9]{1,54}$`.
- `BuildSessionPolicy`: compact JSON (`json.Marshal`), `Version` `2012-10-17`. Statements in order: the lock statements of `regionPolicyDocument(regions)` unchanged, then the guard statement (below), then the grants in the given order. Errors: no regions, a grant whose `Effect` is not `Allow`, a Sid without the prefix, a duplicate Sid, or a result over `MaxManagedPolicyBytes` (the error names the size and the cap).
- Guard statement (Sid `AimanGuard`): `Deny` the actions `iam:CreatePolicy`, `iam:CreatePolicyVersion`, `iam:DeletePolicy`, `iam:DeletePolicyVersion`, `iam:SetDefaultPolicyVersion`, `iam:TagPolicy`, `iam:UntagPolicy` on `arn:aws:iam::*:policy/aiman/*`, so a session cannot rewrite its own session policy. The lock already lets a session create and assume a new role (`iam:CreateRole`, `iam:PassRole`), so the lock is not a hard boundary; the guard is defense in depth.
- `ParseSessionPolicy`: returns only statements whose Sid starts with `GrantSidPrefix`, in document order. `Action` and `Resource` may be a string or a list in the input. Invalid JSON is an error. A doc with no grants returns an empty, non-nil slice.
- `SessionLockStatements`: the lock plus the guard statement, each compact JSON, exactly as `BuildSessionPolicy` writes them. Clients (TUI, phone) get them through `aws.session_policy_spec` and never rebuild them.
- `GrantDiff`: one line per changed grant, sorted by Sid: `+ <Sid> Allow <actions comma-joined> on <resources comma-joined>`, `- …` for a removed one, and a removed then an added line for a changed one. Equal inputs give `""`.

### Store (`grants_store.go`)

```go
type SessionPolicyStore struct {
    CLI       AWSCLI
    AccountID string
}

func (s SessionPolicyStore) Read(ctx context.Context, profile string) (doc, version string, exists bool, err error)
func (s SessionPolicyStore) Write(ctx context.Context, profile, doc string) (version string, created bool, err error)
```

- `Read`: `iam get-policy --policy-arn <arn>`; `NoSuchEntity` in the error is `exists=false` with no error. Else `iam get-policy-version --policy-arn <arn> --version-id <DefaultVersionId>`, and `Document` is URL-decoded when it starts with `%`.
- `Write`: when the policy does not exist, `iam create-policy --policy-name <name> --path /aiman/ --policy-document <doc> --description "aiman session policy for <profile>"`, `created=true`, version `v1`. Else `iam list-policy-versions --policy-arn <arn>`; at 5 versions, `iam delete-policy-version` the oldest non-default (by `CreateDate`) first; then `iam create-policy-version --policy-arn <arn> --policy-document <doc> --set-as-default`, version from the answer.
- The document goes on argv as one value. It holds no secret.

### Config

`config.AWSDelegation.SessionPolicyARN` and `config.ServeAWSDelegation.SessionPolicyARN`, yaml `session_policy_arn,omitempty`. `MarshalServeConfig` copies it. Set: every AssumeRole mint passes only `--policy-arns <arn>` and no inline policy. Unset: today's inline `session_policy` or region policy.

## 2. Mint paths (P2)

`CredentialOptions.PolicyARNs []string`: non-empty adds `--policy-arns arn=<a>` per ARN and no `--policy`; the root fallback (GetSessionToken) refuses with an error naming the root notice. `awsconsole.AssumeRoleInput.PolicyARNs` the same, on every mint including the refresh loop. `aws.mint_spec` adds `policy_arns` and sends `policy` empty when set. `SigninAssumePolicy` adds `iam:GetPolicy`, `iam:GetPolicyVersion` on `arn:aws:iam::<account>:policy/aiman/aiman-session-*`. `aws.status` owner gains `sso`, written by the SSO login beside the phone put file.

## 3. Permission set reference (P5)

`awsdelegation.AttachSessionPolicyRef(ctx, cli, instanceARN, permissionSetARN, profile)`: `sso-admin attach-customer-managed-policy-reference-to-permission-set` with `Name=<SessionPolicyName>,Path=/aiman/` unless `list-customer-managed-policy-references-in-permission-set` lists it, then `provision-permission-set` only on that first attach. `permission-set-apply` keeps a ref it finds. Never a permissions boundary.

## 4. Serve RPCs (P4, P6)

- `aws.console_refresh {profile}` → `{"type":"aws_console_refresh", profile, expires_at}`: mint again now for a live console session. Operator only (`needs_operator`), destructive device method, `aiman rpc` allowlist, openapi.
- `aws.session_policy_spec {profile}` → `{"type":"aws_session_policy_spec", profile, policy_name, path, policy_arn, lock_statements, max_bytes, in_use, grants_version?, grants_count?}`. `policy_arn` needs the delegation's `account_id` (else `aws_no_console`); no regions is `invalid_params`. `in_use` is true when serve's effective ARN (below) equals `policy_arn`, from the config or adopted. Device read method.
- `aws.grants_changed {profile, version, statements, sha256}` → `{"type":"aws_grants_changed"}`: records the ledger row `aws.grants_changed` on `domain.AWSLoginLedger` and keeps the count and version for `aws.status` (`grants_count`, `grants_version`). Never the doc. It refuses where `aws.session_policy_spec` refuses (`aws_no_console`, `invalid_params`). Operator only; device write method. The client cannot pick the ARN, so it stays a write, not a destructive method.

### Serve adopts the policy

Serve's effective ARN for a delegation is the config `session_policy_arn` when set, else `SessionPolicyARN(account_id, profile)` once a grants record exists for the profile, else none. So `aws.grants_changed` switches serve's mints for that profile to the computed ARN with no laptop config step. Serve computes the ARN on each read (`awsState.delegation`); the grants record (`<credentials>.aiman-grants.json`) holds only `{version, statements}`, so a record a previous serve wrote adopts at once. `version` and `sha256` stay ledger data; serve never checks them. Removing every grant keeps the policy adopted: the doc still holds the lock.

The effective ARN drives `aws.mint_spec` (`policy_arns`, empty `policy`), `mint_ready`, and every console mint. The console engine asks serve for it on each mint (`awsconsole.Options.PolicyARNs`): the first mint, `aws.console_refresh`, the refresh loop and sessions `Resume` picks up after a restart. A config ARN still wins.

## 5. Clients (P3, P7, phone)

All three read the doc with `SessionPolicyStore.Read` (phone: the same IAM calls), show `GrantDiff`, ask for confirmation, write, call `aws.grants_changed`, then re-issue by owner: laptop (AssumeRole) mints with `--policy-arns` and pushes; root refuses; console calls `aws.console_refresh`; phone tells the operator to mint on the phone; sso pushes nothing; unknown prints the mint paths.

Laptop push rule. Every laptop mint and push (TUI `r`, bulk renew, the expiry renew, remotes sync, `ui.PushDelegationCredentials`) takes its policy from one helper (`withServePolicy`): the laptop `session_policy_arn` when set; else, for a delegation with a profile and an account id, serve's `aws.mint_spec` `policy_arns`. An unknown method (old serve) or a serve refusal (`invalid_params`, `aws_no_console`, `unavailable`) means no adopted ARN, and the mint keeps the inline policy. Any other failure (SSH, serve not running) refuses the push, so a laptop never mints without grants serve would apply.

The CLI still saves `session_policy_arn` on the laptop delegation on first use. It prints the "push the serve config" step only when `aws.session_policy_spec` read after `aws.grants_changed` has no `in_use` or a false one (an old serve).

- CLI `aiman aws grant show|add|remove|set|clear --remote R [--delegation P]`; refuses `needs_operator` when `AIMAN_ENV=1`. Credentials `--profile P`, or `--access-key-id ID` with the secret on stdin, put only in the aws child's environment. Default credentials: the delegation's `source_profile`. `add --action A --resource R [--sid S]` (repeatable) or `--statement-file F`; `remove --sid S`; `set --file F` (a list of statements or a policy document); `--yes`, `--dry-run`, `--json`, `--no-reissue`. A denial from `iam simulate-principal-policy` on the delegated role is a warning only.
- TUI: `g` on an AWS credentials row. Credentials: the delegation's `source_profile`, else a masked access key prompt held in memory for the call only.
- Phone: its own IAM key (aws-phone-mint D1). Its user needs `iam:GetPolicy*`, `iam:*PolicyVersion*`, `iam:CreatePolicy` on `policy/aiman/aiman-session-*`.

No secret value is ever printed, logged, stored in a ledger row or put on argv.
