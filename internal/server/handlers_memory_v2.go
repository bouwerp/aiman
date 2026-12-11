package server

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/memory"
	"github.com/bouwerp/aiman/internal/redact"
)

// SetMemory wires the shared-memory broker (docs/specs/shared-memory.md 5).
// nil turns memory off: every memory.* method but memory.status then answers
// unavailable with data.reason "off".
func (s *Server) SetMemory(b *memory.Broker) {
	if b == nil {
		s.memBroker.Store(nil)
		return
	}
	b.SetLedger(func(ctx context.Context, ledger string, kind domain.EventKind, payload any) {
		actor := domain.EventActorAiman
		if kind == domain.EventMemoryForgotten {
			actor = domain.EventActorUser
		}
		s.appendEvent(ctx, ledger, actor, kind, payload)
	})
	b.SetRedactions(s.exactRedactions)
	s.memBroker.Store(b)
}

// SetMemoryEngineState sets where memory.status reads engine.state and
// engine.error. nil (the default) answers "" for both.
func (s *Server) SetMemoryEngineState(fn func() (state, errText string)) {
	if fn == nil {
		s.memEngineState.Store(nil)
		return
	}
	s.memEngineState.Store(&fn)
}

// MemoryLLMLogin is one login provider's state in memory.status: never a
// token, account id or email.
type MemoryLLMLogin struct {
	Source    string    // "own", "mirror" or ""
	Present   bool      // an own login, or a usable host login
	ExpiresAt time.Time // the host login's expiry; zero for an own login or none
	Expired   bool
	Error     string // a parse failure, naming the file and a position only
}

// MemoryLLMInfo is the engine's resolved LLM provider and its logins, keyed
// by provider (claude-code, openai-codex, xai-oauth).
type MemoryLLMInfo struct {
	Provider string
	Source   string
	Logins   map[string]MemoryLLMLogin
}

// SetMemoryLLMInfo sets where memory.status reads llm_provider, llm_source
// and llm_logins. nil (the default) leaves them out.
func (s *Server) SetMemoryLLMInfo(fn func() MemoryLLMInfo) {
	if fn == nil {
		s.memLLMInfo.Store(nil)
		return
	}
	s.memLLMInfo.Store(&fn)
}

// memLLMResult adds the LLM keys of memory.status to out.
func (s *Server) memLLMResult(out map[string]any) {
	fn := s.memLLMInfo.Load()
	if fn == nil {
		return
	}
	info := (*fn)()
	logins := make(map[string]any, len(info.Logins))
	for p, l := range info.Logins {
		m := map[string]any{"source": l.Source, "present": l.Present}
		if !l.ExpiresAt.IsZero() {
			m["expires_at"] = l.ExpiresAt.UTC().Format(time.RFC3339)
			m["expired"] = l.Expired
		}
		if l.Error != "" {
			lines, _ := redact.Lines([]string{l.Error}, s.exactRedactions())
			m["error"] = strings.Join(lines, " ")
		}
		logins[p] = m
	}
	out["llm_provider"] = info.Provider
	out["llm_source"] = info.Source
	out["llm_logins"] = logins
}

// memStatus answers memory.status with the reconciler's engine state and
// error, with or without a broker.
func (s *Server) memStatus(req Request, st memory.Status) Response {
	out := memStatusResult(st)
	state, errText := "", ""
	if fn := s.memEngineState.Load(); fn != nil {
		state, errText = (*fn)()
	}
	if errText != "" {
		lines, _ := redact.Lines([]string{errText}, s.exactRedactions())
		errText = strings.Join(lines, " ")
	}
	engine := out["engine"].(map[string]any)
	engine["state"], engine["error"] = state, errText
	s.memLLMResult(out)
	return Response{ID: req.ID, Result: out}
}

