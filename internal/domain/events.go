package domain

import (
	"encoding/json"
	"time"
)

// EventKind is one lifecycle fact in the session ledger. The dotted names are
// wire contracts: `aiman session log` and the eval suite read them.
type EventKind string

const (
	EventSessionCreated   EventKind = "session.created"
	EventPromptQueued     EventKind = "prompt.queued"
	EventPromptSubmitted  EventKind = "prompt.submitted"
	EventHookReported     EventKind = "hook.reported"
	EventTodoChanged      EventKind = "todo.changed"
	EventSteerQueued      EventKind = "steer.queued"
	EventSteerDelivered   EventKind = "steer.delivered"
	EventHandoverWritten  EventKind = "handover.written"
	EventVerifyRecorded   EventKind = "verify.recorded"
	EventUsageBudget      EventKind = "usage.budget"
	EventSessionEnded     EventKind = "session.ended"
	EventSessionRestarted EventKind = "session.restarted"
	// EventSessionRevived: serve relaunched a session whose holder was gone,
	// with its resume flag. Payload {reason, agent, resume_id_source, by},
	// never the native id.
	EventSessionRevived EventKind = "session.revived"
	// EventPeerNote records a peer note on both the sending and the receiving
	// session: ids, names and length, never the text. Untyped, so it reads as
	// a plain string too.
	EventPeerNote = "session.peer_note"
	// EventHandoverChildStarted and EventHandoverChildFinished bracket one
	// handover child run on the worker's ledger.
	EventHandoverChildStarted  EventKind = "handover.child_started"
	EventHandoverChildFinished EventKind = "handover.child_finished"
	// EventPaneUncertain records a pane the rules could not classify with high
	// confidence. It measures how often a model tier would be needed.
	EventPaneUncertain EventKind = "pane.uncertain"
	// EventDesignApproved records the operator's approval that closed a
	// session's design gate; its payload carries the approving quote.
	EventDesignApproved EventKind = "design.approved"
	// EventReviewApproved records the operator's approval that closed a
	// session's review gate; its payload carries the approving quote.
	EventReviewApproved EventKind = "review.approved"
	// EventDesignPublished records a design page push: revision, url and the
	// Decisions-table triage counts.
	EventDesignPublished EventKind = "design.published"
	// EventArtifactPublished records an artifact version: id, version, the
	// file count (kit included) and the caller's bytes.
	EventArtifactPublished EventKind = "artifact.published"
	// EventArtifactShared records an operator share or unshare: id, the
	// action and the share list's email and domain counts, never addresses.
	EventArtifactShared EventKind = "artifact.shared"
	// EventArtifactDeleted records an operator delete: id.
	EventArtifactDeleted EventKind = "artifact.deleted"
	// EventArtifactDefaultsSet records an operator change of the host's
	// default share list: counts and the switch, never the addresses.
	EventArtifactDefaultsSet EventKind = "artifact.defaults_set"
	// EventGoogleRead records one google.* read: method, ids and bytes of the
	// answer. It never records content.
	EventGoogleRead EventKind = "google.read"
	// EventSecretSet records an operator secret for the session: name, bytes,
	// ttl and source, never the value.
	EventSecretSet EventKind = "secret.set"
	// EventSecretDeleted records an operator delete of a secret: name and
	// source.
	EventSecretDeleted EventKind = "secret.deleted"
	// EventConsultFinished records a consult's report on its parent's ledger:
	// objection counts by severity and the verdict.
	EventConsultFinished EventKind = "consult.finished"
	// EventReviewStarted records a review session's start: the PR, its base
	// and the head SHA the worktree was staged from.
	EventReviewStarted EventKind = "review.started"
	// EventReviewRevealed records that the PR description was written for a
	// review session; single is set when the review went ahead with one
	// reviewer.
	EventReviewRevealed EventKind = "review.revealed"
	// EventReviewRefreshed records a review restaged at a new PR head: from
	// and to are the old and new head SHAs.
	EventReviewRefreshed EventKind = "review.refreshed"
	// EventReviewPosted records the one GitHub review posted for a review
	// session: the event, comment counts per label and whether one agent
	// reviewed alone.
	EventReviewPosted EventKind = "review.posted"
	// EventReviewRun records one sandbox command: n is the run log number
	// and exit is the command's exit code.
	EventReviewRun EventKind = "review.run"
	// EventReviewCoverage records changed-line coverage: ran and missed
	// counts for the lines the PR added or modified.
	EventReviewCoverage EventKind = "review.coverage"
	// EventResourcesAlert records a session held near its memory limit or
	// throttled at it: the usage, the limit and the pressure.
	EventResourcesAlert EventKind = "resources.alert"
	// EventResourcesLimits records an operator's change to a session's
	// memory limits and whether it reached the running scope.
	EventResourcesLimits EventKind = "resources.limits"
	// EventResourcesSettingsSet records an operator's change to the host's
	// session defaults or sessions slice: old and new values, and how many
	// running scopes took them. It goes on ResourcesLedger.
	EventResourcesSettingsSet EventKind = "resources.settings_set"
	// EventResourcesAdopted records an operator moving a running session
	// into its scope: the scope and how many processes moved.
	EventResourcesAdopted EventKind = "resources.adopted"
	// EventConsultAbandoned records on the parent's ledger a consult that
	// ended without a usable report: the child and the to-do it was for.
	EventConsultAbandoned EventKind = "consult.abandoned"
	// EventReviewFixStarted records a fixer's start on the review's ledger:
	// the fixer, its findings, the start head and the round.
	EventReviewFixStarted EventKind = "review.fix_started"
	// EventReviewFixPushed records a fixer's push on the review's ledger: the
	// fixer, the pushed sha, the assigned findings and those it fixed.
	EventReviewFixPushed EventKind = "review.fix_pushed"
	// EventReviewFixFailed records on the review's ledger a fixer that ended
	// without pushing: the fixer and its to-do.
	EventReviewFixFailed EventKind = "review.fix_failed"
	// EventReviewAssessStarted records an assessment's consult on the review's
	// ledger: consult, head, agent, model. The consult's row is forgotten when
	// it retires, so this row is what names the assessing agent afterwards.
	EventReviewAssessStarted EventKind = "review.assess_started"
	// EventReviewPRApproved records an APPROVE accepted by GitHub: head,
	// consult, decision, counts.
	EventReviewPRApproved EventKind = "review.pr_approved"
	// EventReviewCommentIgnored records a PR review comment the watcher refused
	// to steer because of its author: comment id, author, association. The body
	// is never recorded.
	EventReviewCommentIgnored EventKind = "review.comment_ignored"
	// EventChildLanded records on the child's and the parent's ledgers a
	// child aiman land merged onto its parent's branch: child, parent
	// branch and merge sha. It is written only after the push succeeded.
	EventChildLanded EventKind = "child.landed"
	// EventChildFinished records on the parent's ledger a landed child the
	// coordinator tracker terminated once its item was done: child and
	// reason (landed).
	EventChildFinished EventKind = "child.finished"
	// EventChildVerdict records on the parent's ledger a blocked or stalled
	// class the child-care pass sent the coordinator, or working once such a
	// class cleared: child, verdict, reason.
	EventChildVerdict EventKind = "child.verdict"
	// EventAWSLoginStarted records a phone AWS sign-in's start: profile and
	// state. Codes, urls, tokens and the login id are never recorded.
	EventAWSLoginStarted EventKind = "aws.login_started"
	// EventOverviewStarted records an overview run's start on OverviewLedger:
	// run, session, agent, model and how many sessions the bundle holds.
	EventOverviewStarted EventKind = "overview.started"
	// EventOverviewFinished records an overview run's end on OverviewLedger:
	// run, state, error, and the needs-you count of a done run.
	EventOverviewFinished EventKind = "overview.finished"
	// EventAWSLoginFinished records a sign-in's end: profile, state and failure.
	EventAWSLoginFinished EventKind = "aws.login_finished"
	// EventAWSConsoleMinted records a console session's host credentials being
	// minted or renewed: profile and expiry. Never the code, URL or ARN.
	EventAWSConsoleMinted EventKind = "aws.console_minted"
	// EventAWSConsoleEnded records a console session's end: profile and reason.
	EventAWSConsoleEnded EventKind = "aws.console_ended"
	// EventAWSCredentialsPut records a phone handing serve minted credentials:
	// profile, expires_at and took_over. Never a key or token.
	EventAWSCredentialsPut EventKind = "aws.credentials_put"
	// EventAWSGrantsChanged records a client changing a profile's session
	// policy: profile, version, statements and sha256. Never the document.
	EventAWSGrantsChanged EventKind = "aws.grants_changed"
	// EventHarnessStarted records a harness run's start: run, scenario, sha,
	// dirty, diff_sha256, source, network and debug.
	EventHarnessStarted EventKind = "harness.started"
	// EventHarnessReady records a run whose app and edge are up: run and
	// the relayed ports.
	EventHarnessReady EventKind = "harness.ready"
	// EventHarnessFailed records a run that failed to start: run, step and
	// the step's exit code.
	EventHarnessFailed EventKind = "harness.failed"
	// EventHarnessCheck records one scenario check: run, name and exit.
	EventHarnessCheck EventKind = "harness.check"
	// EventHarnessVerdict records a tester's verdict: run, scenario, step,
	// result, note, sha, dirty and diff_sha256.
	EventHarnessVerdict EventKind = "harness.verdict"
	// EventHarnessShared records a share link made for a ready run: session,
	// run and share (the id). The URL is never recorded.
	EventHarnessShared EventKind = "harness.shared"
	// EventFileShared records a file the operator put in a session's inbox:
	// name, bytes, sha256, mime and by. Never the content.
	EventFileShared EventKind = "file.shared"
	// EventHarnessStopped records a run taken down: run and reason (down,
	// idle, session_gone, serve_restart).
	EventHarnessStopped EventKind = "harness.stopped"
	// EventHarnessDBWrite records the operator's write to a run's database:
	// run, service and statement_sha256, never the statement.
	EventHarnessDBWrite EventKind = "harness.db_write"
	// EventHarnessAWSApplied records an applied aws plan: run, service,
	// resources, calls and warnings (counts).
	EventHarnessAWSApplied EventKind = "harness.aws_applied"
	// EventFeedPushed records a feed note sent to a session: the event ids it
	// shows and their count, never a title.
	EventFeedPushed EventKind = "feed.pushed"
	// EventFeedPushOutcome records a pushed note's decided outcome: note,
	// outcome and evidence (a tool name, process, pane or a fact the note
	// carried), never transcript text.
	EventFeedPushOutcome EventKind = "feed.push_outcome"
	// EventFeedPushQuiet records a push rule going quiet on FeedLedger: sub,
	// rule and the rated pushes counted.
	EventFeedPushQuiet EventKind = "feed.push_quiet"
	// EventFeedIntelRead records the agent's first read of one version of
	// .aiman_intel.md: file, version (the mtime) and tool.
	EventFeedIntelRead EventKind = "feed.intel_read"
	// EventFeedSourceChanged records an operator change to the feed
	// subscriptions on FeedLedger: op (add, set, remove, test, backfill,
	// purge, dryrun) and ids.
	EventFeedSourceChanged EventKind = "feed.source_changed"
	// EventHarnessAWSWrite records the operator's write to a run's aws
	// service: run, service, op, the bucket, table or queue, key_sha256 and
	// payload_sha256, never a key or value; a reset adds resources and calls.
	EventHarnessAWSWrite EventKind = "harness.aws_write"
	// EventHarnessDebug records a take over or release of a debug run's
	// debugger: run, op and the client it closed.
	EventHarnessDebug EventKind = "harness.debug"
	// EventHarnessImageVetted records a finished vetting or re-scan: digest,
	// ref, state, critical, high, static and MAL counts, the review verdict,
	// the signature status, the report path and rescan.
	EventHarnessImageVetted EventKind = "harness.image_vetted"
	// EventHarnessImageApproved records an approval: digest, ref, approved_by,
	// approver, quote, accepted_highs, accept_risk and reason.
	EventHarnessImageApproved EventKind = "harness.image_approved"
	// EventHarnessImageBlocked records a blocked digest: digest, ref and reasons.
	EventHarnessImageBlocked EventKind = "harness.image_blocked"
	// EventRepoAttachRequested records a request to attach a repository: repo, base.
	EventRepoAttachRequested EventKind = "repo.attach_requested"
	// EventRepoAttached records an attached repository: repo, branch, path.
	EventRepoAttached EventKind = "repo.attached"
	// EventRepoAttachRefused records the operator dropping a repo gate: repo.
	EventRepoAttachRefused EventKind = "repo.attach_refused"
	// EventRepoAttachFailed records an attach that did not complete: repo, reason.
	EventRepoAttachFailed EventKind = "repo.attach_failed"
)

