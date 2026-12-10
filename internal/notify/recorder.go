package notify

import (
	"context"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

// Store persists notifications with min_interval.
type Store interface {
	AppendIfDue(ctx context.Context, n domain.Notification, minInterval time.Duration) (domain.Notification, bool, error)
}

// Settings configures the recorder.
type Settings struct {
	Events      map[domain.NotifyKind]bool
	MinInterval time.Duration
	Host        string
}

// The fixed reasons a waiting_input notification may give. Notifications go
// through third-party push services, so raw terminal text is never one of them.
const (
	ReasonMenuOpen      = "a menu is open"
	ReasonAskedQuestion = "asked a question"
	ReasonConfirmation  = "waiting for confirmation"
)

// Observation is one session state sample.
type Observation struct {
	SessionID string
	Label     string
	State     domain.AgentState
	Confident bool
	Ended     bool
	// Asking is an idle session whose turn ended in a question. The state stays
	// idle, so the operator's reply is accepted, and it still notifies.
	Asking bool
	// Reason is the fixed text for a waiting_input with no hook message.
	Reason string
	// Question is the hook's own message for a reported waiting_input.
	Question string
}

// Recorder tracks state transitions and emits notifications.
type Recorder struct {
	store    Store
	settings Settings
	publish  func(n domain.Notification)
	redact   func(string) string
	mu       sync.Mutex
	last     map[string]domain.NotifyKind
}

// NewRecorder creates a recorder. publish, when set, gets each notification
// the store accepted.
func NewRecorder(store Store, s Settings, publish func(n domain.Notification)) *Recorder {
	return &Recorder{
		store:    store,
		settings: s,
		publish:  publish,
		last:     map[string]domain.NotifyKind{},
	}
}

// SetRedact sets a filter every notification text passes before it is stored
// or sent; nil sends text as it is. Call it before the recorder is used.
func (r *Recorder) SetRedact(fn func(string) string) {
	if r != nil {
		r.redact = fn
	}
}

// format is Format through the redact filter.
func (r *Recorder) format(label string, kind domain.NotifyKind, detail string) string {
	text := Format(label, r.settings.Host, kind, detail)
	if r.redact != nil {
		text = r.redact(text)
	}
	return text
}

// Forget drops in-memory state for a session.
func (r *Recorder) Forget(sessionID string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	delete(r.last, sessionID)
	r.mu.Unlock()
}

// Observe derives a notification kind from state and may notify on transition.
func (r *Recorder) Observe(ctx context.Context, o Observation) error {
	if r == nil {
		return nil
	}
	kind, detail := r.derive(o)
	r.mu.Lock()
	prev, seen := r.last[o.SessionID]
	if !seen {
		r.last[o.SessionID] = kind
		r.mu.Unlock()
		return nil
	}
	if kind == prev {
		r.mu.Unlock()
		return nil
	}
	if kind == "" {
		r.last[o.SessionID] = kind
		r.mu.Unlock()
		return nil
	}
	if !r.settings.Events[kind] {
		r.last[o.SessionID] = kind
		r.mu.Unlock()
		return nil
	}
	label := o.Label
	r.mu.Unlock()

	text := r.format(label, kind, detail)
	n := domain.Notification{
		SessionID: o.SessionID,
		Kind:      kind,
		Label:     label,
		Host:      r.settings.Host,
		Text:      text,
		At:        time.Now(),
	}
	nn, ok, err := r.store.AppendIfDue(ctx, n, r.settings.MinInterval)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	r.mu.Lock()
	r.last[o.SessionID] = kind
	r.mu.Unlock()
	if r.publish != nil {
		r.publish(nn)
	}
	return nil
}

// Emit bypasses transitions and forces a notification if allowed. An empty
// sessionID is a host-level event; min_interval does not apply to it, since
// its callers dedupe their own events and one shared key would drop distinct
// ones.
func (r *Recorder) Emit(ctx context.Context, sessionID, label string, kind domain.NotifyKind, detail string) error {
	if r == nil {
		return nil
	}
	if r.settings.Events == nil || !r.settings.Events[kind] {
		return nil
	}
	text := r.format(label, kind, detail)
	n := domain.Notification{
		SessionID: sessionID,
		Kind:      kind,
		Label:     label,
		Host:      r.settings.Host,
		Text:      text,
		At:        time.Now(),
	}
	interval := r.settings.MinInterval
	if sessionID == "" {
		interval = 0
	}
	nn, ok, err := r.store.AppendIfDue(ctx, n, interval)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	if r.publish != nil {
		r.publish(nn)
	}
	return nil
}

func (r *Recorder) derive(o Observation) (domain.NotifyKind, string) {
	if o.Ended {
		return domain.NotifyEnded, ""
	}
	if !o.Confident {
		return "", ""
	}
	switch o.State {
	case domain.AgentStateExited:
		return domain.NotifyEnded, ""
	case domain.AgentStateErrored:
		return domain.NotifyError, ""
	case domain.AgentStateWaitingInput:
		if o.Question != "" {
			return domain.NotifyWaitingInput, o.Question
		}
		return domain.NotifyWaitingInput, o.Reason
	case domain.AgentStateIdle:
		if o.Asking {
			return domain.NotifyWaitingInput, ReasonAskedQuestion
		}
		return "", ""
	default:
		return "", ""
	}
}