// dispatchSharedMemory routes the broker's memory.* methods. Params are decoded
// into the keys the spec lists only: banks, tags and filters always come from
// the caller, never from the request.
func (s *Server) dispatchSharedMemory(ctx context.Context, req Request) Response {
	b := s.memBroker.Load()
	if b == nil {
		if req.Method == "memory.status" {
			return s.memStatus(req, memory.Status{})
		}
		return memUnavailable(req, "off", memory.ErrOff.Error())
	}
	switch req.Method {
	case "memory.status":
		st, err := b.Status(ctx)
		if err != nil {
			return memErr(req, err)
		}
		return s.memStatus(req, st)
	case "memory.retain_turns":
		return s.handleMemoryRetainTurns(ctx, req, b)
	}
	caller, refused := s.memoryCaller(ctx, req)
	if refused != nil {
		return *refused
	}
	switch req.Method {
	case "memory.recall":
		return handleMemoryRecall(ctx, req, b, caller)
	case "memory.retain":
		return handleMemoryRetain(ctx, req, b, caller)
	case "memory.reflect":
		return handleMemoryReflect(ctx, req, b, caller)
	case "memory.pages":
		return handleMemoryPages(ctx, req, b, caller)
	default:
		return handleMemoryForget(ctx, req, b, caller)
	}
}

// memoryCaller decides who calls: the operator, or a session's row plus, for a
// hidden helper or fixer, its parent's row. A session call with no identity is
// refused; memory.forget refuses every session call as needs_operator.
func (s *Server) memoryCaller(ctx context.Context, req Request) (memory.Caller, *Response) {
	scope, isSession := s.sessionScopeOf(ctx, req)
	if !isSession {
		return memory.Caller{Operator: true}, nil
	}
	if req.Method == "memory.forget" {
		r := errResp(req.ID, CodeNeedsOperator, "memory.forget is the operator's")
		return memory.Caller{}, &r
	}
	if scope.caller == "" {
		r := errResp(req.ID, CodeSessionScope, req.Method+" needs the calling session's identity")
		return memory.Caller{}, &r
	}
	return s.memoryCallerFor(ctx, scope.caller, scope.rows), nil
}

// memoryCallerFor builds the Caller of session id from rows, else the
// repository. A pty with no row is a session with only its id.
func (s *Server) memoryCallerFor(ctx context.Context, id string, rows map[string]domain.Session) memory.Caller {
	sess, ok := s.memoryRow(ctx, id, rows)
	if !ok {
		sess = domain.Session{ID: id}
	}
	c := memory.Caller{Session: sess}
	if (sess.Role.Hidden() || sess.Role == domain.SessionRoleFixer) && sess.ParentID != "" {
		if parent, ok := s.memoryRow(ctx, sess.ParentID, rows); ok {
			c.Parent = &parent
		}
	}
	return c
}

func (s *Server) memoryRow(ctx context.Context, id string, rows map[string]domain.Session) (domain.Session, bool) {
	if row, ok := rows[id]; ok {
		return row, true
	}
	if s.repo == nil {
		return domain.Session{}, false
	}
	row, err := s.repo.Get(ctx, id)
	if err != nil || row == nil {
		return domain.Session{}, false
	}
	return *row, true
}

// memoryTurnEvents are memory.retain_turns' events; empty is allowed.
var memoryTurnEvents = map[string]bool{"": true, "stop": true, "pre_compact": true, "handover": true, "session_end": true}

func (s *Server) handleMemoryRetainTurns(ctx context.Context, req Request, b *memory.Broker) Response {
	var p struct {
		Session string `json:"session"`
		Event   string `json:"event"`
	}
	if bad := decodeParams(req, &p); bad != nil {
		return *bad
	}
	id, refused := s.steerClaimant(ctx, req, p.Session)
	if refused != nil {
		return *refused
	}
	if !memoryTurnEvents[p.Event] {
		return errResp(req.ID, CodeInvalidParams, "event must be stop, pre_compact, handover or session_end")
	}
	res, err := b.RetainTurns(ctx, s.memoryCallerFor(ctx, id, nil), p.Event)
	if err != nil {
		return memErr(req, err)
	}
	return Response{ID: req.ID, Result: memRetainResult(res)}
}

