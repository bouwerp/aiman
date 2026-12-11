package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/memory"
)

type ContextNote struct {
	ID         string `json:"id"`
	Namespace  string `json:"ns"`
	Key        string `json:"key"`
	Title      string `json:"title"`
	Abstract   string `json:"abstract"`
	Type       string `json:"type,omitempty"`
	Supersedes string `json:"supersedes,omitempty"`
	ValidUntil string `json:"valid_until,omitempty"`
	Author     string `json:"author,omitempty"`
	Verified   bool   `json:"verified,omitempty"`
	VerifiedAt string `json:"verified_at,omitempty"`
	Source     string `json:"source,omitempty"`
	SourceHash string `json:"source_hash,omitempty"`
	Confidence string `json:"confidence,omitempty"`
	Evidence   string `json:"evidence,omitempty"`
	Body       string `json:"body,omitempty"`
	Session    string `json:"session,omitempty"`
	Created    string `json:"created,omitempty"`
}

type contextQueryParams struct {
	NS      string   `json:"ns"`
	Key     string   `json:"key"`
	Text    string   `json:"text"`
	Limit   int      `json:"limit"`
	Group   string   `json:"group"`
	Repo    string   `json:"repo"`
	Repos   []string `json:"repos"`
	Task    string   `json:"task"`
	Issue   string   `json:"issue"`
	Session string   `json:"session"`
}

type contextPutParams struct {
	ID         string `json:"id"`
	NS         string `json:"ns"`
	Key        string `json:"key"`
	Title      string `json:"title"`
	Abstract   string `json:"abstract"`
	Body       string `json:"body"`
	Session    string `json:"session"`
	Group      string `json:"group"`
	Repo       string `json:"repo"`
	Type       string `json:"type"`
	Supersedes string `json:"supersedes"`
	ValidUntil string `json:"valid_until"`
	Author     string `json:"author"`
	Source     string `json:"source"`
	Confidence string `json:"confidence"`
	Evidence   string `json:"evidence"`
	Verified   bool   `json:"verified"`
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
	if body {
		n.Body = e.Body
	}
	return n
}

func (p contextQueryParams) query() domain.ContextQuery {
	q := domain.ContextQuery{Namespace: p.NS, Key: p.Key, Text: p.Text, Limit: p.Limit}
	if q.Namespace == "" && strings.TrimSpace(p.Group) != "" {
		q.Namespace = domain.ContextNSGroup
		q.Key = p.Group
	}
	if q.Namespace == "" && strings.TrimSpace(p.Repo) != "" {
		q.Namespace = domain.ContextNSRepo
		q.Key = p.Repo
	}
	return q
}

func (p contextPutParams) entry(now time.Time) (domain.ContextEntry, error) {
	e := domain.ContextEntry{
		ID:         p.ID,
		Namespace:  p.NS,
		Key:        p.Key,
		Title:      p.Title,
		Abstract:   p.Abstract,
		Body:       p.Body,
		SessionID:  p.Session,
		Supersedes: p.Supersedes,
		Author:     domain.ContextAuthor(p.Author),
		Source:     p.Source,
		Confidence: domain.ContextConfidence(p.Confidence),
		Evidence:   p.Evidence,
	}
	if p.Verified {
		return e, fmt.Errorf("verified is set by context verify")
	}
	typ, ok := domain.ParseContextType(p.Type)
	if !ok {
		return e, fmt.Errorf("invalid type %q", p.Type)
	}
	e.Type = typ
	validUntil, err := domain.ParseContextValidUntil(p.ValidUntil, now)
	if err != nil {
		return e, err
	}
	e.ValidUntil = validUntil
	if g := domain.ContextGroup(p.Group); e.Namespace == "" && g != "" {
		e.Namespace = domain.ContextNSGroup
		e.Key = g
	}
	if e.Namespace == "" && strings.TrimSpace(p.Repo) != "" {
		e.Namespace = domain.ContextNSRepo
		e.Key = p.Repo
	}
	return e, nil
}

func (s *Server) requireStore(id string) (domain.ContextStore, Response, bool) {
	if s.ctxStore == nil {
		return nil, errResp(id, CodeInvalidParams, "context store unavailable"), false
	}
	return s.ctxStore, Response{}, true
}

func decodeContextQuery(req Request) contextQueryParams {
	var p contextQueryParams
	if len(req.Params) > 0 {
		_ = json.Unmarshal(req.Params, &p)
	}
	return p
}

