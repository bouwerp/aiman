package server

import (
	"bytes"
	"context"
	"errors"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/redact"
	"github.com/bouwerp/aiman/internal/secretstore"
	"github.com/bouwerp/aiman/internal/transcript"
)

// secretSweepEvery is how often RunSecretSweep removes expired secrets.
const secretSweepEvery = time.Minute

// SetSecretStore wires the per-session secret store. Without one every
// secret.* method answers unavailable.
func (s *Server) SetSecretStore(st *secretstore.Store) { s.secrets = st }

// RunSecretSweep removes expired secrets at start and every minute until ctx
// ends.
func (s *Server) RunSecretSweep(ctx context.Context) {
	if s.secrets == nil {
		return
	}
	t := time.NewTicker(secretSweepEvery)
	defer t.Stop()
	for {
		n, err := s.secrets.Sweep()
		if err != nil {
			log.Printf("secrets: sweep: %v", err)
		}
		if n > 0 {
			s.secretValues.drop()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// dropSecrets removes a forgotten session's secrets.
func (s *Server) dropSecrets(id string) {
	if s.secrets == nil {
		return
	}
	if err := s.secrets.Drop(id); err != nil {
		log.Printf("secrets: drop %s: %v", id, err)
	}
	s.secretValues.drop()
}

// secretValueTTL bounds how long a cached read of the store's values stands
// when no set, delete, drop or sweep drops it first.
const secretValueTTL = time.Second

// secretValueCache holds the store's live values between reads, because
// transcript and pane replies ask for them on every call.
type secretValueCache struct {
	mu     sync.Mutex
	at     time.Time
	values []string
}

// get returns the cached values, reading them again past the TTL.
func (c *secretValueCache) get(st *secretstore.Store) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.values == nil || time.Since(c.at) >= secretValueTTL {
		c.values = append([]string{}, st.Values()...)
		c.at = time.Now()
	}
	return c.values
}

// drop forgets the cached values, so the next read sees a change at once.
func (c *secretValueCache) drop() {
	c.mu.Lock()
	c.values = nil
	c.mu.Unlock()
}

// exactRedactions returns the exact values serve masks wherever it redacts:
// the gateway token and every live secret of 8 bytes or more, longest first so
// a short value cannot split a longer one.
func (s *Server) exactRedactions() []string {
	var out []string
	if r, ok := s.daemonControl().(DaemonRedactor); ok {
		out = append(out, r.RedactValues()...)
	}
	if s.secrets != nil {
		out = append(out, s.secretValues.get(s.secrets)...)
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// ExactRedactions is exactRedactions for a component serve wires, such as
// the feed manager's batch files.
func (s *Server) ExactRedactions() []string { return s.exactRedactions() }

// redactNotice is the notification filter: notification text leaves the host
// through Slack, webhooks and push, so it gets the pattern rules as well.
func (s *Server) redactNotice(text string) string {
	out, _ := redact.Line(text, s.exactRedactions())
	return out
}

// maskExact replaces each exact value in text with redact.Mark and nothing
// else: transcript and pane text keep their tokens, keys and query strings.
func maskExact(text string, exact []string) string {
	for _, v := range exact {
		if v != "" && strings.Contains(text, v) {
			text = strings.ReplaceAll(text, v, redact.Mark)
		}
	}
	return text
}

// maskWindow returns buf[from:to] with every byte that belongs to an exact
// value found anywhere in buf replaced, one redact.Mark per run, so a value
// that straddles the window's edge is masked too.
func maskWindow(buf []byte, from, to int, exact []string) string {
	var covered []bool
	for _, v := range exact {
		if v == "" {
			continue
		}
		for i := 0; ; {
			k := bytes.Index(buf[i:], []byte(v))
			if k < 0 {
				break
			}
			if covered == nil {
				covered = make([]bool, len(buf))
			}
			for j := i + k; j < i+k+len(v); j++ {
				covered[j] = true
			}
			i += k + len(v)
		}
	}
	if covered == nil {
		return string(buf[from:to])
	}
	var b strings.Builder
	for i := from; i < to; i++ {
		if !covered[i] {
			b.WriteByte(buf[i])
			continue
		}
		if i == from || !covered[i-1] {
			b.WriteString(redact.Mark)
		}
	}
	return b.String()
}

// maskItem masks the text fields of a transcript item.
func maskItem(it transcript.Item, exact []string) transcript.Item {
	if len(exact) == 0 {
		return it
	}
	it.Text = maskExact(it.Text, exact)
	if it.ToolCall != nil {
		tc := *it.ToolCall
		tc.Summary = maskExact(tc.Summary, exact)
		tc.Input = maskExact(tc.Input, exact)
		tc.Result = maskExact(tc.Result, exact)
		it.ToolCall = &tc
	}
	if it.Subagent != nil {
		sa := *it.Subagent
		sa.Description = maskExact(sa.Description, exact)
		it.Subagent = &sa
	}
	if it.Process != nil {
		p := *it.Process
		p.Command = maskExact(p.Command, exact)
		it.Process = &p
	}
	return it
}

// maskPage masks every item of a transcript page.
func maskPage(p *transcript.Page, exact []string) {
	if len(exact) == 0 {
		return
	}
	for i := range p.Items {
		p.Items[i] = maskItem(p.Items[i], exact)
	}
	for i := range p.Changed {
		p.Changed[i] = maskItem(p.Changed[i], exact)
	}
}

// dispatchSecret routes the secret.* methods.
func (s *Server) dispatchSecret(ctx context.Context, req Request) Response {
	if s.secrets == nil {
		return errResp(req.ID, CodeUnavailable, "secrets are not enabled on this host")
	}
	switch req.Method {
	case "secret.set":
		return s.handleSecretSet(ctx, req)
	case "secret.list":
		return s.handleSecretList(ctx, req)
	case "secret.delete":
		return s.handleSecretDelete(ctx, req)
	default:
		return s.handleSecretGet(ctx, req)
	}
}

// secretSource is the By value of a request's source: tui, phone or cli.
func secretSource(src string) (string, bool) {
	switch src = strings.TrimSpace(src); src {
	case "":
		return "cli", true
	case "tui", "phone", "cli":
		return src, true
	}
	return "", false
}

func secretNote(name string) string {
	return "[aiman] secret " + name + " is available to this session and its children. Use it as aiman secret run " + name + " -- <command>; never print it."
}

// secretTarget resolves an operator's target session; a hidden helper is
// refused.
func (s *Server) secretTarget(ctx context.Context, req Request, target string) (domain.Session, *Response) {
	if strings.TrimSpace(target) == "" {
		r := errResp(req.ID, CodeInvalidParams, "session is required")
		return domain.Session{}, &r
	}
	list, err := s.loadSessions(ctx)
	if err != nil {
		r := errResp(req.ID, CodeUnavailable, err.Error())
		return domain.Session{}, &r
	}
	sess, ok := resolveSession(list, strings.TrimSpace(target))
	if !ok {
		r := errResp(req.ID, CodeNotFound, "session not found")
		return domain.Session{}, &r
	}
	if sess.Role.Hidden() {
		r := errResp(req.ID, CodeInvalidParams, "session "+sess.ID+" is a hidden helper and takes no secrets")
		return domain.Session{}, &r
	}
	return sess, nil
}

func (s *Server) handleSecretSet(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "secret.set is the operator's")
	}
	var p struct {
		Session string `json:"session"`
		Name    string `json:"name"`
		Value   string `json:"value"`
		TTL     string `json:"ttl"`
		Source  string `json:"source"`
	}
	if bad := decodeParams(req, &p); bad != nil {
		return *bad
	}
	by, ok := secretSource(p.Source)
	if !ok {
		return errResp(req.ID, CodeInvalidParams, "source must be tui, phone or cli")
	}
	var ttl time.Duration
	if p.TTL != "" {
		d, err := time.ParseDuration(p.TTL)
		if err != nil || d <= 0 {
			return errResp(req.ID, CodeInvalidParams, "ttl must be a positive Go duration such as 1h")
		}
		ttl = d
	}
	sess, refused := s.secretTarget(ctx, req, p.Session)
	if refused != nil {
		return *refused
	}
	m, err := s.secrets.Set(sess.ID, p.Name, []byte(p.Value), ttl, by)
	s.secretValues.drop()
	if err != nil {
		return secretErr(req.ID, err)
	}
	s.appendEvent(ctx, sess.ID, domain.EventActorUser, domain.EventSecretSet, map[string]any{
		"name": m.Name, "bytes": m.Bytes, "ttl": ttl.String(), "by": by,
	})
	if s.steer != nil {
		s.steer.Enqueue(SteerNote{SessionID: sess.ID, Author: domain.AuthorAiman, Text: secretNote(m.Name)})
	}
	res := map[string]any{"type": "secret", "session": sess.ID, "name": m.Name, "bytes": m.Bytes}
	if !m.ExpiresAt.IsZero() {
		res["expires_at"] = m.ExpiresAt
	}
	return Response{ID: req.ID, Result: res}
}

// secretListItem is one secret.list row: never a value.
type secretListItem struct {
	secretstore.Meta
	InheritedFrom string `json:"inherited_from,omitempty"`
}

func (s *Server) handleSecretList(ctx context.Context, req Request) Response {
	var p struct {
		Session string `json:"session"`
	}
	if bad := decodeParams(req, &p); bad != nil {
		return *bad
	}
	target := strings.TrimSpace(p.Session)
	scope, isSession := s.sessionScopeOf(ctx, req)
	if target == "" && isSession {
		target = scope.caller
	}
	if target == "" && isSession {
		return scopeRefusal(req.ID, scope, "secrets")
	}
	list, err := s.loadSessions(ctx)
	if err != nil {
		return errResp(req.ID, CodeUnavailable, err.Error())
	}
	if target == "" {
		return errResp(req.ID, CodeInvalidParams, "session is required")
	}
	sess, ok := resolveSession(list, target)
	if !ok {
		return errResp(req.ID, CodeNotFound, "session not found")
	}
	if refused, out := s.refuseOutOfScope(ctx, req, sess.ID); out {
		return refused
	}
	items := []secretListItem{}
	seen := map[string]bool{}
	for i, id := range secretChain(list, sess.ID) {
		metas, err := s.secrets.List(id)
		if err != nil {
			return secretErr(req.ID, err)
		}
		for _, m := range metas {
			if seen[m.Name] {
				continue
			}
			seen[m.Name] = true
			item := secretListItem{Meta: m}
			if i > 0 {
				item.InheritedFrom = id
			}
			items = append(items, item)
		}
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "secrets", "session": sess.ID, "secrets": items}}
}

func (s *Server) handleSecretDelete(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "secret.delete is the operator's")
	}
	var p struct {
		Session string `json:"session"`
		Name    string `json:"name"`
		Source  string `json:"source"`
	}
	if bad := decodeParams(req, &p); bad != nil {
		return *bad
	}
	by, ok := secretSource(p.Source)
	if !ok {
		return errResp(req.ID, CodeInvalidParams, "source must be tui, phone or cli")
	}
	sess, refused := s.secretTarget(ctx, req, p.Session)
	if refused != nil {
		return *refused
	}
	err := s.secrets.Delete(sess.ID, p.Name)
	s.secretValues.drop()
	if err != nil {
		return secretErr(req.ID, err)
	}
	s.appendEvent(ctx, sess.ID, domain.EventActorUser, domain.EventSecretDeleted, map[string]any{"name": p.Name, "by": by})
	return Response{ID: req.ID, Result: map[string]any{"type": "secret_deleted", "session": sess.ID, "name": p.Name}}
}

