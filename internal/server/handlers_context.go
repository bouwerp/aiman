package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/memory"
	"github.com/bouwerp/aiman/internal/redact"
)

// Error codes of the context.* methods (spec 12).
const (
	CodeSupersedeRefused = "supersede_refused"
	CodeHotFull          = "hot_full"
	CodeForgotten        = "forgotten"
)

// Size limits of a note (spec 3.1). The operator's title has no limit.
const (
	noteTitleRunes        = 100
	noteSessionBodyBytes  = 2048
	noteOperatorBodyBytes = 16384
	// findOpenWindow is how long a find's hits make a get a find_open use.
	findOpenWindow = 10 * time.Minute
)

// The file a pack is written to, and where it answered from.
const (
	memoryPackFile    = ".aiman_memory.md"
	contextPackSource = "notes"
)

type ContextNote struct {
	ID         string   `json:"id"`
	Namespace  string   `json:"ns"`
	Key        string   `json:"key"`
	Title      string   `json:"title"`
	Abstract   string   `json:"abstract"`
	Type       string   `json:"type,omitempty"`
	Supersedes string   `json:"supersedes,omitempty"`
	ValidUntil string   `json:"valid_until,omitempty"`
	Author     string   `json:"author,omitempty"`
	Verified   bool     `json:"verified,omitempty"`
	VerifiedAt string   `json:"verified_at,omitempty"`
	Source     string   `json:"source,omitempty"`
	SourceHash string   `json:"source_hash,omitempty"`
	Confidence string   `json:"confidence,omitempty"`
	Evidence   string   `json:"evidence,omitempty"`
	Body       string   `json:"body,omitempty"`
	Paths      []string `json:"paths,omitempty"`
	Symbols    []string `json:"symbols,omitempty"`
	Issue      string   `json:"issue,omitempty"`
	Session    string   `json:"session,omitempty"`
	Created    string   `json:"created,omitempty"`
}

func contextNote(e domain.ContextEntry, body bool) ContextNote {
	n := ContextNote{
		ID:         e.ID,
		Namespace:  e.Namespace,
		Key:        e.Key,
		Title:      e.Title,
		Abstract:   e.Abstract,
		Type:       string(e.Type),
		Supersedes: e.Supersedes,
		Author:     string(e.Author),
		Verified:   e.Verified,
		Source:     e.Source,
		SourceHash: e.SourceHash,
		Confidence: string(e.Confidence),
		Evidence:   e.Evidence,
		Paths:      e.Paths,
		Symbols:    e.Symbols,
		Issue:      e.Issue,
		Session:    e.SessionID,
	}
	if !e.ValidUntil.IsZero() {
		n.ValidUntil = e.ValidUntil.UTC().Format(time.RFC3339)
	}
	if !e.VerifiedAt.IsZero() {
		n.VerifiedAt = e.VerifiedAt.UTC().Format(time.RFC3339)
	}
	if !e.CreatedAt.IsZero() {
		n.Created = e.CreatedAt.UTC().Format(time.RFC3339)
	}
	if e.Namespace == domain.ContextNSRepo {
		n.Key = noteRepoSlug(e.Key)
	}
	if body {
		n.Body = e.Body
	}
	return n
}

// SetNotes sets the note store. Its files are also the context store that
// handovers and verify read.
func (s *Server) SetNotes(n *contextstore.Notes) {
	s.notesMu.Lock()
	s.notes = n
	s.notesMu.Unlock()
	if n != nil {
		s.ctxStore = n.Files()
		s.SetHandoverNotePutter(s.putHandoverCandidate)
	}
}

// SetContextHome is the home directory context.import collects from.
func (s *Server) SetContextHome(home string) {
	s.notesMu.Lock()
	s.contextHome = home
	s.notesMu.Unlock()
}

// SetMemoryInjection is memory.enabled: off, context.pack answers no text.
func (s *Server) SetMemoryInjection(on bool) { s.injectionOff.Store(!on) }