func (s *Server) handleContextPut(ctx context.Context, req Request) Response {
	store, fail, ok := s.requireStore(req.ID)
	if !ok {
		return fail
	}
	var p contextPutParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	entry, err := p.entry(time.Now())
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	var mem *contextMemoryResult
	var retain func(context.Context, domain.ContextEntry) error
	if b := s.memBroker.Load(); b != nil {
		retain = func(ctx context.Context, e domain.ContextEntry) error {
			res, err := s.retainNote(ctx, req, b, e)
			mem = &res
			return err
		}
	}
	stored, err := contextstore.WriteThrough(ctx, store, entry, retain)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	result := map[string]any{
		"type": "context_put",
		"id":   stored.ID,
		"note": contextNote(stored, true),
	}
	if mem != nil {
		result["memory"] = mem
	}
	return Response{ID: req.ID, Result: result}
}

func (s *Server) handleContextGet(ctx context.Context, req Request) Response {
	store, fail, ok := s.requireStore(req.ID)
	if !ok {
		return fail
	}
	var p struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.ID) == "" {
		return errResp(req.ID, CodeInvalidParams, "id is required")
	}
	got, err := store.Get(ctx, p.ID)
	if err != nil {
		return errResp(req.ID, CodeNotFound, err.Error())
	}
	return Response{ID: req.ID, Result: map[string]any{
		"type": "context_note",
		"note": contextNote(*got, true),
	}}
}

func (s *Server) handleContextList(ctx context.Context, req Request) Response {
	store, fail, ok := s.requireStore(req.ID)
	if !ok {
		return fail
	}
	list, err := store.List(ctx, decodeContextQuery(req).query())
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	return contextListResult(req.ID, "context_list", list)
}

func (s *Server) handleContextFind(ctx context.Context, req Request) Response {
	store, fail, ok := s.requireStore(req.ID)
	if !ok {
		return fail
	}
	p := decodeContextQuery(req)
	if hits, ok := s.findInMemory(ctx, req, p); ok {
		return Response{ID: req.ID, Result: map[string]any{
			"type": "context_find", "hits": hits, "source": contextSourceMemory,
		}}
	}
	list, err := store.Find(ctx, p.query())
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	return Response{ID: req.ID, Result: map[string]any{
		"type":   "context_find",
		"hits":   contextstore.Hits(list, time.Now()),
		"source": contextSourceFiles,
	}}
}

func (s *Server) handleContextPack(ctx context.Context, req Request) Response {
	store, fail, ok := s.requireStore(req.ID)
	if !ok {
		return fail
	}
	p := decodeContextQuery(req)
	if text, ok := s.packFromMemory(ctx, req, p); ok {
		return Response{ID: req.ID, Result: map[string]any{
			"type": "context_pack", "text": text, "source": contextSourceMemory, "file": memoryPackFile,
		}}
	}
	var text string
	if strings.TrimSpace(p.Group) != "" || strings.TrimSpace(p.Repo) != "" {
		text = contextstore.PackForSession(ctx, store, p.Group, p.Repo)
	} else {
		var err error
		text, err = store.Pack(ctx, p.query())
		if err != nil {
			return errResp(req.ID, CodeInvalidParams, err.Error())
		}
	}
	return Response{ID: req.ID, Result: map[string]any{
		"type":   "context_pack",
		"text":   text,
		"source": contextSourceFiles,
		"file":   filesPackFile,
	}}
}

func (s *Server) handleContextStats(ctx context.Context, req Request) Response {
	store, fail, ok := s.requireStore(req.ID)
	if !ok {
		return fail
	}
	st, err := store.Stats(ctx)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	return Response{ID: req.ID, Result: map[string]any{
		"type":  "context_stats",
		"stats": st,
	}}
}

func contextListResult(id, typ string, list []domain.ContextEntry) Response {
	notes := make([]ContextNote, 0, len(list))
	for _, e := range list {
		notes = append(notes, contextNote(e, false))
	}
	return Response{ID: id, Result: map[string]any{
		"type":  typ,
		"notes": notes,
	}}
}

