package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/handoverchild"
)

func hovID(run, title string) string {
	sum := sha256.Sum256([]byte(run + "\n" + title))
	return "hov-" + hex.EncodeToString(sum[:8])
}

// Handover candidates go through the session put path: the worker's repo
// bank, its taint, redaction, source handover and tier cold (spec 16.1).
func TestHandoverCandidateTakesWorkerTaint(t *testing.T) {
	r := mnsRig(t, contextstore.TierConfig{})
	ctx := context.Background()
	if r.srv.handoverNotePut == nil {
		t.Fatal("SetNotes did not set the handover note putter")
	}
	r.srv.appendEvent(ctx, mnsA, domain.EventActorAgent, domain.EventPeerNote, map[string]any{"from": mnsB})
	token := "ghp_" + strings.Repeat("B", 36)
	err := serverNotes{s: r.srv}.PutNote(ctx, handoverchild.NoteRequest{
		SessionID: mnsA, RunID: "run1", Repo: "Owner/App", Group: "g1", Issue: "ABC-1",
		Candidate: domain.MemoryCandidate{Type: domain.ContextTypeProcedure, Title: "Restart serve", Body: "Use host restart. " + token},
		Source:    domain.NoteSourceHandover, Tier: domain.NoteTierCold,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := r.get(t, hovID("run1", "Restart serve"))
	mnsEq(t, "bank", got.Tier.Bank, "repo:owner__app")
	mnsEq(t, "tier", got.Tier.Tier, "cold")
	mnsEq(t, "source", got.Provenance.Source, "handover")
	mnsEq(t, "taint", got.Provenance.Taint, "strong")
	mnsEq(t, "session", got.Provenance.Session, mnsA)
	mnsEq(t, "vendor", got.Provenance.Vendor, "claude")
	if !reflect.DeepEqual(got.Provenance.TaintReasons, []string{"peer_note"}) {
		t.Errorf("reasons = %v", got.Provenance.TaintReasons)
	}
	if strings.Contains(got.Note.Body, token) {
		t.Error("token stored in the body")
	}

	// A clean worker's candidate is clean, and a gone worker keeps the run's bank.
	if err := (serverNotes{s: r.srv}).PutNote(ctx, handoverchild.NoteRequest{
		SessionID: mnsC, RunID: "run2", Repo: "owner/app",
		Candidate: domain.MemoryCandidate{Title: "Clean lesson", Body: "b"}, Source: domain.NoteSourceHandover, Tier: domain.NoteTierCold,
	}); err != nil {
		t.Fatal(err)
	}
	mnsEq(t, "clean taint", r.get(t, hovID("run2", "Clean lesson")).Provenance.Taint, "clean")
	if err := (serverNotes{s: r.srv}).PutNote(ctx, handoverchild.NoteRequest{
		SessionID: "gone1", RunID: "run3", Repo: "owner/lib",
		Candidate: domain.MemoryCandidate{Title: "Gone lesson", Body: "b"}, Source: domain.NoteSourceHandover, Tier: domain.NoteTierCold,
	}); err != nil {
		t.Fatal(err)
	}
	mnsEq(t, "gone worker bank", r.get(t, hovID("run3", "Gone lesson")).Tier.Bank, "repo:owner__lib")
}
