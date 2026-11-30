# aws-phone-mint: the phone mints delegated credentials from your own IAM key

**Rev 2** · project · approved 2026-11-29 ("phone keeps an access key for my own personal credentials") · extends `docs/specs/aws-console-login.md`, `docs/specs/aws-signin-setup.md`

> Green = new · amber = changed · red = risk

## Problem

| Path | Your login / key lives on | Host gets |
|---|---|---|
| laptop `r` | laptop (your IAM keys) | 12h region-locked delegated creds ✅ |
| console sign-in | host (≤ 12h, `aiman-signin` only) | 12h region-locked delegated creds |
| **wanted** | **phone** (your IAM key) | 12h region-locked delegated creds |

Why a key: AssumeRole from sign-in (temporary) creds is role chaining, capped at 1h. From a long-term key it is not, so 12h works, as on the laptop.

## Proposed

```mermaid
flowchart LR
    classDef new fill:#d4f7d4
    classDef changed fill:#fde9b8
    classDef risk fill:#f9d0d0
    subgraph Phone[📱 phone]
      O[signin OAuth<br/>PKCE + DPoP ES256]:::new
      I[IAM CreateAccessKey<br/>for you]:::new
      K[(keychain, this device only<br/>+ Face ID)]:::risk
      ST[STS AssumeRole<br/>SigV4, ≤ 12h]:::new
    end
    S[serve<br/>aws.mint_spec · aws.credentials_put]:::changed
    F[(host ~/.aws/credentials)]
    O -->|15-min creds, once| I --> K --> ST
    S -->|role ARN + region policy bytes| ST
    ST -->|delegated creds only| S --> F
```

## Flows

```mermaid
sequenceDiagram
    autonumber
    participant P as 📱 phone
    participant SI as AWS sign-in
    participant IAM as IAM
    participant STS as STS
    participant S as serve
    rect rgb(212,247,212)
    Note over P: Link (once per device and account)
    P->>SI: OAuth as you (MFA) → 15-min creds
    P->>IAM: CreateAccessKey (you); DeleteAccessKey (old phone key, by id)
    P->>P: keychain WHEN_UNLOCKED_THIS_DEVICE_ONLY · Face ID to read
    Note over P: Renew (no browser)
    P->>S: aws.mint_spec {profile}
    S-->>P: role_arn · policy (bytes) · duration ≤ 43200 · region · phone_mint
    P->>STS: AssumeRole (your key) + policy
    P->>S: aws.credentials_put {profile, creds}
    S->>STS: get-caller-identity(creds) = assumed-role/<role> in account
    S->>S: owner = phone · write · ledger
    end
```

## Key lifecycle

```mermaid
stateDiagram-v2
    [*] --> unlinked
    unlinked --> linked: Link (OAuth + CreateAccessKey)
    linked --> linked: Renew (AssumeRole, put)
    linked --> linked: Relink (new key, delete old)
    linked --> unlinked: Unlink (DeleteAccessKey + wipe keychain)
    linked --> unlinked: key refused by STS (deleted elsewhere)
```

| Rule | Why |
|---|---|
| IAM allows 2 keys per user; laptop holds one | Link refuses with a clear message when both slots are used by keys it did not create |
| phone deletes only the key id it created | never touches the laptop's key |
| Face ID before each read | a stolen unlocked phone cannot mint silently |

## Renew

| Trigger | Action |
|---|---|
| tap **Renew** | mint + put |
| app opens with < 1h left | mint + put |
| serve: 30 min before expiry of a phone-owned profile | push `aws_expiring` → tap opens Host tab |

## Contract (serve)

| Method | Params → result | Gateway | Checks |
|---|---|---|---|
| `aws.mint_spec` 🆕 | `{profile}` → `{account_id, role_arn, policy, duration_seconds, sign_in_region, phone_mint}` | read | no account → `aws_no_console`; no region lock → refuse; `policy` < 2048 bytes, sent as is |
| `aws.credentials_put` 🆕 | `{profile, access_key_id, secret_access_key, session_token, expiration, take_over?}` → `{profile, expires_at, owner}` | destructive | `needs_operator` first; identity exact `assumed-role/<role>/…` in account; expiration clamped to now + duration; refuses older than on file; `aws_profile_owned` when the file is not what serve last wrote unless `take_over`; stops a console session; never logged or echoed |
| `aws.status` row | `+owner: laptop \| console \| phone \| unknown`, `+mint_ready` | read | |
| console `login_start` | refuses a phone-owned profile unless `take_over` | | |

Ledger `aws.credentials_put` (profile, expires_at, took_over). Notify kind `aws_expiring` (pushed).

## Decisions

| # | Decision | From |
|---|---|---|
| D1 | Phone holds a key for your own IAM user | operator |
| D2 | Port the CLI's sign-in protocol; `phone_mint` switch on serve as a kill switch | review medium |
| D3 | Serve validates the role, clamps expiry, refuses older puts | review medium |
| D4 | Ownership both ways: `aws_profile_owned` / `take_over` | review high |
| D5 | Device-only keychain + Face ID; one refresh/mint in flight | review medium |
| D6 | `expo-crypto` polyfills `crypto.getRandomValues` before noble → TestFlight build | review low |
| D7 | Region policy bytes from serve, never re-serialised; < 2048 asserted | review low |
| D8 | SigV4 on regional STS, retry once on clock skew | review low |

## Breakdown

```mermaid
flowchart LR
    classDef m fill:#fde9b8
    classDef l fill:#f9d0d0
    P1[P1 serve · M]:::m --> P2[P2 phone · L]:::l --> P3[P3 docs + TestFlight · S]
```

| Piece | Owns | Tier | Acceptance test |
|---|---|---|---|
| P1 | `internal/server/handlers_aws*.go`, `internal/awsconsole/` (owner), notify kind, `internal/gateway/` (allowlist, pushKinds), `api/openapi.yaml` | smart | `internal/server/aws_mint_acceptance_test.go` |
| P2 | aiman-phone `lib/awsSignin/` (oauth, dpop, iam, sts, keystore), Host tab UI, api, types, `package.json` | smart | `tests/unit/awsSignin.acceptance.test.ts`, `tests/unit/AwsPhoneMint.acceptance.test.tsx` |
| P3 | `AGENTS.md`, spec as built; TestFlight build | worker | none |

## Explain it back

1. Why the phone needs a long-term key for 12h credentials.
2. Why the host never sees the key.
3. What stops the phone from overwriting the laptop's push.
