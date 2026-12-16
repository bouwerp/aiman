package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/agent"
)

// steerLeaseTTL is how long a claimed batch stays invisible to other claims
// and to typing before an unacked lease returns its notes to the queue.
const steerLeaseTTL = 60 * time.Second

// steerClaimMaxBytes is the default and largest cap on the vendor hook's whole
// stdout for one claim.
const steerClaimMaxBytes = 8000

// steerClaimHeader opens every claimed batch.
const steerClaimHeader = "[aiman] notes queued for you while you worked:"

// steerClaimVendors are the hook and plugin kinds steer.claim accepts. text
// is a plugin that injects plain text; the rest print a hook JSON object.
var steerClaimVendors = []string{"claude", "codex", "copilot", "grok", "agy", "text"}

// SteerClaimRequest is what an agent's hook asks for.
type SteerClaimRequest struct {
	// Vendor is the agent kind: claude, codex, copilot, grok, agy or text.
	Vendor string
	// Event is the hook event, e.g. PostToolUse.
	Event string
	// MaxBytes caps the hook's whole stdout; 0 or over 8000 is 8000.
	MaxBytes int
}

// SteerClaim is a leased batch. All fields are empty when nothing was claimed.
type SteerClaim struct {
	Lease string  `json:"lease"`
	IDs   []int64 `json:"ids"`
	Text  string  `json:"text"`
}

// steerLease is a claimed batch waiting for its ack.
type steerLease struct {
	session string
	seqs    []uint64
	ids     []int64
	vendor  string
	event   string
	bytes   int
	expires time.Time
}

// SteerHookDelivery is an acked claim, for the ledger.
type SteerHookDelivery struct {
	IDs   []int64 `json:"ids"`
	Via   string  `json:"via"`
	Event string  `json:"event"`
	Bytes int     `json:"bytes"`
}

// steerVia names how an acked claim reached the agent.
func steerVia(vendor string) string {
	if vendor == "text" {
		return "plugin"
	}
	return "hook"
}

// claimOutputBytes is the size of the Claude-shaped hook output carrying text,
// which every vendor's cap is measured against.
func claimOutputBytes(event, text string) int {
	b, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": event, "additionalContext": text,
	}})
	if err != nil {
		return len(text)
	}
	return len(b)
}

// claimable reports whether a hook may take q: not a peer note, not typed
// already, not leased, and small enough to fit a claim on its own.
func claimable(q queuedNote) bool {
	return q.rec.Author != domain.AuthorPeer && q.submittedAt.IsZero() && q.lease == "" &&
		claimOutputBytes("PostToolUse", steerClaimHeader+"\n"+q.rec.Text) <= steerClaimMaxBytes
}

// typeable is the part of the queue the typed path may take: every note not
// held by a lease.
func typeable(pending []queuedNote) []queuedNote {
	var out []queuedNote
	for _, q := range pending {
		if q.lease == "" {
			out = append(out, q)
		}
	}
	return out
}