func (s *Server) notesStore() *contextstore.Notes {
	s.notesMu.Lock()
	defer s.notesMu.Unlock()
	return s.notes
}

func (s *Server) requireNotes(id string) (*contextstore.Notes, *Response) {
	n := s.notesStore()
	if n == nil {
		r := errResp(id, CodeInvalidParams, "context store unavailable")
		return nil, &r
	}
	return n, nil
}

// noteErr maps a note store error to its code (spec 12).
func noteErr(id string, err error) Response {
	switch {
	case errors.Is(err, contextstore.ErrNotFound):
		return errResp(id, CodeNotFound, err.Error())
	case errors.Is(err, contextstore.ErrForgotten):
		return errResp(id, CodeForgotten, err.Error())
	case errors.Is(err, contextstore.ErrSupersedeRefused):
		return errResp(id, CodeSupersedeRefused, err.Error())
	case errors.Is(err, contextstore.ErrHotFull):
		return errResp(id, CodeHotFull, err.Error())
	default:
		return errResp(id, CodeInvalidParams, err.Error())
	}
}

type contextPutParams struct {
	ID         string   `json:"id"`
	NS         string   `json:"ns"`
	Key        string   `json:"key"`
	Host       bool     `json:"host"`
	Title      string   `json:"title"`
	Abstract   string   `json:"abstract"`
	Body       string   `json:"body"`
	Paths      []string `json:"paths"`
	Symbols    []string `json:"symbols"`
	Issue      string   `json:"issue"`
	Session    string   `json:"session"`
	Group      string   `json:"group"`
	Repo       string   `json:"repo"`
	Type       string   `json:"type"`
	Supersedes string   `json:"supersedes"`
	ValidUntil string   `json:"valid_until"`
	Tier       string   `json:"tier"`
	Source     string   `json:"source"`
}

// notePut is one put after the caller's rules applied.
type notePut struct {
	entry domain.ContextEntry
	prov  domain.NoteProvenance
	tier  domain.NoteTier
}

func (s *Server) handleContextPut(ctx context.Context, req Request) Response {
	n, fail := s.requireNotes(req.ID)
	if fail != nil {
		return *fail
	}
	var p contextPutParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	c, refused := s.noteCallerOf(ctx, req, p.Source)
	if refused != nil {
		return *refused
	}
	typ, ok := domain.ParseContextType(p.Type)
	if !ok {
		return errResp(req.ID, CodeInvalidParams, fmt.Sprintf("invalid type %q", p.Type))
	}
	validUntil, err := domain.ParseContextValidUntil(p.ValidUntil, time.Now())
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	var put notePut
	if c.operator() {
		put, refused = s.operatorPut(ctx, req, c, p)
	} else {
		put, refused = s.sessionPut(ctx, req, c, p)
	}
	if refused != nil {
		return *refused
	}
	if msg := noteSizeError(c, p.Title, p.Body); msg != "" {
		return errResp(req.ID, CodeInvalidParams, msg)
	}
	put.entry.Type = typ
	put.entry.ValidUntil = validUntil
	put.entry.Paths, put.entry.Symbols = p.Paths, p.Symbols
	put.entry.Supersedes = strings.TrimSpace(p.Supersedes)
	put.entry.Title, put.entry.Body, put.entry.Abstract = p.Title, p.Body, ""
	if c.operator() && !c.device {
		put.entry.Abstract = p.Abstract
	}
	redactions := s.redactNote(&put.entry)
	if put.entry.Supersedes != "" && !c.operator() {
		if r := s.supersedeScope(ctx, req, n, *c.session, put.entry.Supersedes); r != nil {
			return *r
		}
	}
	res, err := n.Put(ctx, contextstore.PutRequest{Entry: put.entry, Prov: put.prov, Tier: put.tier, Redactions: redactions})
	if err != nil {
		return noteErr(req.ID, err)
	}
	out := map[string]any{
		"type":       "context_put",
		"id":         res.Entry.ID,
		"note":       contextNote(res.Entry, true),
		"tier":       string(res.Tier),
		"taint":      string(res.Prov.Taint),
		"redactions": res.Redactions,
	}
	if res.Dedup {
		out["dedup"] = true
	}
	if res.Superseded != "" {
		out["superseded"] = res.Superseded
	}
	if len(res.Similar) > 0 {
		sim := append([]string(nil), res.Similar...)
		sort.Strings(sim)
		out["similar"] = sim
	}
	return Response{ID: req.ID, Result: out}
}

