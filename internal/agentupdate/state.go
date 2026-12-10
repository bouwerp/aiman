package agentupdate

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// LastUpdate records the most recent update attempt for one agent.
type LastUpdate struct {
	At   time.Time `json:"at"`
	From string    `json:"from,omitempty"`
	To   string    `json:"to,omitempty"`
	// Target is the latest version known when the update started. Auto mode
	// does not retry a failed update until a newer target appears.
	Target string `json:"target,omitempty"`
	OK     bool   `json:"ok"`
	Log    string `json:"log,omitempty"`
}

// Landed reports whether the attempt installed what it set out to: it
// succeeded and, when a target was known, the re-probe found that version.
// A record that says ok but left an older version did not land.
func (lu LastUpdate) Landed() bool {
	if !lu.OK {
		return false
	}
	return lu.Target == "" || (lu.To != "" && CompareVersions(lu.To, lu.Target) >= 0)
}

// AgentState is what the last probe learned about one agent.
type AgentState struct {
	Agent      string      `json:"agent"`
	Installed  string      `json:"installed,omitempty"`
	Latest     string      `json:"latest,omitempty"`
	Method     Method      `json:"method,omitempty"`
	Path       string      `json:"path,omitempty"`
	CheckedAt  time.Time   `json:"checked_at"`
	Error      string      `json:"error,omitempty"`
	LastUpdate *LastUpdate `json:"last_update,omitempty"`
}

// Outdated reports whether a newer version than the installed one is known.
func (a AgentState) Outdated() bool {
	return a.Installed != "" && a.Latest != "" && CompareVersions(a.Installed, a.Latest) < 0
}

// FailedUpdate reports whether the last update attempt did not land and the
// agent is still short of it: missing or broken, below the attempt's target,
// or (with no target recorded) still outdated.
func (a AgentState) FailedUpdate() bool {
	lu := a.LastUpdate
	if lu == nil || lu.Landed() {
		return false
	}
	if a.Installed == "" {
		return true
	}
	if lu.Target != "" {
		return CompareVersions(a.Installed, lu.Target) < 0
	}
	return a.Outdated()
}

// State is the per-host version file (~/.aiman/agent-versions.json).
type State struct {
	// CheckedAt is when every agent was last probed. Zero means never.
	CheckedAt time.Time             `json:"checked_at,omitempty"`
	Agents    map[string]AgentState `json:"agents"`
	// Notified maps an agent to the latest version a notification was sent
	// for. A new latest version replaces the entry, so the set stays one
	// key per agent.
	Notified map[string]string `json:"notified,omitempty"`
	// InstallFailed maps an agent that is not installed to its last failed
	// install.
	InstallFailed map[string]InstallFailure `json:"install_failed,omitempty"`
}

// InstallFailure records failed installs of one agent. Count restarts at 1
// when AimanVersion differs from the version that failed before.
type InstallFailure struct {
	// Reason is the first log line of the last failure.
	Reason       string    `json:"reason"`
	At           time.Time `json:"at"`
	Count        int       `json:"count"`
	AimanVersion string    `json:"aiman_version"`
}

// UnmarshalJSON reads the object form and the older bare reason string.
func (f *InstallFailure) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*f = InstallFailure{Reason: s}
		return nil
	}
	type plain InstallFailure
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*f = InstallFailure(p)
	return nil
}

// NewState returns an empty state.
func NewState() *State {
	return &State{Agents: map[string]AgentState{}, Notified: map[string]string{}}
}

// LoadState reads path. A missing file is an empty state.
func LoadState(path string) (*State, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: the caller owns the state path
	if errors.Is(err, fs.ErrNotExist) {
		return NewState(), nil
	}
	if err != nil {
		return nil, err
	}
	s := NewState()
	if err := json.Unmarshal(b, s); err != nil {
		return nil, err
	}
	if s.Agents == nil {
		s.Agents = map[string]AgentState{}
	}
	if s.Notified == nil {
		s.Notified = map[string]string{}
	}
	return s, nil
}

// Save writes the state atomically: a temp file in the same directory is
// synced and renamed over path, so readers see the old or the new file whole.
func (s *State) Save(path string) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".agent-versions-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// WasNotified reports whether a notification for (agent, latest) was sent.
func (s *State) WasNotified(agent, latest string) bool {
	return s.Notified[agent] == latest
}

// MarkNotified records (agent, latest) and reports whether it was new.
func (s *State) MarkNotified(agent, latest string) bool {
	if s.WasNotified(agent, latest) {
		return false
	}
	if s.Notified == nil {
		s.Notified = map[string]string{}
	}
	s.Notified[agent] = latest
	return true
}
