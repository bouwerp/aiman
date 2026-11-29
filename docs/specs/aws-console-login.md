# aws-console-login: AWS sign-in with console credentials

**Rev 5** · project · built · extends `docs/specs/phone-aws-login.md`, PR #229

> Green = new · amber = changed · red = risk

## Problem

| Account | Identity Center | SSO sign-in today |
|---|---|---|
| lab 120345345908 | org instance, us-east-2 | ✅ works (permission set made 2026-11-28) |
| dev 420259807815 | **account instance** (no permission sets) | ❌ impossible |
| any account outside an org with IC | none | ❌ |

`aws login --remote` (CLI ≥ 2.32.0) signs in with **console credentials** in any account: browser on another device, code pasted back.

## Today vs proposed

```mermaid
flowchart LR
    classDef new fill:#d4f7d4
    classDef changed fill:#fde9b8
    subgraph Clients
      Phone[📱 Phone sheet]:::changed
      TUI[💻 TUI L key]:::changed
      Laptop[💻 laptop r]
    end
    subgraph serve [serve on host]
      H[handlers_aws.go]:::changed
      SSO[awslogin<br/>device flow]
      CON[awsconsole<br/>aws login --remote]:::new
      REF[refresher]:::new
      CLI[awscli installer]:::new
    end
    Phone --> GW[gateway]:::changed --> H
    TUI --> H
    H -->|method sso| SSO
    H -->|method console| CON --> REF
    CLI -.aws ≥ 2.32.-> CON
    SSO -->|permission-set creds 12h| F[(host ~/.aws/credentials<br/>profile dev)]
    REF -->|TemporaryDelegatedRole + region lock, 1h| F
    Laptop -->|ssh push| F
```

## Login flow

```mermaid
sequenceDiagram
    autonumber
    participant P as 📱/💻 client
    participant S as serve
    participant C as aws login --remote (pty)
    participant B as browser
    participant A as AWS
    rect rgb(212,247,212)
    P->>S: aws.login_start {profile, method: console}
    S->>C: spawn (clean env, 512 cols)
    C-->>S: https://…signin.aws.amazon.com/v1/authorize?…
    S-->>P: verification_uri · awaiting_code
    P->>B: open URL
    B->>A: sign in as aiman-signin + MFA
    A-->>B: code (base64 state+code)
    P->>S: aws.login_code {login_id, code}
    S->>C: code ⏎ (+ answer y/n prompts)
    C-->>S: exit 0 · cache in ~/.aiman/aws-login-cache
    S->>A: get-caller-identity → IAM user in this account?
    S->>A: assume-role TemporaryDelegatedRole + region policy (≤ 1h)
    S->>S: write profile · done
    end
```

## States

```mermaid
stateDiagram-v2
    [*] --> pending: login_start
    pending --> awaiting_code: URL parsed
    pending --> failed: CLI error / no URL
    awaiting_code --> verifying: login_code
    awaiting_code --> expired: 10 min
    verifying --> minting: IAM user in account
    verifying --> failed: root / role / wrong account → logout
    minting --> done: profile written
    minting --> failed: assume-role refused
    done --> [*]
```

## Session after sign-in

```mermaid
gantt
    title One console session (max 12h)
    dateFormat HH:mm
    axisFormat %H:%M
    section Login cache (CLI)
    login session      :active, 08:00, 12h
    section Host profile (serve)
    mint 1             :08:00, 1h
    mint 2             :08:50, 1h
    mint 3             :09:40, 1h
    …                  :10:30, 9h30m
```

| Event | Refresher | Host profile |
|---|---|---|
| 10 min before expiry | mint | renewed |
| mint fails / login ends | stop · `aws.console_ended` | expires by itself |
| laptop `r` push | stop (`replaced`) | laptop's creds |
| `aws.logout` | stop · `aws logout` | expires by itself |
| serve restart | resume if cache live | unchanged |

## Trust boundary

```mermaid
flowchart TB
    classDef new fill:#d4f7d4
    classDef risk fill:#f9d0d0
    U[aiman-signin IAM user<br/>SignInLocalDevelopmentAccess<br/>+ AssumeRole on one role]:::new
    Cache[(login cache · host · ≤ 12h)]:::risk
    R[TemporaryDelegatedRole<br/>trust += aiman-signin]:::new
    P[host profile · region-locked]
    Agents[agents · same uid]
    U --> Cache -->|assume-role| R --> P
    Agents --> P
    Agents -.can read.-> Cache
```

Residual: agents can read the cache, but its user can only assume the region-locked role.

## Contract

| Method | Change | Gateway |
|---|---|---|
| `aws.login_start` | `+method: sso\|console` · console returns `verification_uri` | destructive |
| `aws.login_code` 🆕 | `{login_id, code}` · never logged | destructive |
| `aws.logout` 🆕 | `{profile}` | destructive |
| `aws.login_status` | `+method` · states `awaiting_code`, `verifying` | read |
| `aws.status` | `+console_ready` · `+console_session_ends_at` · `+cli {version, path, state}` | read |