// noteSizeError is the caller's title and body limit, or "".
func noteSizeError(c noteCaller, title, body string) string {
	limit := noteOperatorBodyBytes
	if !c.operator() {
		limit = noteSessionBodyBytes
	}
	if len(body) > limit {
		return fmt.Sprintf("body is %d bytes, at most %d", len(body), limit)
	}
	if (!c.operator() || c.device) && utf8.RuneCountInString(title) > noteTitleRunes {
		return fmt.Sprintf("title is longer than %d characters", noteTitleRunes)
	}
	return ""
}

// sessionPut stamps a session's put (spec 3.1, 9.2). Serve fields in the
// params are ignored.
func (s *Server) sessionPut(ctx context.Context, req Request, c noteCaller, p contextPutParams) (notePut, *Response) {
	refuse := func(code, msg string) (notePut, *Response) {
		r := errResp(req.ID, code, msg)
		return notePut{}, &r
	}
	sess := *c.session
	if c.helper() {
		return refuse(CodeSessionScope, "a hidden helper or fixer cannot write notes")
	}
	if p.Host || strings.EqualFold(strings.TrimSpace(p.NS), domain.ContextNSHost) {
		return refuse(CodeNeedsOperator, "host notes are the operator's")
	}
	ns, key, dir, code, msg := sessionWriteTarget(sess, p.Repo, p.Paths)
	if code != "" {
		return refuse(code, msg)
	}
	group := sess.Group
	if g := strings.TrimSpace(p.Group); g != "" {
		group = g
	}
	issue := strings.TrimSpace(p.Issue)
	if issue == "" {
		issue = sess.IssueKey
	}
	taint, reasons := s.sessionTaint(ctx, sess)
	prov := domain.NoteProvenance{
		Session: sess.ID, Vendor: noteVendor(sess), Model: noteModel(sess), Group: group,
		Source: domain.NoteSourceAgent, Taint: taint, TaintReasons: reasons,
	}
	if ns == domain.ContextNSRepo {
		prov.Repo = key
		prov.SHA = s.headOf(ctx, dir)
	}
	return notePut{entry: domain.ContextEntry{Namespace: ns, Key: key, Issue: issue}, prov: prov}, nil
}

// operatorPut is an operator's or a device's put: any namespace, clean.
func (s *Server) operatorPut(ctx context.Context, req Request, c noteCaller, p contextPutParams) (notePut, *Response) {
	ns, key := strings.ToLower(strings.TrimSpace(p.NS)), strings.TrimSpace(p.Key)
	switch {
	case ns != "":
	case p.Host:
		ns = domain.ContextNSHost
	case strings.TrimSpace(p.Repo) != "":
		ns, key = domain.ContextNSRepo, strings.TrimSpace(p.Repo)
	case strings.TrimSpace(p.Group) != "":
		ns, key = domain.ContextNSGroup, strings.TrimSpace(p.Group)
	default:
		r := errResp(req.ID, CodeInvalidParams, "ns, repo, group or host is required")
		return notePut{}, &r
	}
	if ns == domain.ContextNSHost && key == "" {
		key = "host"
	}
	if ns == domain.ContextNSRepo {
		key = strings.ToLower(key)
	}
	prov := domain.NoteProvenance{Source: c.source(), Taint: domain.NoteTaintClean, Group: strings.TrimSpace(p.Group)}
	put := notePut{entry: domain.ContextEntry{Namespace: ns, Key: key, Issue: strings.TrimSpace(p.Issue)}}
	if !c.device {
		put.entry.ID = strings.TrimSpace(p.ID)
		prov.Session = strings.TrimSpace(p.Session)
		put.tier = domain.NoteTier(strings.ToLower(strings.TrimSpace(p.Tier)))
	}
	if ns == domain.ContextNSRepo {
		prov.Repo = noteRepoSlug(key)
		prov.SHA = s.cloneHead(ctx, prov.Repo)
	}
	put.prov = prov
	return put, nil
}

