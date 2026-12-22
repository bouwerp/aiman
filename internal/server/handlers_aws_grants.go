package server

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"sync"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
)

// grantsRecord is what serve keeps of a profile's last grants change.
type grantsRecord struct {
	Version    string `json:"version"`
	Statements int    `json:"statements"`
}

// grantsStore remembers each profile's last grants count and version in a
// small JSON file so a restart keeps them. It never holds the document.
type grantsStore struct {
	path string
	mu   sync.Mutex
	recs map[string]grantsRecord
}

func (g *grantsStore) loadLocked() {
	if g.recs != nil {
		return
	}
	g.recs = map[string]grantsRecord{}
	if raw, err := os.ReadFile(g.path); err == nil {
		_ = json.Unmarshal(raw, &g.recs)
		if g.recs == nil {
			g.recs = map[string]grantsRecord{}
		}
	}
}

func (g *grantsStore) get(profile string) (grantsRecord, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.loadLocked()
	r, ok := g.recs[profile]
	return r, ok
}

func (g *grantsStore) set(profile string, r grantsRecord) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.loadLocked()
	g.recs[profile] = r
	raw, err := json.Marshal(g.recs)
	if err != nil {
		return err
	}
	tmp := g.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, g.path)
}

func (a *awsState) overlayGrants(rows []awsProfileStatus) {
	for i := range rows {
		if r, ok := a.grants.get(rows[i].Profile); ok {
			n, v := r.Statements, r.Version
			rows[i].GrantsCount, rows[i].GrantsVersion = &n, &v
		}
	}
}

// handleAWSSessionPolicySpec answers the managed policy's identity and the
// lock statements a client must keep in it. Read only.
func (s *Server) handleAWSSessionPolicySpec(req Request) Response {
	a := s.aws
	if a == nil {
		return awsUnavailable(req)
	}
	var p struct {
		Profile string `json:"profile"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return errResp(req.ID, CodeInvalidParams, "invalid params")
	}
	d, ok := a.delegation(p.Profile)
	if !ok {
		return errResp(req.ID, CodeInvalidParams, "profile is not delegated on this host")
	}
	if d.AccountID == "" {
		return errResp(req.ID, CodeAWSNoConsole, "profile has no account_id")
	}
	if len(d.Regions) == 0 {
		return errResp(req.ID, CodeInvalidParams, "profile has no regions")
	}
	stmts, err := awsdelegation.SessionLockStatements(d.Regions)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, "profile's regions are invalid")
	}
	res := map[string]any{
		"type":            "aws_session_policy_spec",
		"profile":         p.Profile,
		"policy_name":     awsdelegation.SessionPolicyName(p.Profile),
		"path":            awsdelegation.SessionPolicyPath,
		"policy_arn":      awsdelegation.SessionPolicyARN(d.AccountID, p.Profile),
		"lock_statements": stmts,
		"max_bytes":       awsdelegation.MaxManagedPolicyBytes,
	}
	if r, ok := a.grants.get(p.Profile); ok {
		res["grants_version"] = r.Version
		res["grants_count"] = r.Statements
	}
	return Response{ID: req.ID, Result: res}
}

// handleAWSGrantsChanged records a client's grants change. Operator only.
func (s *Server) handleAWSGrantsChanged(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "only the operator may report a grants change")
	}
	a := s.aws
	if a == nil {
		return awsUnavailable(req)
	}
	var p struct {
		Profile    string `json:"profile"`
		Version    string `json:"version"`
		Statements *int   `json:"statements"`
		SHA256     string `json:"sha256"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || p.Statements == nil || *p.Statements < 0 || p.Version == "" || p.SHA256 == "" {
		return errResp(req.ID, CodeInvalidParams, "profile, version, statements and sha256 are required")
	}
	if _, ok := a.delegation(p.Profile); !ok {
		return errResp(req.ID, CodeInvalidParams, "profile is not delegated on this host")
	}
	if err := a.grants.set(p.Profile, grantsRecord{Version: p.Version, Statements: *p.Statements}); err != nil {
		log.Printf("aws.grants_changed %s: record failed", p.Profile)
	}
	s.appendEvent(context.Background(), domain.AWSLoginLedger, domain.EventActorUser, domain.EventAWSGrantsChanged, map[string]any{
		"profile": p.Profile, "version": p.Version, "statements": *p.Statements, "sha256": p.SHA256,
	})
	return Response{ID: req.ID, Result: map[string]any{"type": "aws_grants_changed"}}
}