Codes `aws_no_console` · `aws_cli_old` · `aws_console_identity`. Ledger `+method`, `aws.console_minted`, `aws.console_ended` (no code, URL, ARN). Agents → `needs_operator`.

## Setup

```mermaid
flowchart LR
    classDef new fill:#d4f7d4
    A["💻 aiman aws signin-user-apply"]:::new --> B[IAM user aiman-signin<br/>no keys]
    A --> C[role trust += user]
    D["🌐 console: password + MFA"] --> B
    E["serve: AWS CLI → ~/.local/aws-cli<br/>pinned zip, PGP-checked, no sudo"]:::new
    B & C & E --> F["📱 Sign in → Console"]
```

## Decisions

| # | Decision | From |
|---|---|---|
| D1 | CLI driven as a state machine, pinned to a real transcript | consult high |
| D2 | Only an IAM user in the account; cache in `~/.aiman/aws-login-cache` | consult high · operator |
| D3 | Own mint: assume-role only, ≤ 1h, chaining retry, refuse root | consult high |
| D4 | `login_code` / `logout`: destructive, operator only, code never logged | consult high |
| D5 | One owner per profile: console blocks SSO; `r` push stops refresher | consult medium |
| D6 | Contract before engine, TUI, phone | consult medium |
| D7 | UI names the needed permission | consult low |
| D8 | Serve installs the AWS CLI | operator |
| D9 | Laptop command creates the user; password + MFA in console | operator |

Rejected: Go OAuth flow (API undocumented) · `source_profile` host profile (no region lock).

## Breakdown

```mermaid
flowchart LR
    classDef s fill:#d4f7d4
    classDef m fill:#fde9b8
    classDef l fill:#f9d0d0
    P0[P0 CLI install · M]:::m
    P1a[P1a contract · S]:::s
    P5[P5 signin-user-apply · M]:::m
    P1b[P1b engine + RPCs · L]:::l
    P2[P2 TUI · M]:::m
    P3[P3 phone · M]:::m
    P4[P4 docs · S]:::s
    P0 --> P1b
    P1a --> P1b & P2 & P3
    P1b & P2 & P3 & P5 --> P4
```

| Piece | Owns | Tier | Acceptance test |
|---|---|---|---|
| P0 | `internal/awscli/`, serve wiring | smart | `internal/awscli/install_acceptance_test.go` |
| P1a | `api/openapi.yaml`, `gateway/allowlist.go`, codes, `console_region` | worker | openapi + allowlist tests |
| P1b | `internal/awsconsole/`, `handlers_aws*.go`, `serve.go` | smart | `internal/awsconsole/console_acceptance_test.go`, `internal/server/aws_console_acceptance_test.go` |
| P2 | `internal/ui/aws_sso_login.go`, `aws_credentials.go` | worker | `internal/ui/aws_console_login_acceptance_test.go` |
| P3 | aiman-phone sheet, hook, types | worker | `tests/unit/AwsLoginSheetConsole.acceptance.test.tsx` |
| P5 | `cmd/aiman/aws_signin_user_cmd.go`, `awsdelegation/signin_user.go` | worker | `awsdelegation/signin_user_acceptance_test.go` |
| P4 | `AGENTS.md`, `docs/specs/aws-console-login.md`, skill | worker | none |

## Explain it back

1. Why serve mints a region-locked profile instead of letting agents use the login.
2. What ends a console session, and what the host profile does then.
3. Why the sign-in identity is a dedicated user.

## Deviations from the approved design

| Piece | Built | Note |
|---|---|---|
| P0 | CLI zip scratch under `~/.aiman/tmp/awscli-*` | embedded AWS PGP key expires 2027-07-01; refresh it before then |
| P1b | `method` on `aws.login_finished` only for console logins | `TestAWSLoginLedger` pins the SSO payload; `aws.login_started` carries it for both |
| P1b | no region lock (no `session_policy`, no `regions`): refuse to mint (`mint_failed`) | never write an unlocked profile |
| P1b | `~/.aiman/aws-console-sessions.json` (profile and times, 0600) | lets `Resume` restart refreshers after a serve restart; only when the login cache still answers as the same IAM user and the host section is what serve minted |
| P1b | `Options.Replaced` | laptop-push check for that resume |
| P2 | browser opens inside the start command | not as a separate step |
| P3 | `AWSLogin.failure` enum lacks `aws_console_identity` | phone reads `failure` as a string; add the value to `api/openapi.yaml` |
| P5 | user policy name `aiman-assume-delegated-role` | trust rewrite appends to the first Allow `sts:AssumeRole` statement |