func handleMemoryRecall(ctx context.Context, req Request, b *memory.Broker, c memory.Caller) Response {
	var p struct {
		Query        string   `json:"query"`
		BudgetTokens int      `json:"budget_tokens"`
		Types        []string `json:"types"`
		Repo         string   `json:"repo"`
	}
	if bad := decodeParams(req, &p); bad != nil {
		return *bad
	}
	res, err := b.Recall(ctx, c, memory.RecallRequest{Query: p.Query, BudgetTokens: p.BudgetTokens, Types: p.Types, Repo: p.Repo})
	if err != nil {
		return memErr(req, err)
	}
	items := make([]memRecallItem, 0, len(res.Items))
	for _, it := range res.Items {
		items = append(items, memRecallItem{ID: it.ID, Bank: it.Bank, Type: it.Type, Text: it.Text, Score: it.Score, At: memTime(it.At)})
	}
	return Response{ID: req.ID, Result: memRecallResult{
		Type: "memory_recall", Banks: nonNilStrings(res.Banks), Items: items, Text: res.Text, Truncated: res.Truncated,
	}}
}

func handleMemoryRetain(ctx context.Context, req Request, b *memory.Broker, c memory.Caller) Response {
	var p struct {
		Text string `json:"text"`
		Type string `json:"type"`
		Repo string `json:"repo"`
		Host bool   `json:"host"`
	}
	if bad := decodeParams(req, &p); bad != nil {
		return *bad
	}
	res, err := b.Retain(ctx, c, memory.RetainRequest{Text: p.Text, Type: p.Type, Repo: p.Repo, Host: p.Host})
	if err != nil {
		return memErr(req, err)
	}
	return Response{ID: req.ID, Result: memRetainResult(res)}
}

func handleMemoryReflect(ctx context.Context, req Request, b *memory.Broker, c memory.Caller) Response {
	var p struct {
		Question string `json:"question"`
		Repo     string `json:"repo"`
	}
	if bad := decodeParams(req, &p); bad != nil {
		return *bad
	}
	res, err := b.Reflect(ctx, c, p.Question, p.Repo)
	if err != nil {
		return memErr(req, err)
	}
	return Response{ID: req.ID, Result: map[string]any{
		"type": "memory_reflect", "answer": res.Answer, "cited": nonNilStrings(res.Cited),
	}}
}

func handleMemoryPages(ctx context.Context, req Request, b *memory.Broker, c memory.Caller) Response {
	var p struct {
		Repo string `json:"repo"`
		Page string `json:"page"`
	}
	if bad := decodeParams(req, &p); bad != nil {
		return *bad
	}
	res, err := b.Pages(ctx, c, p.Repo, p.Page)
	if err != nil {
		return memErr(req, err)
	}
	if p.Page != "" {
		if res.Page == nil {
			return errResp(req.ID, CodeNotFound, "no page "+p.Page)
		}
		return Response{ID: req.ID, Result: map[string]any{"type": "memory_page", "page": memPageOf(*res.Page, true)}}
	}
	pages := make([]memPage, 0, len(res.Pages))
	for _, pg := range res.Pages {
		pages = append(pages, memPageOf(pg, false))
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "memory_pages", "pages": pages}}
}

func handleMemoryForget(ctx context.Context, req Request, b *memory.Broker, c memory.Caller) Response {
	var p struct {
		Bank string `json:"bank"`
		ID   string `json:"id"`
	}
	if bad := decodeParams(req, &p); bad != nil {
		return *bad
	}
	if err := b.Forget(ctx, c, p.Bank, p.ID); err != nil {
		return memErr(req, err)
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "memory_forgotten", "bank": p.Bank, "id": p.ID}}
}

