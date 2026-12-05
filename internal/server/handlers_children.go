package server

import (
	"context"
	"encoding/json"
	"log"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/agenthook"
	"github.com/bouwerp/aiman/internal/coordinator"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/pane"
	"github.com/bouwerp/aiman/internal/ptyruntime"
)

// childPRTTL is how long a child's merged-PR answer stands.
const childPRTTL = 10 * time.Minute

// childCare is what serve keeps for the child-care pass: the last verdicts
// and, per child, what the probe learned.
type childCare struct {
	mu       sync.Mutex
	verdicts map[string]coordinator.ChildVerdict
	memo     map[string]*childMemo
}

// childMemo is one child's probe memory between passes.
type childMemo struct {
	// state is the state last seen and since when it was entered.
	state domain.AgentState
	since time.Time
	// report is whether the last probe found a valid report.
	report bool
	// merged and prAt are the last PR answer and when it was read.
	merged bool
	prAt   time.Time
}

// ChildCareDeps is what the child probe reads beyond serve's own state.
type ChildCareDeps struct {
	// Report reads the child's .aiman_report.md; nil reads none.
	Report func(ctx context.Context, child domain.Session) (string, error)
	// PR reads the child's branch PR; nil never finds one merged.
	PR func(ctx context.Context, child domain.Session) (coordinator.PRState, error)
}

// SetChildVerdicts stores a copy of the pass's verdicts, keyed by child id.
func (s *Server) SetChildVerdicts(v map[string]coordinator.ChildVerdict) {
	s.children.mu.Lock()
	defer s.children.mu.Unlock()
	s.children.verdicts = maps.Clone(v)
	// A child the pass no longer sees has gone; its memo goes with it.
	for id := range s.children.memo {
		if _, ok := v[id]; !ok {
			delete(s.children.memo, id)
		}
	}
}

// childVerdicts is a copy of the stored verdicts.
func (s *Server) childVerdicts() map[string]coordinator.ChildVerdict {
	s.children.mu.Lock()
	defer s.children.mu.Unlock()
	return maps.Clone(s.children.verdicts)
}

// childVerdictFor is the stored verdict of a session with a parent, else nil.
func (s *Server) childVerdictFor(sess domain.Session) *coordinator.ChildVerdict {
	if sess.ParentID == "" {
		return nil
	}
	s.children.mu.Lock()
	defer s.children.mu.Unlock()
	v, ok := s.children.verdicts[sess.ID]
	if !ok {
		return nil
	}
	return &v
}

func (s *Server) memoOf(id string) *childMemo {
	if s.children.memo == nil {
		s.children.memo = map[string]*childMemo{}
	}
	m := s.children.memo[id]
	if m == nil {
		m = &childMemo{}
		s.children.memo[id] = m
	}
	return m
}

// ChildProbe returns the Tracker's Probe: the runtime facts of one child from
// the sweep's state cache, the hook report, the holder, the last screen, the
// report file, the PR and the CI runner.
func (s *Server) ChildProbe(d ChildCareDeps) func(context.Context, domain.Session) (coordinator.ChildFacts, error) {
	return func(ctx context.Context, child domain.Session) (coordinator.ChildFacts, error) {
		now := time.Now()
		live := s.liveSession(ctx, child)
		f := coordinator.ChildFacts{State: domain.AgentStateUnknown, TurnOpen: agenthook.TurnOpen(live)}
		confident := false
		if st, ok := s.cachedSessionState(live.ID); ok {
			f.State = domain.AgentState(st.State)
			confident = st.Confidence == confidenceName(pane.High)
		}
		if s.pty != nil {
			if info, err := s.pty.Get(live.ID); err == nil {
				f.Alive = info.Status == ptyruntime.StatusRunning
				f.LastOutput = info.LastOutput
			}
		}
		if f.State == domain.AgentStateIdle && confident && !f.TurnOpen && !live.AgentEnded {
			if screen, ok := s.captureLive(live); ok {
				f.Question = pane.AsksQuestion(screen)
			}
		}
		report := false
		if d.Report != nil {
			md, err := d.Report(ctx, live)
			report = err == nil && coordinator.ValidateReport(md) == nil
		}
		f.Report = report
		f.CIRunning = s.ciRunning(live)

		openItem := s.openLinkingItem(live)
		s.children.mu.Lock()
		m := s.memoOf(live.ID)
		if m.state != f.State || m.since.IsZero() {
			m.state, m.since = f.State, now
		}
		f.StateSince = m.since
		// A hook report of the same state says when it was entered.
		if live.HookState == f.State && !live.HookStateAt.IsZero() && live.HookStateAt.Before(f.StateSince) {
			f.StateSince = live.HookStateAt
		}
		m.report = report
		needPR := !openItem && d.PR != nil && now.Sub(m.prAt) >= childPRTTL
		f.MergedPR = !openItem && m.merged
		s.children.mu.Unlock()

		if needPR {
			pr, err := d.PR(ctx, live)
			s.children.mu.Lock()
			if err != nil {
				log.Printf("child care: pr of %s: %v", live.ID, err)
			} else {
				m.merged, m.prAt = pr.Merged, now
			}
			f.MergedPR = m.merged
			s.children.mu.Unlock()
		}
		return f, nil
	}
}

