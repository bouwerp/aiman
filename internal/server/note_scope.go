package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/handoverchild"
	"github.com/bouwerp/aiman/internal/infra/agent"
)

// noteCaller is who a context.* call comes from (spec 9.1). The zero value
// is the operator.
type noteCaller struct {
	// session is set for a session call with an identity.
	session *domain.Session
	// parent is the hidden helper's or fixer's parent, when it has one.
	parent *domain.Session
	// device is an operator call the gateway marked source: device.
	device bool
}

func (c noteCaller) operator() bool { return c.session == nil }

// helper reports a hidden helper or a fixer: it reads its parent's banks and
// never writes, votes or counts a use.
func (c noteCaller) helper() bool {
	return c.session != nil && (c.session.Role.Hidden() || c.session.Role == domain.SessionRoleFixer)
}

// reader is the session whose banks a read covers: the parent for a helper.
func (c noteCaller) reader() *domain.Session {
	if c.helper() {
		return c.parent
	}
	return c.session
}

// source is the provenance source of a put by this caller.
func (c noteCaller) source() domain.NoteSource {
	switch {
	case c.session != nil:
		return domain.NoteSourceAgent
	case c.device:
		return domain.NoteSourceDevice
	default:
		return domain.NoteSourceOperator
	}
}

// noteCallerOf reads the caller of req. A session's identity comes from the
// holder that owns the connection's PID (as peerIdentity binds it), never
// from the params. A session call with no identity is session_scope.
func (s *Server) noteCallerOf(ctx context.Context, req Request, deviceParam string) (noteCaller, *Response) {
	scope, isSession := s.sessionScopeOf(ctx, req)
	if !isSession {
		return noteCaller{device: deviceParam == string(domain.NoteSourceDevice)}, nil
	}
	id, refused := s.peerIdentity(ctx, req, scope, "notes")
	if refused != nil {
		return noteCaller{}, refused
	}
	sess, ok := s.noteRow(ctx, id, scope.rows)
	if !ok {
		r := errResp(req.ID, CodeSessionScope, req.Method+" needs the calling session's identity")
		return noteCaller{}, &r
	}
	c := noteCaller{session: &sess}
	if c.helper() && sess.ParentID != "" {
		if p, ok := s.noteRow(ctx, sess.ParentID, scope.rows); ok {
			c.parent = &p
		}
	}
	return c, nil
}

// noteRow reads a session row with its workspace members: the repository
// first, since the cached list may predate a members write.
func (s *Server) noteRow(ctx context.Context, id string, rows map[string]domain.Session) (domain.Session, bool) {
	if s.repo != nil {
		if row, err := s.repo.Get(ctx, id); err == nil && row != nil {
			return *row, true
		}
	}
	row, ok := rows[id]
	return row, ok
}

// noteVendor and noteModel are the provenance stamps of spec 3.1.
func noteVendor(sess domain.Session) string { return agent.BaseOf(sess.AgentName) }

func noteModel(sess domain.Session) string {
	if sess.LaunchModel != "" {
		return sess.LaunchModel
	}
	return sess.AgentModel
}

// sessionRepos is a session's repository slugs: its members', else its own.
func sessionRepos(sess domain.Session) []string {
	if sess.IsWorkspace() {
		out := make([]string, 0, len(sess.Members))
		for _, m := range sess.Members {
			out = append(out, m.Repo)
		}
		return out
	}
	if sess.RepoName == "" {
		return nil
	}
	return []string{sess.RepoName}
}

// readerBanks are the banks a session reads, in pack order: its repo banks,
// then its group, then host.
func readerBanks(sess domain.Session) []string {
	var out []string
	for _, slug := range sessionRepos(sess) {
		out = append(out, contextstore.RepoBank(slug))
	}
	if g := strings.TrimSpace(sess.Group); g != "" {
		out = append(out, contextstore.BankOf(domain.ContextNSGroup, g))
	}
	return append(out, "host")
}

// operatorBanks are the banks of an operator read with no reader: the named
// repos, the group, then host.
func operatorBanks(repos []string, group string) []string {
	var out []string
	for _, r := range repos {
		if r = strings.TrimSpace(r); r != "" {
			out = append(out, contextstore.RepoBank(r))
		}
	}
	if g := strings.TrimSpace(group); g != "" {
		out = append(out, contextstore.BankOf(domain.ContextNSGroup, g))
	}
	return append(out, "host")
}

func containsBank(banks []string, bank string) bool {
	for _, b := range banks {
		if b == bank {
			return true
		}
	}
	return false
}