// redactNote masks secrets in title and body and returns how many spans it
// masked.
func (s *Server) redactNote(e *domain.ContextEntry) int {
	exact := s.exactRedactions()
	title, nt := redact.Lines([]string{e.Title}, exact)
	body, nb := redact.Lines(strings.Split(e.Body, "\n"), exact)
	e.Title = strings.Join(title, " ")
	e.Body = strings.Join(body, "\n")
	return nt + nb
}

// writeBanks are the banks a session may write: its repo banks, else its
// group's.
func writeBanks(sess domain.Session) []string {
	var out []string
	for _, slug := range sessionRepos(sess) {
		out = append(out, contextstore.RepoBank(slug))
	}
	if len(out) == 0 && strings.TrimSpace(sess.Group) != "" {
		out = append(out, contextstore.BankOf(domain.ContextNSGroup, sess.Group))
	}
	return out
}

// supersedeScope refuses a session's supersede of a note outside its write
// scope, and answers not_found for no such note.
func (s *Server) supersedeScope(ctx context.Context, req Request, n *contextstore.Notes, sess domain.Session, id string) *Response {
	old, err := n.Note(ctx, id)
	if err != nil {
		r := noteErr(req.ID, err)
		return &r
	}
	if !containsBank(writeBanks(sess), old.Tier.Bank) {
		r := errResp(req.ID, CodeSessionScope, "note "+old.Entry.ID+" is outside this session's banks")
		return &r
	}
	return nil
}

func decodeIDParam(req Request) (string, *Response) {
	var p struct {
		ID string `json:"id"`
	}
	if len(req.Params) > 0 {
		_ = json.Unmarshal(req.Params, &p)
	}
	if strings.TrimSpace(p.ID) == "" {
		r := errResp(req.ID, CodeInvalidParams, "id is required")
		return "", &r
	}
	return strings.TrimSpace(p.ID), nil
}

func (s *Server) handleContextGet(ctx context.Context, req Request) Response {
	n, fail := s.requireNotes(req.ID)
	if fail != nil {
		return *fail
	}
	id, bad := decodeIDParam(req)
	if bad != nil {
		return *bad
	}
	c, refused := s.noteCallerOf(ctx, req, "")
	if refused != nil {
		return *refused
	}
	note, err := n.Note(ctx, id)
	if err != nil {
		return noteErr(req.ID, err)
	}
	if !c.operator() {
		full := note.Entry.ID
		if !c.helper() {
			kind := contextstore.UseGet
			if s.foundRecently(c.session.ID, full) {
				kind = contextstore.UseFindOpen
			}
			if _, err := n.Use(ctx, full, kind); err != nil {
				log.Printf("notes: use of %s: %v", full, err)
			}
		}
		if note.Prov.Taint != domain.NoteTaintClean && note.Prov.Taint != "" {
			s.appendEvent(ctx, c.session.ID, domain.EventActorAgent, domain.EventContextDelivered,
				map[string]any{"id": full, "taint": string(note.Prov.Taint)})
		}
		if fresh, err := n.Note(ctx, full); err == nil {
			note = fresh
		}
	}
	return Response{ID: req.ID, Result: map[string]any{
		"type":       "context_note",
		"note":       contextNote(note.Entry, true),
		"provenance": note.Prov,
		"anchors":    note.Anchor,
		"tier":       note.Tier,
	}}
}