func newLeaseID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// Claim leases the session's claimable notes, oldest first, as one text that
// fits the cap. A note too large for the cap on its own stays for the typed
// path; the batch stops at the first note that does not fit beside the rest,
// so notes are never split or reordered within a claim. A session whose typed
// delivery holds the session lock answers empty at once.
func (s *steerer) Claim(sessionID string, req SteerClaimRequest) SteerClaim {
	if s == nil {
		return SteerClaim{}
	}
	s.mu.Lock()
	st := s.sessions[sessionID]
	s.mu.Unlock()
	if st == nil || !st.deliverMu.TryLock() {
		return SteerClaim{}
	}
	defer st.deliverMu.Unlock()

	maxBytes := req.MaxBytes
	if maxBytes <= 0 || maxBytes > steerClaimMaxBytes {
		maxBytes = steerClaimMaxBytes
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if st.forgotten || s.sessions[sessionID] != st {
		return SteerClaim{}
	}
	text := steerClaimHeader
	var picked []int
	for i, q := range st.pending {
		if q.rec.Author == domain.AuthorPeer || !q.submittedAt.IsZero() || q.lease != "" {
			continue
		}
		if claimOutputBytes(req.Event, steerClaimHeader+"\n"+q.rec.Text) > maxBytes {
			continue
		}
		next := text + "\n" + q.rec.Text
		if claimOutputBytes(req.Event, next) > maxBytes {
			break
		}
		text = next
		picked = append(picked, i)
	}
	if len(picked) == 0 {
		return SteerClaim{}
	}

	id := newLeaseID()
	l := &steerLease{session: sessionID, vendor: req.Vendor, event: req.Event, bytes: len(text), expires: s.now().Add(steerLeaseTTL)}
	for _, i := range picked {
		st.pending[i].lease = id
		l.seqs = append(l.seqs, st.pending[i].seq)
		if st.pending[i].rec.ID != 0 {
			l.ids = append(l.ids, st.pending[i].rec.ID)
		}
	}
	s.leases[id] = l
	s.syncFlagLocked(sessionID, st)
	return SteerClaim{Lease: id, IDs: slices.Clone(l.ids), Text: text}
}

// leaseSession names the session a live lease belongs to.
func (s *steerer) leaseSession(lease string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.leases[lease]
	if l == nil {
		return "", false
	}
	return l.session, true
}

// Ack marks a leased batch delivered. It is false for an unknown, already
// acked or expired lease, and when the store mark fails; the notes then go
// back to the queue.
func (s *steerer) Ack(lease string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	l := s.leases[lease]
	if l == nil {
		s.mu.Unlock()
		return false
	}
	if !s.now().Before(l.expires) {
		s.expireLocked(lease, l)
		s.mu.Unlock()
		s.Kick(l.session)
		return false
	}
	// The notes keep the lease mark until the store answers, so neither a
	// claim nor the typed path takes them meanwhile.
	delete(s.leases, lease)
	s.mu.Unlock()

	at := s.now()
	ctx, cancel := context.WithTimeout(context.Background(), steerOpTimeout)
	markErr := s.store.MarkSteerNotesDelivered(ctx, l.ids, at)
	cancel()

	s.mu.Lock()
	st := s.sessions[l.session]
	if st == nil || st.forgotten {
		s.mu.Unlock()
		return markErr == nil
	}
	if markErr != nil {
		s.releaseLocked(lease, st)
		st.lastError = markErr.Error()
		s.syncFlagLocked(l.session, st)
		s.mu.Unlock()
		s.Kick(l.session)
		return false
	}
	st.pending = slices.DeleteFunc(st.pending, func(q queuedNote) bool { return q.lease == lease })
	st.lastDelivered = at
	st.held = ""
	st.lastError = ""
	queued := len(st.pending)
	s.syncFlagLocked(l.session, st)
	s.mu.Unlock()

	via := steerVia(l.vendor)
	s.publish(SessionEvent{Type: "steer", ID: l.session, Queued: &queued, DeliveredAt: at.Format(time.RFC3339Nano), Via: via})
	if s.onHookDelivered != nil {
		s.onHookDelivered(l.session, SteerHookDelivery{IDs: l.ids, Via: via, Event: l.event, Bytes: l.bytes})
	}
	return true
}

// expireLeases returns the notes of every lease past its TTL to the queue.
// Run calls it on each tick.
func (s *steerer) expireLeases() {
	if s == nil {
		return
	}
	now := s.now()
	var kicked []string
	s.mu.Lock()
	for id, l := range s.leases {
		if now.Before(l.expires) {
			continue
		}
		s.expireLocked(id, l)
		kicked = append(kicked, l.session)
	}
	s.mu.Unlock()
	for _, id := range kicked {
		s.Kick(id)
	}
}

// expireLocked drops a lease and returns its notes. Callers hold s.mu.
func (s *steerer) expireLocked(id string, l *steerLease) {
	delete(s.leases, id)
	if st := s.sessions[l.session]; st != nil {
		s.releaseLocked(id, st)
		s.syncFlagLocked(l.session, st)
	}
}

// releaseLocked clears a lease mark from the session's notes. Callers hold
// s.mu.
func (s *steerer) releaseLocked(lease string, st *steerSession) {
	for i := range st.pending {
		if st.pending[i].lease == lease {
			st.pending[i].lease = ""
		}
	}
}

// dropLeasesLocked forgets every lease of a session. Callers hold s.mu.
func (s *steerer) dropLeasesLocked(sessionID string) {
	for id, l := range s.leases {
		if l.session == sessionID {
			delete(s.leases, id)
		}
	}
}

// flagDir holds one empty file per session with claimable notes, so a hook
// can skip the socket when nothing is queued.
func (s *steerer) flagDir() string { return filepath.Join(s.dir, "pending") }

// flagName is the flag's file name for a session id, false for an id that is
// not a plain file name.
func flagName(id string) bool {
	return id != "" && id != "." && id != ".." && filepath.Base(id) == id
}

// syncFlagLocked creates or removes the session's flag to match the queue.
// Callers hold s.mu.
func (s *steerer) syncFlagLocked(id string, st *steerSession) {
	if s.dir == "" || !flagName(id) {
		return
	}
	if st != nil && !st.forgotten && slices.ContainsFunc(st.pending, claimable) {
		s.touchFlag(id)
		return
	}
	s.removeFlag(id)
}

func (s *steerer) touchFlag(id string) {
	if err := os.MkdirAll(s.flagDir(), 0o700); err != nil {
		log.Printf("steer: flag dir: %v", err)
		return
	}
	if err := os.WriteFile(filepath.Join(s.flagDir(), id), nil, 0o600); err != nil {
		log.Printf("steer: flag %s: %v", id, err)
	}
}

func (s *steerer) removeFlag(id string) {
	if s.dir == "" || !flagName(id) {
		return
	}
	if err := os.Remove(filepath.Join(s.flagDir(), id)); err != nil && !os.IsNotExist(err) {
		log.Printf("steer: remove flag %s: %v", id, err)
	}
}

// rebuildFlagsLocked makes the flag directory match the queue: stale flags go
// and missing ones are created. Callers hold s.mu.
func (s *steerer) rebuildFlagsLocked() {
	if s.dir == "" {
		return
	}
	entries, err := os.ReadDir(s.flagDir())
	if err != nil && !os.IsNotExist(err) {
		log.Printf("steer: read flag dir: %v", err)
	}
	for _, e := range entries {
		if st := s.sessions[e.Name()]; st == nil || st.forgotten || !slices.ContainsFunc(st.pending, claimable) {
			s.removeFlag(e.Name())
		}
	}
	for id, st := range s.sessions {
		s.syncFlagLocked(id, st)
	}
}

// --- RPC ---

// handleSteerClaim serves steer.claim and steer.ack. Both come only from the
// session's own process: the hook runs inside the agent's holder.
func (s *Server) handleSteerClaim(ctx context.Context, req Request) Response {
	if s.steer == nil {
		return errResp(req.ID, CodeInvalidParams, errSteeringDisabled.Error())
	}
	var p struct {
		Session  string `json:"session"`
		Vendor   string `json:"vendor"`
		Event    string `json:"event"`
		MaxBytes int    `json:"max_bytes"`
		Lease    string `json:"lease"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, CodeInvalidParams, "bad params: "+err.Error())
		}
	}
	self, refused := s.steerClaimant(ctx, req, p.Session)
	if refused != nil {
		return *refused
	}
	if req.Method == "steer.ack" {
		if p.Lease == "" {
			return errResp(req.ID, CodeInvalidParams, "lease is required")
		}
		acked := false
		if owner, ok := s.steer.leaseSession(p.Lease); ok && owner == self {
			acked = s.steer.Ack(p.Lease)
		}
		return Response{ID: req.ID, Result: map[string]any{"type": "steer_ack", "acked": acked}}
	}

	if s.steerHooksOff.Load() {
		return errResp(req.ID, CodeInvalidParams, "steer hooks are off on this host (sessions.steer_hooks)")
	}
	if !slices.Contains(steerClaimVendors, p.Vendor) {
		return errResp(req.ID, CodeInvalidParams, "vendor must be one of claude, codex, copilot, grok, agy or text")
	}
	if p.Event == "" {
		return errResp(req.ID, CodeInvalidParams, "event is required")
	}
	if p.MaxBytes < 0 {
		return errResp(req.ID, CodeInvalidParams, "max_bytes must not be negative")
	}
	if s.steerForgotten(ctx, self) {
		return errResp(req.ID, CodeInvalidParams, "session "+self+" was forgotten")
	}
	c := s.steer.Claim(self, SteerClaimRequest{Vendor: p.Vendor, Event: p.Event, MaxBytes: p.MaxBytes})
	if c.IDs == nil {
		c.IDs = []int64{}
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "steer_claim", "lease": c.Lease, "ids": c.IDs, "text": c.Text}}
}

// steerClaimant is the session whose running holder owns the connection's
// PID. A named caller or session must be that session; anyone else, the
// operator included, is session_scope.
func (s *Server) steerClaimant(ctx context.Context, req Request, session string) (string, *Response) {
	refuse := func(msg string) (string, *Response) {
		r := errResp(req.ID, CodeSessionScope, msg)
		return "", &r
	}
	pid, ok := ctx.Value(peerPIDKey{}).(int)
	if !ok {
		return refuse(req.Method + " comes only from the session's own process")
	}
	lookup := s.sessionOfPID
	if lookup == nil {
		lookup = s.holderSessionOf
	}
	holder, found := lookup(pid)
	if !found {
		return refuse(req.Method + " comes only from the session's own process")
	}
	if req.Caller != "" && req.Caller != holder {
		return refuse("caller " + req.Caller + " is not this process's session")
	}
	if session != "" && session != holder && !s.sessionNamed(ctx, holder, session) {
		return refuse(req.Method + " may only take the caller's own notes")
	}
	return holder, nil
}

// sessionNamed reports whether the stored row id is called name.
func (s *Server) sessionNamed(ctx context.Context, id, name string) bool {
	if s.repo == nil {
		return false
	}
	row, err := s.repo.Get(ctx, id)
	return err == nil && row != nil && row.Name == name
}

// steerForgotten reports whether serve tombstoned the session. A failed lookup
// counts as not forgotten.
func (s *Server) steerForgotten(ctx context.Context, id string) bool {
	t, ok := s.repo.(tombstones)
	if !ok {
		return false
	}
	gone, err := t.IsForgotten(ctx, id)
	return err == nil && gone
}

// SetSteerDir sets the root of the steering flag files. Call it before
// EnableTodos; serve passes ~/.aiman/steer.
func (s *Server) SetSteerDir(root string) { s.steerDir = root }

// SetSteerHooks turns steer.claim on or off, from sessions.steer_hooks. It is
// on until called.
func (s *Server) SetSteerHooks(on bool) {
	s.steerHooksOff.Store(!on)
	if !on && s.steer != nil {
		// Quiet notes held for a claim path must now be typed.
		s.steer.Kick("")
	}
}

// steerPromptClaimVendors are the agents whose prompt hook claims queued
// notes. P2 owns agenthook.steerPromptVendors; keep the two in step.
var steerPromptClaimVendors = map[string]bool{"claude": true}

// hasClaimPath reports whether the session's agent claims notes at its next
// prompt: steer hooks are on and the agent is in the prompt-claim set.
func (s *Server) hasClaimPath(id string) bool {
	if s.steerHooksOff.Load() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sess, ok := s.steerSession(ctx, id)
	return ok && steerPromptClaimVendors[agent.BaseOf(sess.AgentName)]
}

// recordSteerHookDelivery writes the ledger row of an acked claim: ids, via,
// event and bytes, never the text.
func (s *Server) recordSteerHookDelivery(sessionID string, d SteerHookDelivery) {
	s.appendEvent(context.Background(), sessionID, domain.EventActorAgent, domain.EventSteerDelivered, d)
}