func (s *Server) handleContextVerify(ctx context.Context, req Request) Response {
	store, fail, ok := s.requireStore(req.ID)
	if !ok {
		return fail
	}
	var p struct {
		ID     string `json:"id"`
		Source string `json:"source"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.ID) == "" {
		return errResp(req.ID, CodeInvalidParams, "id is required")
	}
	got, err := store.Get(ctx, p.ID)
	if err != nil {
		return errResp(req.ID, CodeNotFound, err.Error())
	}
	e := *got
	e.Verified = true
	e.VerifiedAt = time.Now().UTC()
	if source := strings.TrimSpace(p.Source); source != "" {
		e.Source = source
		if path, ok := strings.CutPrefix(source, "file:"); ok {
			body, err := os.ReadFile(path)
			if err != nil {
				return errResp(req.ID, CodeInvalidParams, err.Error())
			}
			sum := sha256.Sum256(body)
			e.SourceHash = hex.EncodeToString(sum[:])
		}
	}
	stored, err := store.Put(ctx, e)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	return Response{ID: req.ID, Result: map[string]any{
		"type": "context_verified",
		"note": contextNote(stored, true),
	}}
}

// Where context.find and context.pack answered from, and the file a pack is
// written to (docs/specs/shared-memory.md 8.4).
const (
	contextSourceMemory = "memory"
	contextSourceFiles  = "files"
	memoryPackFile      = ".aiman_memory.md"
	filesPackFile       = ".aiman_context.md"
)

// contextMemoryResult is context.put's "memory" object.
type contextMemoryResult struct {
	Queued  bool     `json:"queued"`
	Banks   []string `json:"banks"`
	Skipped string   `json:"skipped,omitempty"`
}

func memorySkipped(reason string) contextMemoryResult {
	return contextMemoryResult{Banks: []string{}, Skipped: reason}
}

// retainNote queues the verbatim retain of a stored note for the banks of the
// caller and the note's namespace (8.3). It never fails the put: a broker
// error is reported as skipped "error".
func (s *Server) retainNote(ctx context.Context, req Request, b *memory.Broker, e domain.ContextEntry) (contextMemoryResult, error) {
	text := contextstore.NoteText(e)
	var reqs []memory.RetainRequest
	var caller memory.Caller
	scope, isSession := s.sessionScopeOf(ctx, req)
	if isSession {
		if scope.caller == "" {
			return memorySkipped("no_identity"), nil
		}
		caller = s.memoryCallerFor(ctx, scope.caller, scope.rows)
		if skip := sessionNoteSkip(caller.Session, e); skip != "" {
			return memorySkipped(skip), nil
		}
		reqs = []memory.RetainRequest{{Text: text, Type: "note"}}
	} else {
		caller = memory.Caller{Operator: true}
		reqs = s.operatorNoteRetains(ctx, e, text)
		if len(reqs) == 0 {
			return memorySkipped("no_bank"), nil
		}
	}
	out := contextMemoryResult{Banks: []string{}}
	for _, r := range reqs {
		res, err := b.Retain(ctx, caller, r)
		if err != nil {
			return memorySkipped("error"), err
		}
		out.Queued = out.Queued || res.Queued
		out.Banks = append(out.Banks, res.Banks...)
	}
	return out, nil
}

// sessionNoteSkip is why a session's note is not retained, or "".
func sessionNoteSkip(sess domain.Session, e domain.ContextEntry) string {
	if sess.Role.Hidden() || sess.Role == domain.SessionRoleFixer {
		return "hidden"
	}
	repos := sessionRepos(sess)
	if len(repos) == 0 {
		return "no_bank"
	}
	switch e.Namespace {
	case domain.ContextNSGroup:
		return ""
	case domain.ContextNSHost:
		return "host"
	case domain.ContextNSRepo:
		slug := noteRepoSlug(e.Key)
		for _, r := range repos {
			if strings.EqualFold(r, slug) {
				return ""
			}
		}
		return "other_repo"
	default:
		return "no_bank"
	}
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

// noteRepoSlug reads a repo note's stored key back as owner/name: the store
// keeps "owner__name" (contextstore.SafeKey).
func noteRepoSlug(key string) string {
	if strings.Contains(key, "/") {
		return key
	}
	return strings.Replace(key, "__", "/", 1)
}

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

func (s *Server) operatorNoteRetains(ctx context.Context, e domain.ContextEntry, text string) []memory.RetainRequest {
	repos, host, group, ok := s.noteBanks(ctx, e)
	if !ok {
		return nil
	}
	if host {
		return []memory.RetainRequest{{Text: text, Type: "note", Host: true}}
	}
	out := make([]memory.RetainRequest, 0, len(repos))
	for _, slug := range repos {
		out = append(out, memory.RetainRequest{Text: text, Type: "note", Repo: slug, Group: group})
	}
	return out
}

// contextRecaller is who context.find and context.pack recall as: a session
// with identity reads its own scope, the operator a synthetic session built
// from the params. false is the files path.
func (s *Server) contextRecaller(ctx context.Context, req Request, p contextQueryParams) (*memory.Broker, memory.Caller, bool) {
	b := s.memBroker.Load()
	if b == nil {
		return nil, memory.Caller{}, false
	}
	scope, isSession := s.sessionScopeOf(ctx, req)
	if isSession {
		if scope.caller == "" {
			return nil, memory.Caller{}, false
		}
		return b, s.memoryCallerFor(ctx, scope.caller, scope.rows), true
	}
	repo := strings.TrimSpace(p.Repo)
	if repo == "" && len(p.Repos) == 0 {
		return nil, memory.Caller{}, false
	}
	sess := domain.Session{ID: p.Session, RepoName: repo, Group: p.Group, IssueKey: p.Issue}
	for _, r := range p.Repos {
		if r = strings.TrimSpace(r); r != "" {
			sess.Members = append(sess.Members, domain.SessionRepo{Repo: r})
		}
	}
	return b, memory.Caller{Session: sess}, true
}

const (
	findDefaultHits = 10
	findMaxHits     = 50
	hitTitleRunes   = 80
	hitAbstractRune = 1000
)

// findInMemory answers context.find from memory, or false for the files.
func (s *Server) findInMemory(ctx context.Context, req Request, p contextQueryParams) ([]domain.ContextHit, bool) {
	if strings.TrimSpace(p.Text) == "" {
		return nil, false
	}
	b, caller, ok := s.contextRecaller(ctx, req, p)
	if !ok {
		return nil, false
	}
	res, err := b.Recall(ctx, caller, memory.RecallRequest{Query: p.Text, Types: []string{"fact", "observation"}})
	if err != nil {
		log.Printf("context.find: memory recall: %v", err)
		return nil, false
	}
	limit := p.Limit
	if limit <= 0 {
		limit = findDefaultHits
	}
	limit = min(limit, findMaxHits)
	now := time.Now()
	hits := make([]domain.ContextHit, 0, limit)
	for _, it := range res.Items {
		if it.Type == "page" {
			continue
		}
		if len(hits) == limit {
			break
		}
		line := strings.Join(strings.Fields(it.Text), " ")
		h := domain.ContextHit{ID: it.ID, Type: it.Type, Title: cutRunes(line, hitTitleRunes),
			Abstract: cutRunes(line, hitAbstractRune), Status: "memory"}
		if !it.At.IsZero() {
			h.Age = contextstore.Age(it.At, now)
		}
		hits = append(hits, h)
	}
	return hits, true
}

// cutRunes is s cut to n runes, with "…" appended when cut.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

const memoryPackIntro = "What aiman remembers about this repository and this task. Run `aiman context find <words>` for more."

// packFromMemory answers context.pack from memory, or false for the files: no
// broker, no recaller, a failed recall, or no page and no item.
func (s *Server) packFromMemory(ctx context.Context, req Request, p contextQueryParams) (string, bool) {
	b, caller, ok := s.contextRecaller(ctx, req, p)
	if !ok {
		return "", false
	}
	query := strings.TrimSpace(p.Task)
	if query == "" {
		query = strings.TrimSpace(p.Text)
	}
	if query == "" {
		query = memory.OverviewQuery
	}
	res, err := b.Recall(ctx, caller, memory.RecallRequest{Query: query, Types: []string{"page", "fact", "observation"}})
	if err != nil {
		log.Printf("context.pack: memory recall: %v", err)
		return "", false
	}
	if len(res.Items) == 0 {
		return "", false
	}
	return memoryPackText(res.Items, b.RecallBudget()*4), true
}

// memoryPackText renders recalled items as the pack of 8.4, at most limit
// runes, cut on a whole line.
func memoryPackText(items []memory.RecallItem, limit int) string {
	lines := []string{"# Memory", "", memoryPackIntro}
	var recalled []string
	for _, it := range items {
		if it.Type != "page" {
			if line := strings.Join(strings.Fields(it.Text), " "); line != "" {
				recalled = append(recalled, "- "+line)
			}
			continue
		}
		body := strings.TrimSpace(it.Text)
		if body == "" {
			continue
		}
		slug, _ := memory.RepoOfBank(it.Bank)
		lines = append(lines, "", "## Overview ("+slug+")", "")
		lines = append(lines, strings.Split(body, "\n")...)
	}
	if len(recalled) > 0 {
		lines = append(lines, "", "## Recalled", "")
		lines = append(lines, recalled...)
	}
	used := 0
	keep := 0
	for i, l := range lines {
		n := utf8.RuneCountInString(l)
		if i > 0 {
			n++ // the newline before it
		}
		if used+n+1 > limit { // the trailing newline
			break
		}
		used += n
		keep = i + 1
	}
	kept := lines[:keep]
	for len(kept) > 0 {
		last := kept[len(kept)-1]
		if last != "" && !strings.HasPrefix(last, "## ") {
			break
		}
		kept = kept[:len(kept)-1]
	}
	return strings.Join(kept, "\n") + "\n"
}
