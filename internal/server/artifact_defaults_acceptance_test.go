// Acceptance tests for docs/specs/ART-STYLE.md piece P (default sharing). Do not edit.

package server

// Seam: serve keeps the host's default share list behind
//
//	type ArtifactDefaultsStore interface {
//		Load() (config.ArtifactsConfig, error)
//		Update(fn func(*config.ArtifactsConfig) error) (config.ArtifactsConfig, error)
//	}
//	func (s *Server) SetArtifactDefaults(st ArtifactDefaultsStore)
//
// config.HostArtifactsStore{Home} (artifacts.yaml under its lock) implements
// it; serve wires it in artifact_serve.go. Only the share fields
// (ShareEmails, ShareDomains, ShareDesignPages) are read or written here.
// The publish result's artifact object gains "share" (artifact.ShareList).

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/artifact"
	"github.com/bouwerp/aiman/internal/design"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
)

type defaultsReply struct {
	Type        string             `json:"type"`
	Share       artifact.ShareList `json:"share"`
	DesignPages bool               `json:"design_pages"`
	Note        string             `json:"note"`
}

func defaultsServer(t *testing.T) (*Server, *memBucket, string, config.HostArtifactsStore) {
	t.Helper()
	srv, b, wt := artifactServer(t)
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store, err := artifact.OpenSQLStore(db)
	if err != nil {
		t.Fatal(err)
	}
	srv.SetArtifactPublisher(&artifact.Publisher{Bucket: b, Store: store, Host: "aiman.fyi", CanWrite: srv.ArtifactCanWrite})
	st := config.HostArtifactsStore{Home: t.TempDir()}
	srv.SetArtifactDefaults(st)
	return srv, b, wt, st
}

func metaShare(t *testing.T, b *memBucket, id string) artifact.ShareList {
	t.Helper()
	var m artifact.Meta
	if err := json.Unmarshal(b.objs["a/"+id+"/meta.json"], &m); err != nil {
		t.Fatal(err)
	}
	return m.Share
}