// foundRecently reports whether session's context.find returned id in the
// last findOpenWindow.
func (s *Server) foundRecently(session, id string) bool {
	s.notesMu.Lock()
	defer s.notesMu.Unlock()
	at, ok := s.findSeen[session][id]
	return ok && time.Since(at) <= findOpenWindow
}

func (s *Server) rememberFound(session string, hits []domain.ContextHit) {
	s.notesMu.Lock()
	defer s.notesMu.Unlock()
	if s.findSeen == nil {
		s.findSeen = map[string]map[string]time.Time{}
	}
	now := time.Now()
	seen := s.findSeen[session]
	if seen == nil {
		seen = map[string]time.Time{}
		s.findSeen[session] = seen
	}
	for id, at := range seen {
		if now.Sub(at) > findOpenWindow {
			delete(seen, id)
		}
	}
	for _, h := range hits {
		seen[h.ID] = now
	}
}

func (s *Server) handleContextList(ctx context.Context, req Request) Response {
	n, fail := s.requireNotes(req.ID)
	if fail != nil {
		return *fail
	}
	var p struct {
		NS    string `json:"ns"`
		Key   string `json:"key"`
		Text  string `json:"text"`
		Limit int    `json:"limit"`
		Group string `json:"group"`
		Repo  string `json:"repo"`
	}
	if len(req.Params) > 0 {
		_ = json.Unmarshal(req.Params, &p)
	}
	q := domain.ContextQuery{Namespace: p.NS, Key: p.Key, Text: p.Text, Limit: p.Limit}
	if q.Namespace == "" && strings.TrimSpace(p.Group) != "" {
		q.Namespace, q.Key = domain.ContextNSGroup, p.Group
	}
	if q.Namespace == "" && strings.TrimSpace(p.Repo) != "" {
		q.Namespace, q.Key = domain.ContextNSRepo, p.Repo
	}
	list, err := n.Files().List(ctx, q)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	notes := make([]ContextNote, 0, len(list))
	for _, e := range list {
		notes = append(notes, contextNote(e, false))
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "context_list", "notes": notes}}
}

func (s *Server) handleContextFind(ctx context.Context, req Request) Response {
	n, fail := s.requireNotes(req.ID)
	if fail != nil {
		return *fail
	}
	var p struct {
		Text     string `json:"text"`
		Repo     string `json:"repo"`
		Limit    int    `json:"limit"`
		Episodes bool   `json:"episodes"`
		Archive  bool   `json:"archive"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, CodeInvalidParams, err.Error())
		}
	}
	c, refused := s.noteCallerOf(ctx, req, "")
	if refused != nil {
		return *refused
	}
	fr := contextstore.FindRequest{Text: p.Text, Limit: p.Limit, Episodes: p.Episodes, Archive: p.Archive}
	switch {
	case !c.operator():
		reader := c.reader()
		if reader == nil {
			reader = c.session
		}
		fr.Banks = readerBanks(*reader)
	case strings.TrimSpace(p.Repo) != "":
		fr.Banks = []string{contextstore.RepoBank(p.Repo)}
	}
	hits, err := n.Find(ctx, fr)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	if hits == nil {
		hits = []domain.ContextHit{}
	}
	if !c.operator() && !c.helper() {
		s.rememberFound(c.session.ID, hits)
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "context_find", "hits": hits}}
}

func (s *Server) handleContextVote(ctx context.Context, req Request) Response {
	n, fail := s.requireNotes(req.ID)
	if fail != nil {
		return *fail
	}
	var p struct {
		ID     string `json:"id"`
		Up     bool   `json:"up"`
		Source string `json:"source"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.ID) == "" {
		return errResp(req.ID, CodeInvalidParams, "id is required")
	}
	c, refused := s.noteCallerOf(ctx, req, p.Source)
	if refused != nil {
		return *refused
	}
	note, err := n.Note(ctx, p.ID)
	if err != nil {
		return noteErr(req.ID, err)
	}
	if r := sessionNoteScope(req, c, note); r != nil {
		return *r
	}
	tier, err := n.Vote(ctx, note.Entry.ID, p.Up, c.device)
	if err != nil {
		return noteErr(req.ID, err)
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "context_voted", "id": note.Entry.ID, "tier": string(tier)}}
}

