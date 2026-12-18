package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/notify"
	"github.com/bouwerp/aiman/internal/todo"
)

// RepoAttachTimeout bounds one attach: a fetch, a worktree and the files
// around it.
const RepoAttachTimeout = 5 * time.Minute

// maxSessionRepos is the number of repositories one session may work in,
// its own included.
const maxSessionRepos = 8

// RepoAttacher makes and removes attached member worktrees on this host.
type RepoAttacher interface {
	// Reachable reports whether slug names a repository the host can read.
	Reachable(ctx context.Context, slug string) error
	// Attach makes a worktree of spec.Repo on the session's branch. The
	// returned member is not stored.
	Attach(ctx context.Context, sess domain.Session, spec domain.RepoSpec) (domain.SessionRepo, error)
	// Remove removes an attached member's worktree.
	Remove(ctx context.Context, sess domain.Session, m domain.SessionRepo) error
}

// repoAttachState is the server's attach bookkeeping: the attacher, the
// background attaches, the base each pending request named, and one lock
// that keeps two attaches from computing the same member order.
type repoAttachState struct {
	attacher RepoAttacher
	wg       sync.WaitGroup
	mu       sync.Mutex // serialises attachRepo
	pendMu   sync.Mutex
	pending  map[string]domain.RepoSpec // session id + "\x00" + lower slug
}

// SetRepoAttacher wires the host's attacher. Without one, repo.attach and
// repo.approve answer unavailable.
func (s *Server) SetRepoAttacher(a RepoAttacher) { s.repoAttach.attacher = a }

// WaitRepoAttach waits for background attaches (tests and shutdown).
func (s *Server) WaitRepoAttach() { s.repoAttach.wg.Wait() }

func (st *repoAttachState) remember(id string, spec domain.RepoSpec) {
	st.pendMu.Lock()
	defer st.pendMu.Unlock()
	if st.pending == nil {
		st.pending = map[string]domain.RepoSpec{}
	}
	st.pending[id+"\x00"+strings.ToLower(spec.Repo)] = spec
}

// take returns the spec a request named for slug, else slug alone.
func (st *repoAttachState) take(id, slug string) domain.RepoSpec {
	st.pendMu.Lock()
	defer st.pendMu.Unlock()
	k := id + "\x00" + strings.ToLower(slug)
	if spec, ok := st.pending[k]; ok {
		delete(st.pending, k)
		return spec
	}
	return domain.RepoSpec{Repo: slug}
}

func (s *Server) dispatchRepoAttach(ctx context.Context, req Request) Response {
	switch req.Method {
	case "repo.attach":
		return s.handleRepoAttach(ctx, req)
	case "repo.approve":
		return s.handleRepoApprove(ctx, req)
	default:
		return s.handleRepoRefuse(ctx, req)
	}
}

type repoAttachParams struct {
	Session string `json:"session"`
	ID      string `json:"id"`
	Repo    string `json:"repo"`
	Base    string `json:"base"`
}

func repoAttachResult(state, session, repo string) map[string]any {
	return map[string]any{"type": "repo_attach", "state": state, "session": session, "repo": repo}
}

// handleRepoAttach is a session's request, which opens the gate, or the
// operator's attach, which runs inside the call.
func (s *Server) handleRepoAttach(ctx context.Context, req Request) Response {
	var p repoAttachParams
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, CodeInvalidParams, err.Error())
		}
	}
	p.Repo, p.Base = strings.TrimSpace(p.Repo), strings.TrimSpace(p.Base)
	if err := validRepoSlug(p.Repo); err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	if p.Base != "" {
		if err := domain.ValidBranchName(p.Base); err != nil {
			return errResp(req.ID, CodeInvalidParams, "base: "+err.Error())
		}
	}
	if s.repoAttach.attacher == nil || s.repo == nil {
		return errResp(req.ID, CodeUnavailable, "this host cannot attach repositories")
	}
	scope, fromSession := s.sessionScopeOf(ctx, req)
	target := strings.TrimSpace(p.Session)
	if target == "" {
		target = strings.TrimSpace(p.ID)
	}
	if target == "" && fromSession {
		target = scope.caller
	}
	if target == "" {
		return errResp(req.ID, CodeInvalidParams, "session is required")
	}
	list, err := s.loadSessions(ctx)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	sess, ok := resolveSession(list, target)
	if !ok {
		return errResp(req.ID, CodeNotFound, "session not found")
	}
	if fromSession && (scope.caller == "" || scope.caller != sess.ID) {
		return scopeRefusal(req.ID, scope, "session "+sess.ID)
	}
	// The list may be a cached read; the members decide the cap and the clash.
	if fresh, err := s.repo.Get(ctx, sess.ID); err == nil && fresh != nil {
		sess.Members = fresh.Members
	}
	if resp, bad := s.checkAttachable(req, sess, p.Repo); bad {
		return resp
	}
	if err := s.repoAttach.attacher.Reachable(ctx, p.Repo); err != nil {
		return errResp(req.ID, CodeRepoUnreachable, fmt.Sprintf("%s is not reachable: %v", p.Repo, err))
	}
	spec := domain.RepoSpec{Repo: p.Repo, Base: p.Base}
	s.appendEvent(ctx, sess.ID, actorFor(fromSession), domain.EventRepoAttachRequested, map[string]any{"repo": p.Repo, "base": p.Base})

	if !fromSession {
		// The operator's call is the approval: an open gate for the repo is
		// settled with it.
		s.closeRepoGate(sess, p.Repo)
		return s.runOperatorAttach(ctx, req, sess.ID, spec)
	}
	return s.openRepoGate(ctx, req, sess, spec)
}