// ChildSample takes a fresh state sample for the Tracker's Sample.
func (s *Server) ChildSample(ctx context.Context, child domain.Session) (domain.AgentState, error) {
	return s.sampleState(ctx, child).State, nil
}

// ChildLastSent reads the newest child.verdict row for the child on the
// parent's ledger.
func (s *Server) ChildLastSent(ctx context.Context, parentID, childID string) coordinator.Verdict {
	lister, ok := s.repo.(sessionEventLister)
	if !ok {
		return ""
	}
	var last coordinator.Verdict
	var since int64
	for {
		events, err := lister.ListSessionEvents(ctx, parentID, since, eventPageSize)
		if err != nil {
			log.Printf("child care: ledger of %s: %v", parentID, err)
			return last
		}
		for _, ev := range events {
			since = ev.Seq
			if ev.Kind != domain.EventChildVerdict {
				continue
			}
			var p struct {
				Child   string `json:"child"`
				Verdict string `json:"verdict"`
			}
			if json.Unmarshal(ev.Payload, &p) == nil && p.Child == childID {
				last = coordinator.Verdict(p.Verdict)
			}
		}
		if len(events) < eventPageSize {
			return last
		}
	}
}

// ciRunning reports a local CI run of the session, or of any member of a
// workspace session, queued or running.
func (s *Server) ciRunning(sess domain.Session) bool {
	if s.ciLocal == nil || s.ciLocal.d.Runner == nil {
		return false
	}
	r := s.ciLocal.d.Runner
	if r.Running(sess.ID) {
		return true
	}
	for _, m := range sess.Members {
		if r.RunningFor(sess.ID, m.Repo) {
			return true
		}
	}
	return false
}

// linkingItem is the parent's to-do item linking child, nil when none.
func (s *Server) linkingItem(child domain.Session) *domain.TodoItem {
	if s.todos == nil || child.ParentID == "" {
		return nil
	}
	l, err := s.todos.Get(child.ParentID)
	if err != nil {
		return nil
	}
	ref := coordinator.ChildRef(child.ID)
	var best *domain.TodoItem
	for i := range l.Items {
		it := l.Items[i]
		if it.Ref == ref && (best == nil || it.UpdatedAt.After(best.UpdatedAt)) {
			best = &it
		}
	}
	return best
}

func (s *Server) openLinkingItem(child domain.Session) bool {
	it := s.linkingItem(child)
	return it != nil && (it.State == domain.TodoPending || it.State == domain.TodoActive)
}

// careChild reports whether the child-care pass covers sess: a session with
// a parent that is visible or a consult.
func careChild(sess domain.Session) bool {
	return sess.ParentID != "" && (!sess.Role.Hidden() || sess.Role == domain.SessionRoleConsult)
}

