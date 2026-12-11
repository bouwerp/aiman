package domain

import (
	"context"
	"errors"
	"strings"
)

// ErrIntelligenceUnavailable is returned when the local AI backend is not reachable
// or no model is available. Callers should degrade gracefully.
var ErrIntelligenceUnavailable = errors.New("local AI backend unavailable")

// IntelligenceProvider is the abstraction for all local LLM operations.
// Implementations: OllamaIntelligence, NoopIntelligence.
type IntelligenceProvider interface {
	// IsAvailable returns true if the backend is reachable and a suitable model is loaded.
	IsAvailable(ctx context.Context) bool

	// SummariseBriefly produces a compact status summary for the session browser sidebar.
	// Returns overview (1-2 sentences), agent state, and any immediate action items only.
	SummariseBriefly(ctx context.Context, paneContent string) (*SessionSummary, error)

	// SummariseSession produces a full structured summary for archiving.
	// Returns overview, detail bullets, action items, next steps, and agent state.
	SummariseSession(ctx context.Context, paneContent string) (*SessionSummary, error)

	// DetectActions extracts actionable items from session output.
	DetectActions(ctx context.Context, paneContent string) ([]ActionItem, error)

	// ClassifyActivity decides whether a pane shows an agent working, blocked on
	// the user, or idle. Intended as the escalation path for panes the
	// deterministic classifier cannot resolve, so implementations should favour a
	// small fast model. Returns the state and a short reason.
	ClassifyActivity(ctx context.Context, paneTail string) (AgentState, string, error)

	// SuggestPatterns recommends agentic orchestration patterns for a JIRA issue.
	SuggestPatterns(ctx context.Context, issue Issue) ([]PatternSuggestion, error)

	// GenerateCommitMessage drafts a conventional commit message from a git diff.
	GenerateCommitMessage(ctx context.Context, diff string) (string, error)

	// ProposeMemories extracts durable, typed notes from a handover source.
	ProposeMemories(ctx context.Context, source string) ([]MemoryCandidate, error)
}

// MaxMemoryCandidates caps one handover's proposals.
const MaxMemoryCandidates = 5

// MemoryCandidate is one durable note proposed from a handover.
type MemoryCandidate struct {
	Type     ContextType `json:"type"`
	Title    string      `json:"title"`
	Abstract string      `json:"abstract"`
	Body     string      `json:"body"`
}

// FilterMemoryCandidates keeps candidates typed user, feedback, project,
// reference, procedure, decision, pitfall, convention or fact (an empty type
// reads as fact) with a non-blank title, trims the
// title, and stops at MaxMemoryCandidates. Input order is kept.
func FilterMemoryCandidates(in []MemoryCandidate) []MemoryCandidate {
	out := make([]MemoryCandidate, 0, MaxMemoryCandidates)
	for _, c := range in {
		typ, ok := ParseContextType(string(c.Type))
		if !ok {
			continue
		}
		switch typ {
		case ContextTypeUser, ContextTypeFeedback, ContextTypeProject, ContextTypeReference, ContextTypeProcedure,
			ContextTypeDecision, ContextTypePitfall, ContextTypeConvention, ContextTypeFact:
		default:
			continue
		}
		title := strings.TrimSpace(c.Title)
		if title == "" {
			continue
		}
		out = append(out, MemoryCandidate{
			Type:     typ,
			Title:    title,
			Abstract: c.Abstract,
			Body:     c.Body,
		})
		if len(out) == MaxMemoryCandidates {
			break
		}
	}
	return out
}

// SessionSummary is the structured result of analysing a coding agent's terminal output.
type SessionSummary struct {
	// Topic is a short phrase (≤8 words) describing what the session is about,
	// derived from the initial user prompt. Used in the sidebar above the status line.
	Topic string `json:"topic"`
	// Summary is a single-sentence current status used by the session browser sidebar.
	Summary string `json:"summary"`
	// Overview is 2-4 sentences for the archive preview, each as a separate element
	// so the UI can render them cleanly without mid-sentence line-wrapping.
	Overview []string `json:"overview"`
	// Details are specific bullet points: files changed, commands run, errors seen, test results, etc.
	Details []string `json:"details"`
	// Actions are concrete things requiring human attention right now.
	Actions []string `json:"actions"`
	// NextSteps are outstanding tasks the agent still needs to complete.
	NextSteps []string `json:"next_steps"`
	// AgentState describes the current agent activity level.
	AgentState AgentState `json:"agent_state"`
}

// AgentState describes the observable state of a coding agent in a terminal session.
type AgentState string

const (
	AgentStateIdle              AgentState = "idle"               // prompt shown, no activity
	AgentStateWorking           AgentState = "working"            // actively generating output
	AgentStateWaitingInput      AgentState = "waiting_input"      // asking a question or awaiting confirmation
	AgentStateWaitingBackground AgentState = "waiting_background" // blocked on its own background agents/tasks
	AgentStateErrored           AgentState = "errored"            // error visible in output
	AgentStateExited            AgentState = "exited"             // pane fell back to a bare shell — the agent process is no longer running
	AgentStateUnknown           AgentState = "unknown"
)

// ActionItem is a specific thing that requires human attention.
type ActionItem struct {
	// Type classifies the action needed.
	Type ActionItemType `json:"type"`
	// Message is a human-readable description.
	Message string `json:"message"`
	// Urgency indicates how time-sensitive the action is.
	Urgency ActionUrgency `json:"urgency"`
}

type ActionItemType string

const (
	ActionApprovalNeeded ActionItemType = "approval_needed"
	ActionErrorDetected  ActionItemType = "error_detected"
	ActionWaitingInput   ActionItemType = "waiting_input"
	ActionReviewReady    ActionItemType = "review_ready"
	ActionGeneral        ActionItemType = "general"
)

type ActionUrgency string

const (
	UrgencyHigh   ActionUrgency = "high"
	UrgencyMedium ActionUrgency = "medium"
	UrgencyLow    ActionUrgency = "low"
)

// PatternSuggestion recommends an agentic orchestration pattern for a task.
type PatternSuggestion struct {
	// Pattern is the name of the recommended pattern (e.g., "TDD Loop", "Explore-Plan-Implement").
	Pattern string `json:"pattern"`
	// Rationale explains why this pattern fits the issue.
	Rationale string `json:"rationale"`
	// PromptHints are concrete suggestions for how to prime the agent.
	PromptHints string `json:"prompt_hints"`
}