// checkAttachable is checks 3 to 7 of the contract, on the stored row.
func (s *Server) checkAttachable(req Request, sess domain.Session, repo string) (Response, bool) {
	switch {
	case sess.IsLegacyTmux():
		return legacyTerminalResp(req.ID, sess), true
	case sess.Role.Hidden() || sess.FixPR != "":
		return errResp(req.ID, CodeInvalidParams, "a helper or fixer session cannot attach a repository"), true
	case sess.AgentEnded:
		return errResp(req.ID, CodeInvalidParams, "the session's agent has ended"), true
	case sess.Branch == "":
		return errResp(req.ID, CodeInvalidParams, "the session has no branch"), true
	}
	repos := sess.Repos()
	for _, r := range repos {
		if strings.EqualFold(r, repo) {
			return errResp(req.ID, CodeInvalidParams, repo+" is already a repository of this session"), true
		}
	}
	if len(repos) >= maxSessionRepos {
		return errResp(req.ID, CodeInvalidParams, fmt.Sprintf("a session works in at most %d repositories", maxSessionRepos)), true
	}
	return Response{}, false
}

func actorFor(fromSession bool) domain.EventActor {
	if fromSession {
		return domain.EventActorAgent
	}
	return domain.EventActorUser
}

// openRepoGate adds (or finds) the gate, notifies the operator and answers
// pending.
func (s *Server) openRepoGate(ctx context.Context, req Request, sess domain.Session, spec domain.RepoSpec) Response {
	if s.todos == nil {
		return errResp(req.ID, CodeUnavailable, "to-do lists are not enabled on this host")
	}
	ref := todo.RepoGateRef(spec.Repo)
	var id string
	var added bool
	list, err := s.mutateQuiet(sess, func(l *domain.TodoList) error {
		added = todo.AddRepoGate(l, spec.Repo)
		return nil
	})
	if err != nil {
		return todoErrResp(req.ID, err)
	}
	for _, it := range list.Items {
		if it.Ref == ref {
			id = it.ID
		}
	}
	if added {
		s.repoAttach.remember(sess.ID, spec)
		s.notifyRepoAttach(ctx, sess, spec.Repo)
	}
	out := repoAttachResult("pending", sess.ID, spec.Repo)
	out["todo"] = id
	return Response{ID: req.ID, Result: out}
}

func (s *Server) notifyRepoAttach(ctx context.Context, sess domain.Session, repo string) {
	rec := s.NotifyRecorder()
	if rec == nil {
		return
	}
	name := sess.Name
	if name == "" {
		name = sess.ID
	}
	label := notify.Label(sess.IssueKey, sess.Name, sess.ID)
	if err := rec.Emit(ctx, sess.ID, label, domain.NotifyRepoAttach, fmt.Sprintf("%s asks to attach %s", name, repo)); err != nil {
		log.Printf("repo attach: notify: %v", err)
	}
}

// closeRepoGate marks the session's open gate for repo done. It reports
// whether there was one.
func (s *Server) closeRepoGate(sess domain.Session, repo string) bool {
	if s.todos == nil {
		return false
	}
	ref := todo.RepoGateRef(repo)
	closed := false
	if _, err := s.mutateQuiet(sess, func(l *domain.TodoList) error {
		for i := range l.Items {
			if l.Items[i].Ref == ref && (l.Items[i].State == domain.TodoPending || l.Items[i].State == domain.TodoActive) {
				l.Items[i].State = domain.TodoDone
				closed = true
			}
		}
		return nil
	}); err != nil {
		log.Printf("repo attach: close gate on %s: %v", sess.ID, err)
	}
	return closed
}

