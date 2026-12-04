package server

import (
	"context"
	"log"

	"github.com/bouwerp/aiman/internal/artifact"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// eventArtifactDefaultsSet records an operator change of the host's default
// share list on domain.ArtifactsLedger: counts and the switch, never the
// addresses.
const eventArtifactDefaultsSet domain.EventKind = "artifact.defaults_set"

// ArtifactDefaultsNote is the Access limit every defaults answer carries: a
// stored default signs nobody in.
const ArtifactDefaultsNote = "Cloudflare Access admits only the viewers set at setup. " +
	"To let a default email or domain sign in, run aiman artifact setup --viewer EMAIL or --viewer-domain DOMAIN. " +
	"Defaults apply to new artifacts only; use aiman artifact share for pages that exist."

// ArtifactDefaultsStore keeps the host's default share list.
// config.HostArtifactsStore (artifacts.yaml under its lock) implements it.
// Only the share fields are read or written through it here.
type ArtifactDefaultsStore interface {
	Load() (config.ArtifactsConfig, error)
	Update(fn func(*config.ArtifactsConfig) error) (config.ArtifactsConfig, error)
}

// SetArtifactDefaults attaches the default share store. Without it new
// artifacts start with no share list and the defaults methods answer
// unavailable.
func (s *Server) SetArtifactDefaults(st ArtifactDefaultsStore) {
	s.artifactDefaults = st
}

// newArtifactShare is the share list of a new artifact: the host's defaults,
// or none for a design page while share_design_pages is off. A store that
// cannot be read gives no share list, so a failure never widens a page.
func (s *Server) newArtifactShare(designPage bool) artifact.ShareList {
	if s.artifactDefaults == nil {
		return artifact.ShareList{}
	}
	a, err := s.artifactDefaults.Load()
	if err != nil {
		log.Printf("artifact defaults: %v; publishing with no share list", err)
		return artifact.ShareList{}
	}
	if designPage && !a.DesignPagesShared() {
		return artifact.ShareList{}
	}
	share, err := artifact.ShareList{Emails: a.ShareEmails, Domains: a.ShareDomains}.Clean()
	if err != nil {
		log.Printf("artifact defaults: %v; publishing with no share list", err)
		return artifact.ShareList{}
	}
	return share
}

func artifactDefaultsResult(a config.ArtifactsConfig) map[string]any {
	share, _ := artifact.ShareList{Emails: a.ShareEmails, Domains: a.ShareDomains}.Clean()
	return map[string]any{
		"type": "artifact_defaults", "share": share,
		"design_pages": a.DesignPagesShared(), "note": ArtifactDefaultsNote,
	}
}

// handleArtifactDefaults answers artifact.defaults (any caller) and
// artifact.defaults_set (the operator's). A key left out of defaults_set
// keeps its value; an empty list clears it.
func (s *Server) handleArtifactDefaults(ctx context.Context, req Request) Response {
	if req.Method == "artifact.defaults_set" {
		if _, isSession := s.sessionScopeOf(ctx, req); isSession {
			return errResp(req.ID, CodeNeedsOperator, "artifact.defaults_set is the operator's")
		}
	}
	if s.artifactDefaults == nil {
		return errResp(req.ID, CodeUnavailable, "artifact defaults are not configured on this host")
	}
	if req.Method == "artifact.defaults" {
		a, err := s.artifactDefaults.Load()
		if err != nil {
			return errResp(req.ID, CodeUnavailable, err.Error())
		}
		return Response{ID: req.ID, Result: artifactDefaultsResult(a)}
	}
	var p struct {
		Emails      *[]string `json:"emails"`
		Domains     *[]string `json:"domains"`
		DesignPages *bool     `json:"design_pages"`
	}
	if bad := decodeParams(req, &p); bad != nil {
		return *bad
	}
	var in artifact.ShareList
	if p.Emails != nil {
		in.Emails = *p.Emails
	}
	if p.Domains != nil {
		in.Domains = *p.Domains
	}
	clean, err := in.Clean()
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	a, err := s.artifactDefaults.Update(func(a *config.ArtifactsConfig) error {
		if p.Emails != nil {
			a.ShareEmails = nilIfEmpty(clean.Emails)
		}
		if p.Domains != nil {
			a.ShareDomains = nilIfEmpty(clean.Domains)
		}
		if p.DesignPages != nil {
			v := *p.DesignPages
			a.ShareDesignPages = &v
		}
		return nil
	})
	if err != nil {
		return errResp(req.ID, CodeUnavailable, err.Error())
	}
	s.appendEvent(ctx, domain.ArtifactsLedger, domain.EventActorUser, eventArtifactDefaultsSet, map[string]any{
		"set_emails": p.Emails != nil, "set_domains": p.Domains != nil, "set_design_pages": p.DesignPages != nil,
		"emails": len(a.ShareEmails), "domains": len(a.ShareDomains), "design_pages": a.DesignPagesShared(),
	})
	return Response{ID: req.ID, Result: artifactDefaultsResult(a)}
}

func nilIfEmpty(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	return in
}
