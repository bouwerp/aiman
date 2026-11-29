# aws-signin-setup: set up the sign-in user from the phone

**Rev 2** · small · approved 2026-11-29 ("CloudShell script") · extends `docs/specs/aws-console-login.md` (v0.79.0)

> Green = new · amber = changed · red = risk

## Problem

| Account | `console_ready` | `aiman-signin` | Console sign-in |
|---|---|---|---|
| dev, prod, lab | ✅ | ❌ | needs the laptop command + console steps |

Bug in v0.79.0: identity accepts **any** IAM user (`internal/awsconsole/console.go:629`, `support.go:226`), so an admin can hold a 12h login on the host.

## Rejected first: admin login on the host

`aws logout` only deletes the cache; the refresh token and DPoP key are not revoked. A copy taken during setup keeps admin power up to 12h. ❌

## Proposed

```mermaid
flowchart LR
    classDef new fill:#d4f7d4
    classDef changed fill:#fde9b8
    Phone[📱 Host tab]:::changed -->|aws.setup_script| H[handlers_aws.go]:::changed
    TUI[💻 AWS page]:::changed -->|aws.setup_script| H
    H --> B[awsconsole.SetupScript<br/>bash, idempotent]:::new
    Phone -->|copy + open| CS[AWS CloudShell<br/>admin signed in, browser]
    CS -->|create user, policies, trust| IAM[(IAM)]
    E[console identity]:::changed -->|user/aiman-signin only<br/>login + resume| X[(host)]
```

## Flow

```mermaid
sequenceDiagram
    autonumber
    participant P as 📱/💻
    participant S as serve
    participant CS as CloudShell
    participant I as IAM console
    rect rgb(212,247,212)
    P->>S: aws.setup_script {profile}
    S-->>P: script · cloudshell_url · iam_url · user_name
    P->>P: copy script (phone clipboard / TUI OSC 52)
    P->>CS: open cloudshell_url (region of the delegation)
    CS->>CS: paste, run: checks account, create user, policies, trust merge (retry)
    CS-->>P: prints "aiman-signin ready" + iam_url
    P->>I: open iam_url: password + MFA
    P->>S: aws.status {check: true} → console_user {exists, password, mfa}
    end
```

## Script

| Step | Command | Idempotent |
|---|---|---|
| 1 | `aws sts get-caller-identity` = account, else exit 1 | ✅ |
| 2 | `iam get-role` (missing → exit 1, nothing changed) | ✅ |
| 3 | `iam get-user` ‖ `iam create-user` | ✅ |
| 4 | `attach-user-policy SignInLocalDevelopmentAccess` | ✅ |
| 5 | `put-user-policy aiman-assume-delegated-role` (AssumeRole on the role only) | ✅ |
| 6 | trust: `get-role` → `jq` add user ARN to the first Allow AssumeRole statement → `update-assume-role-policy`, 5 retries (IAM consistency) | ✅ |
| 7 | print `aiman-signin ready` and `iam_url` | ✅ |

`set -euo pipefail`, no secrets, no access keys, the same policy texts as `ApplySigninUser` (one Go source of truth).

## Readiness

```mermaid
stateDiagram-v2
    [*] --> unknown
    unknown --> missing: check, no user
    unknown --> partial: check, user without password or MFA
    unknown --> ready: check, user + password + MFA
    missing --> ready: script + IAM steps, then check
    partial --> ready: IAM steps, then check
```

| Field (`aws.status` row, only with `check: true`, cached 5 min, cleared by a sign-in) | Source (host profile) |
|---|---|
| `console_user: missing \| partial \| ready \| unknown` | `iam get-user`, `get-login-profile`, `list-mfa-devices` |

UI: **Set up** shows for `missing`/`partial`; **Console** sign-in shows unless `missing` (never hidden on `unknown`).

## Contract

| Item | Change | Gateway |
|---|---|---|
| `aws.setup_script {profile}` 🆕 | `{type: aws_setup_script, profile, user_name, script, cloudshell_url, iam_url}` · operator only | read (no secret, no change) |
| `aws.status` row | `+console_user` | read |
| console identity | `user/aiman-signin` (`console_user` name on the delegation overrides), at login and resume; resume drops and logs out others | n/a |
| codes | `aws_no_console` reused for no `account_id` | n/a |

## Decisions

| # | Decision | From |
|---|---|---|
| D1 | CloudShell script, admin credentials never on the host | review high · operator |
| D2 | Script built in Go from the same policy texts as `ApplySigninUser` | design |
| D3 | Identity tightened at login and resume; dropped sessions are logged out | review medium |
| D4 | Readiness tri-state, only under `check: true`; Console never hidden on unknown | review high |
| D5 | Trust update retried for IAM consistency | review medium |

## Breakdown

```mermaid
flowchart LR
    classDef m fill:#fde9b8
    classDef s fill:#d4f7d4
    P1[P1 serve · M]:::m --> P2[P2 TUI · S]:::s & P3[P3 phone · M]:::m
```

| Piece | Owns | Tier | Acceptance test |
|---|---|---|---|
| P1 | `internal/awsconsole/` (setup script, identity), `internal/server/handlers_aws*.go`, `internal/gateway/allowlist.go`, `api/openapi.yaml`, config `console_user` | smart | `internal/awsconsole/setup_script_acceptance_test.go`, `internal/server/aws_setup_acceptance_test.go` |
| P2 | `internal/ui/aws_console_login.go`, `aws_credentials.go` | worker | `internal/ui/aws_setup_acceptance_test.go` |
| P3 | aiman-phone AWS section, sheet, api, types | worker | `tests/unit/AwsSetupSheet.acceptance.test.tsx` |

## Explain it back

1. Why the admin never signs in on the host.
2. Why Console stays visible when readiness is unknown.