// runOperatorAttach attaches inside the call and answers attached.
func (s *Server) runOperatorAttach(ctx context.Context, req Request, id string, spec domain.RepoSpec) Response {
	ctx, cancel := context.WithTimeout(ctx, RepoAttachTimeout)
	defer cancel()
	member, err := s.attachRepo(ctx, id, spec)
	if err != nil {
		if strings.Contains(err.Error(), "WORKTREE_EXISTS") {
			return errResp(req.ID, CodeWorktreeExists, err.Error())
		}
		return errResp(req.ID, CodeCreateFailed, err.Error())
	}
	out := repoAttachResult("attached", id, spec.Repo)
	out["member"] = SessionRepoInfo{Repo: member.Repo, Branch: member.Branch, BaseBranch: member.BaseBranch, WorktreePath: member.WorktreePath}
	return Response{ID: req.ID, Result: out}
}

// handleRepoApprove closes the gate as the operator and attaches.
func (s *Server) handleRepoApprove(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "only the operator may approve attaching a repository")
	}
	sess, repo, fail, ok := s.operatorGateTarget(ctx, req)
	if !ok {
		return fail
	}
	if s.repoAttach.attacher == nil {
		return errResp(req.ID, CodeUnavailable, "this host cannot attach repositories")
	}
	if !s.closeRepoGate(sess, repo) {
		return errResp(req.ID, CodeInvalidParams, "no open gate for "+repo+" on this session")
	}
	return s.runOperatorAttach(ctx, req, sess.ID, s.repoAttach.take(sess.ID, repo))
}

// handleRepoRefuse drops the gate.
func (s *Server) handleRepoRefuse(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "only the operator may refuse attaching a repository")
	}
	sess, repo, fail, ok := s.operatorGateTarget(ctx, req)
	if !ok {
		return fail
	}
	ref := todo.RepoGateRef(repo)
	dropped := false
	if s.todos != nil {
		if _, err := s.mutateQuiet(sess, func(l *domain.TodoList) error {
			for i := range l.Items {
				if l.Items[i].Ref == ref && (l.Items[i].State == domain.TodoPending || l.Items[i].State == domain.TodoActive) {
					l.Items[i].State = domain.TodoDropped
					dropped = true
				}
			}
			return nil
		}); err != nil {
			return todoErrResp(req.ID, err)
		}
	}
	if !dropped {
		return errResp(req.ID, CodeInvalidParams, "no open gate for "+repo+" on this session")
	}
	s.repoAttach.take(sess.ID, repo)
	s.appendEvent(ctx, sess.ID, domain.EventActorUser, domain.EventRepoAttachRefused, map[string]any{"repo": repo})
	return Response{ID: req.ID, Result: repoAttachResult("refused", sess.ID, repo)}
}

// operatorGateTarget reads session and repo of repo.approve and repo.refuse.
func (s *Server) operatorGateTarget(ctx context.Context, req Request) (domain.Session, string, Response, bool) {
	var p repoAttachParams
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return domain.Session{}, "", errResp(req.ID, CodeInvalidParams, err.Error()), false
		}
	}
	p.Repo = strings.TrimSpace(p.Repo)
	if err := validRepoSlug(p.Repo); err != nil {
		return domain.Session{}, "", errResp(req.ID, CodeInvalidParams, err.Error()), false
	}
	target := strings.TrimSpace(p.Session)
	if target == "" {
		target = strings.TrimSpace(p.ID)
	}
	if target == "" {
		return domain.Session{}, "", errResp(req.ID, CodeInvalidParams, "session is required"), false
	}
	list, err := s.loadSessions(ctx)
	if err != nil {
		return domain.Session{}, "", errResp(req.ID, CodeInvalidParams, err.Error()), false
	}
	sess, ok := resolveSession(list, target)
	if !ok {
		return domain.Session{}, "", errResp(req.ID, CodeNotFound, "session not found"), false
	}
	return sess, p.Repo, Response{}, true
}

// approveClosedRepoGates attaches, as the operator, the repositories whose
// gates the operator closed in the TUI. It runs in the background: an attach
// takes longer than a to-do write.
func (s *Server) approveClosedRepoGates(sess domain.Session, slugs []string) {
	if s.repoAttach.attacher == nil || len(slugs) == 0 {
		return
	}
	s.repoAttach.wg.Add(1)
	go func() {
		defer s.repoAttach.wg.Done()
		for _, slug := range slugs {
			spec := s.repoAttach.take(sess.ID, slug)
			ctx, cancel := context.WithTimeout(context.Background(), RepoAttachTimeout)
			if _, err := s.attachRepo(ctx, sess.ID, spec); err != nil {
				log.Printf("repo attach: %s on %s: %v", spec.Repo, sess.ID, err)
			}
			cancel()
		}
	}()
}