// childRow is one session.children entry.
type childRow struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Role       string    `json:"role,omitempty"`
	State      string    `json:"state,omitempty"`
	Verdict    string    `json:"verdict"`
	Reason     string    `json:"reason,omitempty"`
	Since      time.Time `json:"since,omitzero"`
	LastOutput time.Time `json:"last_output,omitzero"`
	Report     bool      `json:"report"`
	PR         string    `json:"pr,omitempty"`
	Todo       string    `json:"todo,omitempty"`
}

// dispatchSessionReads routes the session listing reads.
func (s *Server) dispatchSessionReads(ctx context.Context, req Request) Response {
	switch req.Method {
	case "session.list":
		return s.handleList(ctx, req)
	case "session.get":
		return s.handleGet(ctx, req)
	default:
		return s.handleChildren(ctx, req)
	}
}

// handleChildren answers session.children: every descendant of the target
// the child-care pass covers, with its verdict.
func (s *Server) handleChildren(ctx context.Context, req Request) Response {
	var params struct {
		Session string `json:"session"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return errResp(req.ID, CodeInvalidParams, "invalid params")
		}
	}
	list, err := s.loadSessions(ctx)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	scope, isSession := s.sessionScopeOf(ctx, req)
	if isSession && scope.caller == "" {
		return errResp(req.ID, CodeNeedsOperator, "session.children from a session needs the session's identity")
	}
	root := ""
	switch {
	case params.Session != "":
		target, ok := resolveSession(list, params.Session)
		if !ok {
			return errResp(req.ID, CodeNotFound, "session not found")
		}
		if isSession && target.ID != scope.caller && !scope.descends(target.ID) {
			return errResp(req.ID, CodeSessionScope, "session "+sessionLabel(target)+" is outside this session's tree")
		}
		root = target.ID
	case isSession:
		root = scope.caller
	}

	var picked []domain.Session
	if root == "" {
		for _, sess := range list {
			if careChild(sess) {
				picked = append(picked, sess)
			}
		}
	} else {
		picked = descendantsOf(list, root)
	}
	sort.SliceStable(picked, func(i, j int) bool { return picked[i].CreatedAt.Before(picked[j].CreatedAt) })

	verdicts := s.childVerdicts()
	out := make([]childRow, 0, len(picked))
	for _, sess := range picked {
		out = append(out, s.childRowOf(sess, verdicts))
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "children", "children": out}}
}

// descendantsOf is every session below root the pass covers, recursively,
// with a depth bound against a corrupt parent cycle.
func descendantsOf(list []domain.Session, root string) []domain.Session {
	kids := map[string][]domain.Session{}
	for _, sess := range list {
		if sess.ParentID != "" {
			kids[sess.ParentID] = append(kids[sess.ParentID], sess)
		}
	}
	var out []domain.Session
	seen := map[string]bool{root: true}
	frontier := []string{root}
	for depth := 0; depth < maxProcDepth && len(frontier) > 0; depth++ {
		var next []string
		for _, id := range frontier {
			for _, kid := range kids[id] {
				if seen[kid.ID] {
					continue
				}
				seen[kid.ID] = true
				next = append(next, kid.ID)
				if careChild(kid) {
					out = append(out, kid)
				}
			}
		}
		frontier = next
	}
	return out
}

func (s *Server) childRowOf(sess domain.Session, verdicts map[string]coordinator.ChildVerdict) childRow {
	row := childRow{ID: sess.ID, Name: sess.Name, Role: string(sess.Role), Verdict: string(coordinator.VerdictWorking)}
	if row.Name == "" {
		row.Name = sess.ID
	}
	if v, ok := verdicts[sess.ID]; ok {
		row.Verdict, row.Reason, row.Since = string(v.Verdict), v.Reason, v.Since
	}
	if st, ok := s.cachedSessionState(sess.ID); ok {
		row.State = st.State
	}
	if s.pty != nil {
		if info, err := s.pty.Get(sess.ID); err == nil {
			row.LastOutput = info.LastOutput
		}
	}
	if it := s.linkingItem(sess); it != nil {
		row.Todo = it.ID
	}
	s.children.mu.Lock()
	if m := s.children.memo[sess.ID]; m != nil {
		row.Report = m.report
		if m.merged {
			row.PR = "merged"
		}
	}
	s.children.mu.Unlock()
	return row
}
