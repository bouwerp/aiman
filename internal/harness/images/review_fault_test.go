package images_test

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/harness/images"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// errModelGone is what the Docker runner answers for an agent that exits
// with an error before it gives a report.
var errModelGone = errors.New("the review agent exited 1: ERROR: The 'gpt-5.6-sol' model is not supported when using Codex with a ChatGPT account.")

// failModel fails every run whose entrypoint names model.
func failModel(model string) func(images.ReviewContainer) error {
	return func(c images.ReviewContainer) error {
		if slices.Contains(c.Entrypoint, model) {
			return errModelGone
		}
		return nil
	}
}

func runModels(runs []images.ReviewContainer) []string {
	var out []string
	for _, c := range runs {
		for _, m := range []string{"gpt-5.6-sol", "gpt-6-luna", "opus", "sonnet"} {
			if slices.Contains(c.Entrypoint, m) {
				out = append(out, m)
			}
		}
	}
	return out
}

// An agent that exits with an error is the host's fault: the record is a
// retryable failure, it keeps the scans, says the agent's error first, and
// the next request vets the digest again without a new digest.
func TestReviewAgentExitIsRetryableAndKeepsScans(t *testing.T) {
	f := newReviewFixture(t, bothFamilies, cleanReport)
	f.runner.fail = failModel("gpt-5.6-sol")
	f.scanner.Set(images.ScanStageCVE, images.StageResult{High: []string{"CVE-2026-1"}})
	img := f.push("redis:7", "a")
	_, _ = f.ensure(t, "redis:7", "s1", false)
	rec := f.record(t, img)
	if rec.State != images.StateFailed || !rec.Retryable {
		t.Fatalf("record = %s retryable=%v (%v), want a retryable failure", rec.State, rec.Retryable, rec.Reasons)
	}
	if rec.Scan.ModelVerdict != "" {
		t.Fatalf("verdict = %q: an agent error is never a verdict", rec.Scan.ModelVerdict)
	}
	if !slices.Equal(rec.Scan.High, []string{"CVE-2026-1"}) || rec.Scan.SBOM == "" {
		t.Fatalf("scan = %+v, want the CVE and static results kept", rec.Scan)
	}
	if len(rec.Reasons) != 1 || !strings.Contains(rec.Reasons[0], "is not supported") {
		t.Fatalf("reasons = %q, want the agent's error", rec.Reasons)
	}
	if len(f.notes.Decided) == 0 {
		t.Fatalf("the notifier heard nothing")
	}
	// The next request vets again.
	f.runner.fail = nil
	_, _ = f.ensure(t, "redis:7", "s1", false)
	if rec := f.record(t, img); rec.State != images.StatePendingApproval || rec.Scan.ModelVerdict != images.VerdictClean {
		t.Fatalf("after a second request: %s %q, want a new vetting with a verdict", rec.State, rec.Scan.ModelVerdict)
	}
}

// Before it gives up, the review tries the next independent smart entry.
func TestReviewFallsBackToNextIndependentEntry(t *testing.T) {
	smart := []config.PreferredAgent{{Agent: "codex", Model: "gpt-5.6-sol"}, {Agent: "claude", Model: "opus"}, {Agent: "codex", Model: "gpt-6-luna"}}
	f := newReviewFixture(t, smart, cleanReport)
	f.runner.fail = failModel("gpt-5.6-sol")
	img := f.push("redis:7", "a")
	_, _ = f.ensure(t, "redis:7", "s1", false)
	rec := f.record(t, img)
	if got := runModels(f.runner.runs); !slices.Equal(got, []string{"gpt-5.6-sol", "gpt-6-luna"}) {
		t.Fatalf("runs = %v, want the failing codex entry, then the next codex entry; never claude", got)
	}
	if rec.State != images.StatePendingApproval || rec.Scan.ReviewModel != "gpt-6-luna" || rec.Scan.Independent == nil || !*rec.Scan.Independent {
		t.Fatalf("record = %s scan %+v, want the fallback's independent verdict", rec.State, rec.Scan)
	}
}

// The fallback never drops to a reviewer of the requester's own family.
func TestReviewFallbackKeepsTheFamilyRule(t *testing.T) {
	f := newReviewFixture(t, bothFamilies, cleanReport)
	f.runner.fail = failModel("gpt-5.6-sol")
	img := f.push("redis:7", "a")
	_, _ = f.ensure(t, "redis:7", "s1", false)
	rec := f.record(t, img)
	if got := runModels(f.runner.runs); !slices.Equal(got, []string{"gpt-5.6-sol"}) {
		t.Fatalf("runs = %v, want only codex: claude is the session's family", got)
	}
	if rec.State != images.StateFailed || !rec.Retryable || rec.Scan.ModelVerdict != "" {
		t.Fatalf("record = %s retryable=%v verdict %q", rec.State, rec.Retryable, rec.Scan.ModelVerdict)
	}
}

// Scans that block still block when no review agent could run.
func TestReviewAgentFailureStillBlocksOnScans(t *testing.T) {
	f := newReviewFixture(t, bothFamilies, cleanReport)
	f.runner.fail = failModel("gpt-5.6-sol")
	f.scanner.Set(images.ScanStageStatic, images.StageResult{StaticHits: []string{"clamav: Eicar"}})
	img := f.push("redis:7", "a")
	_, _ = f.ensure(t, "redis:7", "s1", false)
	rec := f.record(t, img)
	if rec.State != images.StateBlocked || rec.Retryable || rec.Scan.ModelVerdict != "" {
		t.Fatalf("record = %s retryable=%v verdict %q (%v), want blocked", rec.State, rec.Retryable, rec.Scan.ModelVerdict, rec.Reasons)
	}
	if _, err := os.Stat(rec.Scan.Report); err != nil {
		t.Fatalf("scan report not written: %v", err)
	}
}

// Every attempt is kept in the review report.
func TestReviewReportKeepsEveryAttempt(t *testing.T) {
	smart := []config.PreferredAgent{{Agent: "codex", Model: "gpt-5.6-sol"}, {Agent: "codex", Model: "gpt-6-luna"}}
	f := newReviewFixture(t, smart, cleanReport)
	f.runner.fail = failModel("gpt-5.6-sol")
	img := f.push("redis:7", "a")
	_, _ = f.ensure(t, "redis:7", "s1", false)
	rec := f.record(t, img)
	raw, err := os.ReadFile(rec.Scan.ReviewReport)
	if err != nil {
		t.Fatal(err)
	}
	b := string(raw)
	for _, want := range []string{"gpt-5.6-sol", "is not supported", "gpt-6-luna", "Verdict: clean"} {
		if !strings.Contains(b, want) {
			t.Errorf("review report lacks %q:\n%s", want, b)
		}
	}
}