// sessionNoteScope refuses a session's vote or verify of a note outside its
// reader banks, and every helper's.
func sessionNoteScope(req Request, c noteCaller, note contextstore.Note) *Response {
	if c.operator() {
		return nil
	}
	if c.helper() {
		r := errResp(req.ID, CodeSessionScope, "a hidden helper or fixer cannot "+strings.TrimPrefix(req.Method, "context.")+" notes")
		return &r
	}
	if !containsBank(readerBanks(*c.session), note.Tier.Bank) {
		r := errResp(req.ID, CodeSessionScope, "note "+note.Entry.ID+" is outside this session's banks")
		return &r
	}
	return nil
}

func (s *Server) handleContextPack(ctx context.Context, req Request) Response {
	n, fail := s.requireNotes(req.ID)
	if fail != nil {
		return *fail
	}
	var p struct {
		Task    string   `json:"task"`
		Issue   string   `json:"issue"`
		Repo    string   `json:"repo"`
		Repos   []string `json:"repos"`
		Group   string   `json:"group"`
		Paths   []string `json:"paths"`
		Session string   `json:"session"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, CodeInvalidParams, err.Error())
		}
	}
	c, refused := s.noteCallerOf(ctx, req, "")
	if refused != nil {
		return *refused
	}
	result := map[string]any{
		"type": "context_pack", "text": "", "source": contextPackSource, "file": memoryPackFile,
		"enabled": !s.injectionOff.Load(), "hot": []string{}, "warm": []string{}, "matches": []string{},
		"more": 0, "cold": 0,
	}
	if s.injectionOff.Load() {
		return Response{ID: req.ID, Result: result}
	}
	pr := contextstore.PackRequest{Task: p.Task, Issue: strings.TrimSpace(p.Issue), Paths: p.Paths}
	var reader *domain.Session
	switch {
	case !c.operator():
		reader = c.reader()
		if reader == nil {
			reader = c.session
		}
		pr.CountUses = !c.helper()
	case strings.TrimSpace(p.Session) != "":
		if row, ok := s.noteRow(ctx, strings.TrimSpace(p.Session), nil); ok {
			reader = &row
			pr.CountUses = !row.Role.Hidden() && row.Role != domain.SessionRoleFixer
		} else {
			return errResp(req.ID, CodeNotFound, "session "+p.Session+" not found")
		}
	}
	if reader != nil {
		pr.Banks, pr.Group = readerBanks(*reader), reader.Group
	} else {
		repos := append([]string(nil), p.Repos...)
		if strings.TrimSpace(p.Repo) != "" {
			repos = append([]string{p.Repo}, repos...)
		}
		pr.Banks, pr.Group = operatorBanks(repos, p.Group), strings.TrimSpace(p.Group)
	}
	res, err := n.Pack(ctx, pr)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	result["text"] = res.Text
	result["hot"], result["warm"], result["matches"] = nonNil(res.Hot), nonNil(res.Warm), nonNil(res.Matches)
	result["more"], result["cold"] = res.More, res.Cold
	return Response{ID: req.ID, Result: result}
}

func nonNilImported(n []contextstore.ImportedNote) []contextstore.ImportedNote {
	if n == nil {
		return []contextstore.ImportedNote{}
	}
	return n
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (s *Server) handleContextStats(ctx context.Context, req Request) Response {
	n, fail := s.requireNotes(req.ID)
	if fail != nil {
		return *fail
	}
	st, err := n.Files().Stats(ctx)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	tiers, err := n.TierStats(ctx)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	banks := tiers.Banks
	if banks == nil {
		banks = map[string]contextstore.TierCounts{}
	}
	return Response{ID: req.ID, Result: map[string]any{
		"type":    "context_stats",
		"stats":   st,
		"enabled": !s.injectionOff.Load(),
		"banks":   banks,
		"stale":   tiers.Stale,
		"tainted": tiers.Tainted,
	}}
}

func (s *Server) handleContextVerify(ctx context.Context, req Request) Response {
	n, fail := s.requireNotes(req.ID)
	if fail != nil {
		return *fail
	}
	id, bad := decodeIDParam(req)
	if bad != nil {
		return *bad
	}
	c, refused := s.noteCallerOf(ctx, req, "")
	if refused != nil {
		return *refused
	}
	note, err := n.Note(ctx, id)
	if err != nil {
		return noteErr(req.ID, err)
	}
	if r := sessionNoteScope(req, c, note); r != nil {
		return *r
	}
	repo := note.Prov.Repo
	if repo == "" {
		repo = repoSlugOfBank(note.Tier.Bank)
	}
	got, err := n.Verify(ctx, note.Entry.ID, s.cloneHead(ctx, repo))
	if err != nil {
		return noteErr(req.ID, err)
	}
	return Response{ID: req.ID, Result: map[string]any{
		"type":       "context_verified",
		"note":       contextNote(got.Entry, true),
		"provenance": got.Prov,
	}}
}

// operatorOnly refuses a session call with needs_operator.
func (s *Server) operatorOnly(ctx context.Context, req Request) *Response {
	if s.isSessionCall(ctx, req) {
		r := errResp(req.ID, CodeNeedsOperator, req.Method+" is the operator's")
		return &r
	}
	return nil
}

func (s *Server) handleContextPromote(ctx context.Context, req Request) Response {
	n, fail := s.requireNotes(req.ID)
	if fail != nil {
		return *fail
	}
	if r := s.operatorOnly(ctx, req); r != nil {
		return *r
	}
	id, bad := decodeIDParam(req)
	if bad != nil {
		return *bad
	}
	note, err := n.Note(ctx, id)
	if err != nil {
		return noteErr(req.ID, err)
	}
	if err := n.Promote(ctx, note.Entry.ID); err != nil {
		return noteErr(req.ID, err)
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "context_promoted", "id": note.Entry.ID, "taint": string(domain.NoteTaintClean)}}
}

func (s *Server) handleContextPin(ctx context.Context, req Request) Response {
	n, fail := s.requireNotes(req.ID)
	if fail != nil {
		return *fail
	}
	if r := s.operatorOnly(ctx, req); r != nil {
		return *r
	}
	var p struct {
		ID     string `json:"id"`
		Pinned bool   `json:"pinned"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.ID) == "" {
		return errResp(req.ID, CodeInvalidParams, "id is required")
	}
	note, err := n.Note(ctx, p.ID)
	if err != nil {
		return noteErr(req.ID, err)
	}
	tier, err := n.Pin(ctx, note.Entry.ID, p.Pinned)
	if err != nil {
		return noteErr(req.ID, err)
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "context_pinned", "id": note.Entry.ID, "tier": string(tier)}}
}

