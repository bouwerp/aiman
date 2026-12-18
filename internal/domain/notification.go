package domain

import "time"

// NotifyKind identifies a notification event type.
type NotifyKind string

const (
	NotifyWaitingInput NotifyKind = "waiting_input"
	NotifyEnded        NotifyKind = "ended"
	NotifyError        NotifyKind = "error"
	NotifyCIEscalation NotifyKind = "ci_escalation"
	NotifyReviewDone   NotifyKind = "review_done"
	// NotifyAgentUpdate is a host-level event with no session: a new agent
	// version, or the result of an automatic update.
	NotifyAgentUpdate NotifyKind = "agent_update"
	// NotifyHostUpdate is a host-level event with no session: serve installed
	// a new aiman release on its host, or the install failed.
	NotifyHostUpdate NotifyKind = "host_update"
	// NotifyResources is a session held near its memory limit or throttled
	// at it, or, with no session, the host's slice near its own limit.
	NotifyResources NotifyKind = "resources"
	// NotifyHostPressure is a host-level event with no session: the pressure
	// gate closed, so new sessions, reviews and CI runs wait.
	NotifyHostPressure NotifyKind = "host_pressure"
	// NotifyHarnessImage is a harness image that needs the operator: it waits
	// for approval, is blocked, failed vetting, or (with no session) a
	// re-scan marked it stale.
	NotifyHarnessImage NotifyKind = "harness_image"
	// NotifyAWSExpiring is a host-level event with no session: a phone-owned
	// AWS profile's credentials end soon and only the phone can renew them.
	NotifyAWSExpiring NotifyKind = "aws_expiring"
	// NotifyLocalModelFound is a host-level event with no session: detect
	// found a new local model candidate the operator may enable.
	NotifyLocalModelFound NotifyKind = "local_model_found"
	// NotifyRepoAttach is a session asking the operator to attach a second
	// repository to it.
	NotifyRepoAttach NotifyKind = "repo_attach"
)

// AllNotifyKinds returns the supported notification kinds in order.
func AllNotifyKinds() []NotifyKind {
	return []NotifyKind{NotifyWaitingInput, NotifyEnded, NotifyError, NotifyCIEscalation, NotifyReviewDone, NotifyAgentUpdate, NotifyHostUpdate, NotifyResources, NotifyHostPressure, NotifyHarnessImage, NotifyAWSExpiring, NotifyLocalModelFound, NotifyRepoAttach}
}

// NeedsYou reports whether the user must act.
func NeedsYou(k NotifyKind) bool {
	switch k {
	case NotifyWaitingInput, NotifyError, NotifyCIEscalation, NotifyReviewDone, NotifyResources, NotifyHostPressure, NotifyHarnessImage, NotifyLocalModelFound, NotifyRepoAttach:
		return true
	default:
		return false
	}
}

// NeedsYou reports whether the kind needs the operator to act.
func (k NotifyKind) NeedsYou() bool { return NeedsYou(k) }

// EventLabel returns the human label for a notification kind.
func EventLabel(k NotifyKind) string {
	switch k {
	case NotifyWaitingInput:
		return "waiting for input"
	case NotifyEnded:
		return "ended"
	case NotifyError:
		return "error"
	case NotifyCIEscalation:
		return "CI needs you"
	case NotifyReviewDone:
		return "review done"
	case NotifyAgentUpdate:
		return "agent update"
	case NotifyHostUpdate:
		return "host update"
	case NotifyResources:
		return "memory"
	case NotifyHostPressure:
		return "host pressure"
	case NotifyHarnessImage:
		return "harness image"
	case NotifyAWSExpiring:
		return "AWS credentials expiring"
	case NotifyLocalModelFound:
		return "local model found"
	case NotifyRepoAttach:
		return "repo attach requested"
	default:
		return string(k)
	}
}

// Notification is a persisted notification row.
type Notification struct {
	Seq       int64
	SessionID string
	Kind      NotifyKind
	Label     string
	Host      string
	Text      string
	At        time.Time
}