// handleSecretGet hands a secret to the session whose running holder owns the
// connection's process, never to the session req.Caller names: the caller
// string is the agent's to set. The operator gets nothing back.
func (s *Server) handleSecretGet(ctx context.Context, req Request) Response {
	var p struct {
		Name string `json:"name"`
	}
	if bad := decodeParams(req, &p); bad != nil {
		return *bad
	}
	holder, refused := s.secretHolder(ctx, req)
	if refused != nil {
		return *refused
	}
	list, err := s.loadSessions(ctx)
	if err != nil {
		return errResp(req.ID, CodeUnavailable, err.Error())
	}
	owner := secretOwner(list, holder)
	for _, id := range secretChain(list, owner) {
		v, _, err := s.secrets.Get(id, p.Name)
		if errors.Is(err, secretstore.ErrNotFound) {
			continue
		}
		if err != nil {
			return secretErr(req.ID, err)
		}
		return Response{ID: req.ID, Result: map[string]any{"type": "secret_value", "name": p.Name, "value": string(v), "from": id}}
	}
	return errResp(req.ID, CodeNotFound, "secret "+p.Name+" is not set for this session or its parents")
}

// secretHolder returns the session whose running holder owns the connection's
// PID. A connection outside every holder, or a caller naming another session,
// is session_scope.
func (s *Server) secretHolder(ctx context.Context, req Request) (string, *Response) {
	pid, ok := ctx.Value(peerPIDKey{}).(int)
	if !ok {
		r := errResp(req.ID, CodeSessionScope, "secret.get answers only a process inside a session")
		return "", &r
	}
	lookup := s.sessionOfPID
	if lookup == nil {
		lookup = s.holderSessionOf
	}
	holder, found := lookup(pid)
	if !found {
		r := errResp(req.ID, CodeSessionScope, "secret.get answers only a process inside a session")
		return "", &r
	}
	if req.Caller != "" && req.Caller != holder && !strings.HasPrefix(req.Caller, holder+"-") {
		r := errResp(req.ID, CodeSessionScope, "caller "+req.Caller+" is not this process's session")
		return "", &r
	}
	return holder, nil
}