func TestArtifactDefaultsRPCs(t *testing.T) {
	srv, _, _, st := defaultsServer(t)

	var d defaultsReply
	rpcOK(t, srv, "s1", "artifact.defaults", map[string]any{}, &d) // any caller reads
	if d.Type != "artifact_defaults" || len(d.Share.Emails)+len(d.Share.Domains) != 0 || !d.DesignPages {
		t.Fatalf("fresh defaults %+v", d)
	}
	if !strings.Contains(d.Note, "aiman artifact setup --viewer") {
		t.Fatalf("note must name the Access step: %q", d.Note)
	}

	rpcOK(t, srv, "", "artifact.defaults_set", map[string]any{"emails": []string{"Lead@Partner.com"}, "domains": []string{"Example.COM"}}, &d)
	if !slices.Equal(d.Share.Emails, []string{"lead@partner.com"}) || !slices.Equal(d.Share.Domains, []string{"example.com"}) {
		t.Fatalf("set both %+v", d)
	}
	if !strings.Contains(d.Note, "aiman artifact setup --viewer") {
		t.Fatalf("defaults_set note %q", d.Note)
	}

	steps := []struct {
		name       string
		params     map[string]any
		emails     []string
		domains    []string
		designOpen bool
	}{
		{"left-out domains keep", map[string]any{"emails": []string{"b@y.com"}}, []string{"b@y.com"}, []string{"example.com"}, true},
		{"empty list clears", map[string]any{"domains": []string{}}, []string{"b@y.com"}, []string{}, true},
		{"design pages only", map[string]any{"design_pages": false}, []string{"b@y.com"}, []string{}, false},
	}
	for _, s := range steps {
		rpcOK(t, srv, "", "artifact.defaults_set", s.params, &d)
		if !slices.Equal(d.Share.Emails, s.emails) || !slices.Equal(d.Share.Domains, s.domains) || d.DesignPages != s.designOpen {
			t.Fatalf("%s: %+v", s.name, d)
		}
	}
	stored, err := st.Load()
	if err != nil || !slices.Equal(stored.ShareEmails, []string{"b@y.com"}) || len(stored.ShareDomains) != 0 || stored.DesignPagesShared() {
		t.Fatalf("stored %+v %v", stored, err)
	}

	if resp := rpc(t, srv, "", "artifact.defaults_set", map[string]any{"emails": []string{"not-an-email"}}); resp.Error == nil || resp.Error.Code != CodeInvalidParams {
		t.Fatalf("bad email: %+v", resp.Error)
	}
	if resp := rpc(t, srv, "s1", "artifact.defaults_set", map[string]any{"emails": []string{"evil@z.com"}, "design_pages": true}); resp.Error == nil || resp.Error.Code != CodeNeedsOperator {
		t.Fatalf("session set: %+v", resp.Error)
	}
	after, err := st.Load()
	if err != nil || !slices.Equal(after.ShareEmails, []string{"b@y.com"}) || after.DesignPagesShared() {
		t.Fatalf("refused sets changed the store: %+v %v", after, err)
	}

	// The ledger counts, never addresses.
	lister, ok := srv.repo.(sessionEventLister)
	if !ok {
		t.Fatal("repository has no ledger")
	}
	rows, err := lister.ListSessionEvents(context.Background(), domain.ArtifactsLedger, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range rows {
		if string(r.Kind) != "artifact.defaults_set" {
			continue
		}
		n++
		if strings.Contains(string(r.Payload), "@") || strings.Contains(string(r.Payload), "example.com") {
			t.Fatalf("ledger row carries an address: %s", r.Payload)
		}
	}
	if n != 4 {
		t.Fatalf("want 4 artifact.defaults_set rows, got %d", n)
	}
}

func TestArtifactPublishTakesDefaults(t *testing.T) {
	srv, b, _, _ := defaultsServer(t)
	rpcOK(t, srv, "", "artifact.defaults_set", map[string]any{"emails": []string{"lead@partner.com"}, "domains": []string{"example.com"}}, nil)

	var pub struct {
		Type     string `json:"type"`
		Artifact struct {
			ID    string             `json:"id"`
			Share artifact.ShareList `json:"share"`
		} `json:"artifact"`
	}
	rpcOK(t, srv, "s1", "artifact.publish", map[string]any{"page": "report/index.html"}, &pub)
	id := pub.Artifact.ID
	if !slices.Equal(pub.Artifact.Share.Emails, []string{"lead@partner.com"}) || !slices.Equal(pub.Artifact.Share.Domains, []string{"example.com"}) {
		t.Fatalf("result share %+v", pub.Artifact.Share)
	}
	if got := metaShare(t, b, id); !slices.Equal(got.Emails, []string{"lead@partner.com"}) || !slices.Equal(got.Domains, []string{"example.com"}) {
		t.Fatalf("meta share %+v", got)
	}

	// A new version keeps the artifact's list when the defaults change.
	rpcOK(t, srv, "", "artifact.defaults_set", map[string]any{"emails": []string{}, "domains": []string{"other.com"}}, nil)
	rpcOK(t, srv, "s1", "artifact.publish", map[string]any{"page": "report/index.html", "id": id}, &pub)
	if got := metaShare(t, b, id); !slices.Equal(got.Emails, []string{"lead@partner.com"}) || !slices.Equal(got.Domains, []string{"example.com"}) {
		t.Fatalf("new version changed the share: %+v", got)
	}

	// private skips the defaults.
	rpcOK(t, srv, "s1", "artifact.publish", map[string]any{"page": "report/index.html", "private": true}, &pub)
	if got := metaShare(t, b, pub.Artifact.ID); len(got.Emails)+len(got.Domains) != 0 {
		t.Fatalf("private artifact shared: %+v", got)
	}
	if len(pub.Artifact.Share.Emails)+len(pub.Artifact.Share.Domains) != 0 {
		t.Fatalf("private result share %+v", pub.Artifact.Share)
	}
}

// Q7 A: a design page takes the defaults while share_design_pages is on (the
// default) and not when it is off.
func TestDesignPublishTakesDefaultsOnlyWithSwitch(t *testing.T) {
	srv, b, wt, _ := defaultsServer(t)
	if err := os.WriteFile(filepath.Join(wt, "d.md"), []byte("# Plan\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv.SetDesignPublisher(&design.Publisher{Home: t.TempDir(), Run: design.ExecRun})
	rpcOK(t, srv, "", "artifact.defaults_set", map[string]any{"emails": []string{"lead@partner.com"}}, nil)

	var out struct {
		Design design.Result `json:"design"`
	}
	rpcOK(t, srv, "s1", "design.publish", map[string]any{"file": "d.md", "key": "on"}, &out)
	if got := metaShare(t, b, out.Design.Artifact); !slices.Equal(got.Emails, []string{"lead@partner.com"}) {
		t.Fatalf("design page with switch on: %+v", got)
	}

	rpcOK(t, srv, "", "artifact.defaults_set", map[string]any{"design_pages": false}, nil)
	rpcOK(t, srv, "s1", "design.publish", map[string]any{"file": "d.md", "key": "off"}, &out)
	if got := metaShare(t, b, out.Design.Artifact); len(got.Emails)+len(got.Domains) != 0 {
		t.Fatalf("design page with switch off: %+v", got)
	}
}