func (s *Server) handleContextForget(ctx context.Context, req Request) Response {
	n, fail := s.requireNotes(req.ID)
	if fail != nil {
		return *fail
	}
	if r := s.operatorOnly(ctx, req); r != nil {
		return *r
	}
	var p struct {
		ID      string `json:"id"`
		Session string `json:"session"`
	}
	if len(req.Params) > 0 {
		_ = json.Unmarshal(req.Params, &p)
	}
	id, session := strings.TrimSpace(p.ID), strings.TrimSpace(p.Session)
	if (id == "") == (session == "") {
		return errResp(req.ID, CodeInvalidParams, "give id or session")
	}
	var ids []string
	var err error
	payload := map[string]any{}
	if id != "" {
		ids, err = n.Forget(ctx, id)
	} else {
		ids, err = n.ForgetSession(ctx, session)
		payload["session"] = session
	}
	if err != nil {
		return noteErr(req.ID, err)
	}
	if ids == nil {
		ids = []string{}
	}
	sort.Strings(ids)
	payload["ids"] = ids
	s.appendEvent(ctx, domain.NotesLedger, domain.EventActorUser, domain.EventContextForgotten, payload)
	return Response{ID: req.ID, Result: map[string]any{"type": "context_forgotten", "ids": ids}}
}