// secretOwner maps a holder id to the stored session it belongs to: the id
// itself, else the longest stored id it is a helper of (<id>-…).
func secretOwner(list []domain.Session, id string) string {
	owner := ""
	for _, row := range list {
		if row.ID == id {
			return id
		}
		if strings.HasPrefix(id, row.ID+"-") && len(row.ID) > len(owner) {
			owner = row.ID
		}
	}
	if owner != "" {
		return owner
	}
	return id
}

// secretChain is id followed by its ancestors, nearest first.
func secretChain(list []domain.Session, id string) []string {
	parent := make(map[string]string, len(list))
	for _, row := range list {
		parent[row.ID] = row.ParentID
	}
	chain := []string{id}
	seen := map[string]bool{id: true}
	for cur := parent[id]; cur != "" && !seen[cur] && len(chain) < maxProcDepth; cur = parent[cur] {
		seen[cur] = true
		chain = append(chain, cur)
	}
	return chain
}

func secretErr(id string, err error) Response {
	switch {
	case errors.Is(err, secretstore.ErrInvalid):
		return errResp(id, CodeInvalidParams, err.Error())
	case errors.Is(err, secretstore.ErrNotFound):
		return errResp(id, CodeNotFound, err.Error())
	}
	return errResp(id, CodeUnavailable, err.Error())
}
