package usecase

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"

	infraAgent "github.com/bouwerp/aiman/internal/infra/agent"
)

// opencode_whatsnew.txt is OpenCode 2.4.3 in a scratch XDG_STATE_HOME whose
// tui/highlights.json said {"seen":"2.4.0"} (a version older than the binary),
// ANSI stripped. The modal draws over the home screen, so the composer shows
// through at its left edge. opencode_ready.txt is the screen after esc.

func TestOpenCodeWhatsNewMatchesWithEsc(t *testing.T) {
	d, ok := infraAgent.MatchUpdateDialog(bootFixture(t, "opencode_whatsnew"))
	if !ok || d.Key != "esc" {
		t.Fatalf("MatchUpdateDialog = %+v, %v; want an esc dialog", d, ok)
	}
}

// The composer is visible under the notice. The boot wait must dismiss the
// notice before it reports ready or types the prompt into it.
func TestBootWaitDismissesOpenCodeWhatsNewBeforeReady(t *testing.T) {
	f := newFakeBoot(t)
	f.screen["modal"] = bootFixture(t, "opencode_whatsnew")
	f.screen["ready"] = bootFixture(t, "opencode_ready")
	f.next["modal/esc"] = "ready"
	out, keys := f.run("modal")
	if strings.Join(keys, ",") != "esc" {
		t.Fatalf("keys = %v, want exactly one esc", keys)
	}
	assertNoConfirmKey(t, keys)
	if got := bootOutcome(out); got != "update:1" {
		t.Fatalf("outcome = %q, want update:1\n%s", got, out)
	}
}

// A ready pane whose output quotes the notice's title is not the notice.
func TestOpenCodeReadyPaneMentioningTitleDoesNotMatch(t *testing.T) {
	screen := bootFixture(t, "opencode_ready") + "\n  What's new in 2.4.3\n  ok enter\n"
	if d, ok := infraAgent.MatchUpdateDialog(screen); ok {
		t.Fatalf("matched %+v on a ready pane", d)
	}
	screen = "  What's new in 2.4.3\n" + bootFixture(t, "opencode_ready")
	if d, ok := infraAgent.MatchUpdateDialog(screen); ok {
		t.Fatalf("matched %+v on a ready pane", d)
	}
}

func TestOpenCodeWhatsNewRuleIgnoresOtherAgents(t *testing.T) {
	for _, name := range []string{"codex_ready", "codex_splash", "codex_after_esc", "codex_typed", "codex_submitted", "deepcode_after_esc", "qwen_ready", "opencode_ready"} {
		if d, ok := infraAgent.MatchUpdateDialog(bootFixture(t, name)); ok {
			t.Errorf("%s matched %+v", name, d)
		}
	}
	// The OpenCode pattern must not fire on other agents' dialogs either.
	for _, name := range []string{"codex_update", "codex_hooks_review", "codex_model_gone", "deepcode_update"} {
		d, ok := infraAgent.MatchUpdateDialog(bootFixture(t, name))
		if ok && d.Agent == "opencode" {
			t.Errorf("%s matched the OpenCode rule %+v", name, d)
		}
	}
}

func TestOpenCodeWhatsNewPatternWithGrep(t *testing.T) {
	var d infraAgent.UpdateDialog
	for _, x := range infraAgent.UpdateDialogs {
		if x.Agent == "opencode" {
			d = x
		}
	}
	if d.Re == "" {
		t.Fatal("no opencode dialog")
	}
	n := infraAgent.UpdateDialogTailLines
	if !grepMatches(t, d.Re, captureJSON(t, tailRows(bootFixture(t, "opencode_whatsnew"), n))) {
		t.Errorf("grep -E %q misses the live notice", d.Re)
	}
	if grepMatches(t, d.Re, captureJSON(t, tailRows(bootFixture(t, "opencode_ready"), n))) {
		t.Errorf("grep -E %q matches the ready screen", d.Re)
	}
}

func grepMatches(t *testing.T, re string, data []byte) bool {
	t.Helper()
	cmd := exec.Command("grep", "-qE", re)
	cmd.Stdin = bytes.NewReader(data)
	return cmd.Run() == nil
}