// memberFor is the workspace member that holds path: the path's first
// element equals the member directory's name.
func memberFor(sess domain.Session, path string) (domain.SessionRepo, bool) {
	first, _, _ := strings.Cut(strings.TrimPrefix(path, "./"), "/")
	if first == "" {
		return domain.SessionRepo{}, false
	}
	for _, m := range sess.Members {
		if lastElem(m.WorktreePath) == first {
			return m, true
		}
	}
	return domain.SessionRepo{}, false
}

func lastElem(p string) string {
	p = strings.TrimRight(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// sessionWriteTarget is where a session's put goes (spec 9.2): the
// namespace and key, and the directory whose HEAD stamps sha. A refusal is
// the error code and message.
func sessionWriteTarget(sess domain.Session, repo string, paths []string) (ns, key, dir, code, msg string) {
	repos := sessionRepos(sess)
	repo = strings.TrimSpace(repo)
	if repo != "" {
		for _, r := range repos {
			if strings.EqualFold(r, repo) {
				return domain.ContextNSRepo, strings.ToLower(r), sessionRepoDir(sess, r), "", ""
			}
		}
		return "", "", "", CodeSessionScope, "repo " + repo + " is not this session's"
	}
	if sess.IsWorkspace() {
		m := sess.Members[0]
		if len(paths) > 0 {
			if hit, ok := memberFor(sess, paths[0]); ok {
				m = hit
			}
		}
		return domain.ContextNSRepo, strings.ToLower(m.Repo), m.WorktreePath, "", ""
	}
	if sess.RepoName != "" {
		return domain.ContextNSRepo, strings.ToLower(sess.RepoName), sessionRepoDir(sess, sess.RepoName), "", ""
	}
	if g := strings.TrimSpace(sess.Group); g != "" {
		return domain.ContextNSGroup, g, "", "", ""
	}
	return "", "", "", CodeSessionScope, "this session has no repository and no group to write to"
}

// sessionRepoDir is the checkout of slug in sess.
func sessionRepoDir(sess domain.Session, slug string) string {
	for _, m := range sess.Members {
		if strings.EqualFold(m.Repo, slug) {
			return m.WorktreePath
		}
	}
	if sess.WorktreePath != "" {
		return sess.WorktreePath
	}
	return sess.WorkingDirectory
}

// repoSlugOfBank is owner/name of a repo bank, else "".
func repoSlugOfBank(bank string) string {
	if !strings.HasPrefix(bank, "repo:") {
		return ""
	}
	return contextstore.BankLabel(bank)
}

// putHandoverCandidate stores one handover candidate through the session put path
// (spec 16.1): the worker's repo bank, the worker's taint, redaction, and
// the requested start tier. A worker that is gone keeps the run's repo, group
// and the taint its ledger and cursor still show.
func (s *Server) putHandoverCandidate(ctx context.Context, r handoverchild.NoteRequest) error {
	n := s.notesStore()
	if n == nil {
		return errors.New("context store unavailable")
	}
	worker, ok := s.noteRow(ctx, r.SessionID, nil)
	if !ok {
		worker = domain.Session{ID: r.SessionID, RepoName: r.Repo, Group: r.Group, IssueKey: r.Issue}
	}
	if worker.RepoName == "" && !worker.IsWorkspace() {
		worker.RepoName = r.Repo
	}
	if worker.Group == "" {
		worker.Group = r.Group
	}
	ns, key, dir, _, _ := sessionWriteTarget(worker, r.Repo, nil)
	if ns == "" {
		ns, key = domain.ContextNSHost, "host"
	}
	taint, reasons := s.sessionTaint(ctx, worker)
	issue := r.Issue
	if issue == "" {
		issue = worker.IssueKey
	}
	sum := sha256.Sum256([]byte(r.RunID + "\n" + r.Candidate.Title))
	e := domain.ContextEntry{
		ID: "hov-" + hex.EncodeToString(sum[:8]), Namespace: ns, Key: key,
		Title: r.Candidate.Title, Abstract: r.Candidate.Abstract, Body: r.Candidate.Body,
		Type: r.Candidate.Type, Issue: issue,
	}
	redactions := s.redactNote(&e)
	prov := domain.NoteProvenance{
		Session: worker.ID, Vendor: noteVendor(worker), Model: noteModel(worker), Group: worker.Group,
		Source: r.Source, Taint: taint, TaintReasons: reasons,
	}
	if prov.Source == "" {
		prov.Source = domain.NoteSourceHandover
	}
	if ns == domain.ContextNSRepo {
		prov.Repo = key
		prov.SHA = s.headOf(ctx, dir)
	}
	tier := r.Tier
	if tier == "" {
		tier = domain.NoteTierCold
	}
	_, err := n.Put(ctx, contextstore.PutRequest{Entry: e, Prov: prov, Tier: tier, Redactions: redactions})
	return err
}