// memErr maps a broker error to its code. The message is the error's text,
// which never holds memory text, a query or a key.
func memErr(req Request, err error) Response {
	switch {
	case errors.Is(err, memory.ErrOff):
		return memUnavailable(req, "off", err.Error())
	case errors.Is(err, memory.ErrUnsupported):
		return memUnavailable(req, "unsupported", err.Error())
	case errors.Is(err, memory.ErrDown):
		return memUnavailable(req, "down", err.Error())
	case errors.Is(err, memory.ErrNeedsOperator):
		return errResp(req.ID, CodeNeedsOperator, err.Error())
	case errors.Is(err, memory.ErrScope):
		return errResp(req.ID, CodeSessionScope, err.Error())
	case errors.Is(err, memory.ErrInvalid):
		return errResp(req.ID, CodeInvalidParams, err.Error())
	case errors.Is(err, memory.ErrBudget):
		return errResp(req.ID, CodeMemoryBudget, err.Error())
	case errors.Is(err, memory.ErrNotFound):
		return errResp(req.ID, CodeNotFound, err.Error())
	default:
		return memUnavailable(req, "error", err.Error())
	}
}

func memUnavailable(req Request, reason, msg string) Response {
	return Response{ID: req.ID, Error: &Error{Code: CodeUnavailable, Message: msg, Data: map[string]string{"reason": reason}}}
}

type memRecallItem struct {
	ID    string     `json:"id"`
	Bank  string     `json:"bank"`
	Type  string     `json:"type"`
	Text  string     `json:"text"`
	Score float64    `json:"score"`
	At    *time.Time `json:"at,omitempty"`
}

type memRecallResult struct {
	Type      string          `json:"type"`
	Banks     []string        `json:"banks"`
	Items     []memRecallItem `json:"items"`
	Text      string          `json:"text"`
	Truncated bool            `json:"truncated"`
}

type memPage struct {
	ID        string     `json:"id"`
	Bank      string     `json:"bank"`
	Name      string     `json:"name"`
	Text      *string    `json:"text,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

func memPageOf(p memory.Page, withText bool) memPage {
	out := memPage{ID: p.ID, Bank: p.Bank, Name: p.Name, UpdatedAt: memTime(p.UpdatedAt)}
	if withText {
		text := p.Text
		out.Text = &text
	}
	return out
}

func memRetainResult(r memory.RetainResult) map[string]any {
	out := map[string]any{"type": "memory_retain", "queued": r.Queued}
	if r.Queued {
		out["op"] = r.Op
		out["ops"] = nonNilInts(r.Ops)
		out["banks"] = nonNilStrings(r.Banks)
	}
	if r.Skipped != "" {
		out["skipped"] = r.Skipped
	}
	return out
}

func memStatusResult(st memory.Status) map[string]any {
	banks := make([]map[string]any, 0, len(st.Banks))
	for _, bk := range st.Banks {
		banks = append(banks, map[string]any{"id": bk.ID, "documents": bk.Documents, "facts": bk.Facts})
	}
	return map[string]any{
		"type":    "memory_status",
		"enabled": st.Enabled,
		"engine": map[string]any{
			"healthy": st.Engine.Healthy, "version": st.Engine.Version,
			"image_digest": st.Engine.ImageDigest, "digest_ok": st.Engine.DigestOK,
		},
		"llm": st.LLM,
		"queue": map[string]any{
			"queued": st.Queue.Queued, "held": st.Queue.Held, "sent": st.Queue.Sent, "failed": st.Queue.Failed,
		},
		"today":             map[string]any{"tokens": st.Today.Tokens, "cap": st.Today.Cap},
		"banks":             banks,
		"recall_failed_24h": st.RecallFailed24h,
	}
}

func memTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func nonNilInts(v []int64) []int64 {
	if v == nil {
		return []int64{}
	}
	return v
}