// HarnessImageLedger is the ledger id of the harness image rows. An image
// approval is host-wide, so every row also goes here, which no session owns.
const HarnessImageLedger = "harness-images"

// AWSLoginLedger is the ledger id of the aws.login_* rows. A sign-in belongs to
// the host and only the operator may start one, so it has no session of its own.
const AWSLoginLedger = "aws-login"

// ArtifactsLedger is the ledger id of the operator's artifact share and
// delete rows. Those actions are host-wide and belong to no session.
const ArtifactsLedger = "artifacts"

// GoogleLedger is the ledger id of the operator's google.* reads. A read
// from a session goes on that session's ledger.
const GoogleLedger = "google"

// FeedLedger is the ledger id of the feed.source_* rows. Subscriptions
// belong to the host, not to a session.
const FeedLedger = "feed"

// ResourcesLedger is the ledger id of the resources.settings_set rows. The
// settings belong to the host, not to a session.
const ResourcesLedger = "resources"

// OverviewLedger is the ledger id of the overview.* rows. A run covers the
// whole host, so it has no session of its own.
const OverviewLedger = "overview"

// EventActor is who caused the event. `unknown` exists for rows imported from a
// source that did not record an author; writers should not use it.
type EventActor string

const (
	EventActorUser     EventActor = "user"
	EventActorAgent    EventActor = "agent"
	EventActorAiman    EventActor = "aiman"
	EventActorVerifier EventActor = "verifier"
	EventActorUnknown  EventActor = "unknown"
)

// SessionEvent is one append-only ledger entry. Seq is assigned per session and
// starts at 1. Payload is the event-specific JSON. Hash is sha256(Payload), so a
// replay can detect a tampered or truncated row.
type SessionEvent struct {
	SessionID string          `json:"session_id"`
	Seq       int64           `json:"seq"`
	At        time.Time       `json:"at"`
	Actor     EventActor      `json:"actor"`
	Kind      EventKind       `json:"kind"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Hash      string          `json:"hash,omitempty"`
}