func (s *Server) handleContextImport(ctx context.Context, req Request) Response {
	n, fail := s.requireNotes(req.ID)
	if fail != nil {
		return *fail
	}
	if r := s.operatorOnly(ctx, req); r != nil {
		return *r
	}
	var p struct {
		Agents string `json:"agents"`
		DryRun bool   `json:"dry_run"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, CodeInvalidParams, err.Error())
		}
	}
	s.notesMu.Lock()
	home := s.contextHome
	s.notesMu.Unlock()
	if home == "" {
		return errResp(req.ID, CodeInvalidParams, "context import has no home directory")
	}
	agents := strings.TrimSpace(p.Agents)
	if agents == "" {
		agents = "all"
	}
	files := contextstore.CollectMemories(home, contextstore.ParseImportAgents(agents))
	res, err := contextstore.ImportNotes(ctx, n, files, p.DryRun)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	return Response{ID: req.ID, Result: map[string]any{
		"type": "context_import", "imported": res.Imported, "skipped": res.Skipped,
		"dry_run": p.DryRun, "notes": nonNilImported(res.Notes),
	}}
}

// noteRepoSlug reads a repo note's stored key back as owner/name: the store
// keeps "owner__name" (contextstore.SafeKey).
func noteRepoSlug(key string) string {
	if strings.Contains(key, "/") {
		return key
	}
	return strings.Replace(key, "__", "/", 1)
}

// The functions below serve memory.import until the Hindsight broker goes.

// noteBanks is where an operator's note goes: repo and host notes to their
// bank, a group note to the repo banks of the visible stored sessions in
// that group. No bank answers false.
func (s *Server) noteBanks(ctx context.Context, e domain.ContextEntry) (repos []string, host bool, group string, ok bool) {
	switch e.Namespace {
	case domain.ContextNSHost:
		return nil, true, "", true
	case domain.ContextNSRepo:
		slug := noteRepoSlug(e.Key)
		if _, err := memory.RepoBank(slug); err != nil {
			return nil, false, "", false
		}
		return []string{slug}, false, "", true
	case domain.ContextNSGroup:
		repos := s.groupRepos(ctx, e.Key)
		return repos, false, e.Key, len(repos) > 0
	default:
		return nil, false, "", false
	}
}

// groupRepos is one slug per distinct repo bank of the stored sessions, any
// status, visible roles only, whose group is group.
func (s *Server) groupRepos(ctx context.Context, group string) []string {
	if strings.TrimSpace(group) == "" {
		return nil
	}
	list, err := s.loadSessions(ctx)
	if err != nil {
		log.Printf("context: reading sessions for group %q: %v", group, err)
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, sess := range list {
		if sess.Group != group || sess.Role.Hidden() {
			continue
		}
		for _, slug := range sessionRepos(sess) {
			bank, err := memory.RepoBank(slug)
			if err != nil || seen[bank] {
				continue
			}
			seen[bank] = true
			out = append(out, slug)
		}
	}
	sort.Strings(out)
	return out
}
