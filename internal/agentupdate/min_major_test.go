package agentupdate

import "testing"

func TestCanMovePrefixNeedsV2(t *testing.T) {
	a := AgentStatus{AgentState: AgentState{Agent: "opencode", Installed: "1.17.16", Method: MethodNPM}, Status: StatusNeedsV2}
	if !CanMovePrefix(a) {
		t.Fatal("a v1 npm install must offer the move")
	}
}

func TestStatusNeedsV2(t *testing.T) {
	m := &Manager{updating: map[string]bool{}}
	got, _ := m.statusLocked(AgentState{Agent: "opencode", Installed: "1.17.16", Latest: "2.4.3"}, nil)
	if got != StatusNeedsV2 {
		t.Fatalf("status = %q", got)
	}
	got, _ = m.statusLocked(AgentState{Agent: "opencode", Installed: "2.4.3", Latest: "2.4.3"}, nil)
	if got != StatusCurrent {
		t.Fatalf("status = %q", got)
	}
}