// refuseDroppedRepoGates records the operator dropping repo gates by hand.
func (s *Server) refuseDroppedRepoGates(ctx context.Context, sess domain.Session, slugs []string) {
	for _, slug := range slugs {
		s.repoAttach.take(sess.ID, slug)
		s.appendEvent(ctx, sess.ID, domain.EventActorUser, domain.EventRepoAttachRefused, map[string]any{"repo": slug})
	}
}

// attachFailed records and steers a failed attach.
func (s *Server) attachFailed(ctx context.Context, id, repo string, err error) {
	s.appendEvent(ctx, id, domain.EventActorAiman, domain.EventRepoAttachFailed, map[string]any{"repo": repo, "reason": err.Error()})
	s.steerAiman(id, fmt.Sprintf("[aiman] attaching %s failed: %s.", repo, strings.TrimSuffix(err.Error(), ".")))
}

func (s *Server) steerAiman(id, text string) {
	if s.steer != nil {
		s.steer.Enqueue(SteerNote{SessionID: id, Author: domain.AuthorAiman, Text: text})
	}
}

var errAttachGone = errors.New("the session is gone")

// attachRepo is the attach both paths run: re-read the row, make the
// worktree, re-read the row again, store the member and tell the session.
// A worktree with no member to hold it is removed before it returns.
func (s *Server) attachRepo(ctx context.Context, id string, spec domain.RepoSpec) (domain.SessionRepo, error) {
	st := &s.repoAttach
	st.mu.Lock()
	defer st.mu.Unlock()
	fail := func(err error) error {
		s.attachFailed(context.WithoutCancel(ctx), id, spec.Repo, err)
		return err
	}

	sessPtr, err := s.repo.Get(ctx, id)
	if err != nil || sessPtr == nil {
		return domain.SessionRepo{}, fmt.Errorf("%w: %v", errAttachGone, err)
	}
	sess := *sessPtr
	if sess.AgentEnded {
		return domain.SessionRepo{}, errors.New("the session's agent has ended")
	}
	for _, r := range sess.Repos() {
		if strings.EqualFold(r, spec.Repo) {
			return domain.SessionRepo{}, errors.New(spec.Repo + " is already a repository of this session")
		}
	}
	if len(sess.Repos()) >= maxSessionRepos {
		return domain.SessionRepo{}, fmt.Errorf("a session works in at most %d repositories", maxSessionRepos)
	}
	member, err := st.attacher.Attach(ctx, sess, spec)
	if err != nil {
		return domain.SessionRepo{}, fail(err)
	}
	// The worktree exists. Whatever stops here removes it.
	undo := func(reason error) error {
		if rerr := st.attacher.Remove(context.WithoutCancel(ctx), sess, member); rerr != nil {
			log.Printf("repo attach: remove %s of %s: %v", member.Repo, id, rerr)
		}
		return domain.SessionRepo{}, fail(reason)
	}
	curPtr, err := s.repo.Get(ctx, id)
	if err != nil || curPtr == nil {
		return domain.SessionRepo{}, undo(fmt.Errorf("%w: %v", errAttachGone, err))
	}
	cur := *curPtr
	for _, r := range cur.Repos() {
		if strings.EqualFold(r, spec.Repo) {
			return domain.SessionRepo{}, undo(errors.New(spec.Repo + " became a repository of this session meanwhile"))
		}
	}
	setter, ok := s.repo.(sessionReposSetter)
	if !ok {
		return domain.SessionRepo{}, undo(errors.New("this host cannot store session repositories"))
	}
	member.Ord = len(cur.Members)
	cur.Members = append(cur.Members, member)
	if err := setter.SetSessionRepos(ctx, id, cur.Members); err != nil {
		return domain.SessionRepo{}, undo(err)
	}
	s.sessList.invalidate()
	s.publishSessionRow(ctx, id)
	s.appendEvent(ctx, id, domain.EventActorAiman, domain.EventRepoAttached, map[string]any{"repo": member.Repo, "branch": member.Branch, "path": member.WorktreePath})
	s.steerAiman(id, fmt.Sprintf("[aiman] repository %s is attached at %s on branch %s. Read its CLAUDE.md or AGENTS.md first. Push with git -C %s push; open its PR with gh -R %s pr create; run its CI with aiman ci local --repo %s.",
		member.Repo, member.WorktreePath, member.Branch, member.WorktreePath, member.Repo, member.Repo))
	return member, nil
}

// publishSessionRow announces a session row again so clients see its repos.
func (s *Server) publishSessionRow(ctx context.Context, id string) {
	list, err := s.loadSessions(ctx)
	if err != nil {
		return
	}
	for _, sess := range list {
		if sess.ID == id {
			info := sessionInfo(sess, "")
			s.hub.Publish(SessionEvent{Type: "session_created", ID: id, Status: string(sess.Status), Session: &info})
			return
		}
	}
}
