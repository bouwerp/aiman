package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/bouwerp/aiman/internal/agenthook"
	"github.com/bouwerp/aiman/internal/domain"
	infraAgent "github.com/bouwerp/aiman/internal/infra/agent"
	"github.com/bouwerp/aiman/internal/infra/remotefile"
	"github.com/bouwerp/aiman/internal/infra/skills"
	"github.com/bouwerp/aiman/internal/pane"
	"github.com/bouwerp/aiman/internal/shellx"
)

// TerminalExecutor is the slice of RemoteExecutor the terminal-routing helpers
// need. ssh.Manager satisfies it; tests use focused mocks.
type TerminalExecutor interface {
	Execute(ctx context.Context, cmd string) (string, error)
	WriteFile(ctx context.Context, path string, content []byte) error
}

// remoteAimanPreamble makes the serve-installed binary resolvable over
// non-interactive SSH (it lives in ~/.local/bin), and puts the user npm
// prefix ahead of the system one so an agent moved there by
// agents.move_prefix wins over a root-owned copy.
const remoteAimanPreamble = `export PATH="$HOME/.local/bin:$HOME/.npm-global/bin:$PATH"; `

// PTYSpec is what flow_manager hands to the remote `aiman pty create`.
type PTYSpec struct {
	ID      string
	Name    string
	Dir     string
	Command string
	Env     map[string]string
	// NoUpdateGuard leaves out the env that disables the agent's own
	// updater (agents.update.mode off).
	NoUpdateGuard bool
	// Role and ParentID go to the holder, so pty.list reports a hidden
	// helper as one before serve has saved its row.
	Role     domain.SessionRole
	ParentID string
}

// WriteMuseSessionID records the Aiman session id where a Muse hook can read
// it. Muse does not pass AIMAN_ID through to hook commands.
func WriteMuseSessionID(ctx context.Context, remote TerminalExecutor, workdir, agentCmd, sessionID string) {
	if remote == nil || infraAgent.CommandBase(agentCmd) != "muse" {
		return
	}
	id := strings.TrimSpace(sessionID)
	dir := strings.TrimSpace(workdir)
	if id == "" || dir == "" {
		return
	}
	_, _ = remotefile.WriteIfChanged(ctx, remote, filepath.Join(dir, domain.AimanSessionIDFileName), []byte(id+"\n"))
}

// ApplyKiloAllowEnv writes the auto-allow config and sets the env keys
// Kilo CLI reads for it. Create and restart both have to do this, or Kilo
// prompts for permission or exits.
func ApplyKiloAllowEnv(ctx context.Context, remote TerminalExecutor, agentCmd string, env map[string]string) {
	lower := strings.ToLower(agentCmd)
	if remote == nil || env == nil || !strings.Contains(lower, "kilo") {
		return
	}
	_ = remote.WriteFile(ctx, "/tmp/kilo-aiman.json", []byte(`{"permission":"allow"}`))
	env["KILO_CONFIG"] = "/tmp/kilo-aiman.json"
	env["KILO_CONFIG_CONTENT"] = `{"permission":"allow"}`
}

// CreatePTYSession launches a session inside the remote serve daemon's PTY
// runtime. Params travel as a JSON file to keep secrets out of argv.
func CreatePTYSession(ctx context.Context, remote TerminalExecutor, spec PTYSpec) error {
	if err := domain.CheckLaunchDir(spec.Dir); err != nil {
		return err
	}
	params := map[string]any{
		"id":      spec.ID,
		"name":    spec.Name,
		"dir":     spec.Dir,
		"command": spec.Command,
	}
	if spec.Role != "" {
		params["role"] = string(spec.Role)
	}
	if spec.ParentID != "" {
		params["parent_id"] = spec.ParentID
	}
	env := map[string]string{}
	for k, v := range spec.Env {
		env[k] = v
	}
	LaunchEnv(env, spec.Command, spec.NoUpdateGuard)
	if len(env) > 0 {
		params["env"] = env
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("pty params: %w", err)
	}
	path := ptyParamsPath(spec.ID)
	if err := preparePTYParams(ctx, remote, path); err != nil {
		return err
	}
	if err := remote.WriteFile(ctx, path, raw); err != nil {
		// A partial write can hold secrets. Best effort: the write error is the one to report.
		_, _ = remote.Execute(ctx, fmt.Sprintf("rm -f %q", path))
		return fmt.Errorf("write pty params: %w", err)
	}
	out, err := remote.Execute(ctx, remoteAimanPreamble+fmt.Sprintf("aiman pty create --params-file %s; rm -f %s", shellx.QuoteHomePath(path), shellx.QuoteHomePath(path)))
	if err != nil {
		return fmt.Errorf("pty create: %s: %w", strings.TrimSpace(out), err)
	}
	return nil
}

// ptyParamsDir holds pty params files, which carry the session's environment
// and secrets. It is left for the remote to expand: both executors' WriteFile
// resolve a leading $HOME, and shell commands quote it with shellx.QuoteHomePath.
const ptyParamsDir = "$HOME/.aiman/tmp"

func ptyParamsPath(id string) string {
	return ptyParamsDir + "/aiman-pty-" + id + ".json"
}

// preparePTYParams creates the file empty and private before any content goes
// in, because WriteFile keeps an existing file's mode and otherwise creates under
// the remote's default umask.
func preparePTYParams(ctx context.Context, remote TerminalExecutor, path string) error {
	prepare := fmt.Sprintf("umask 077 && mkdir -p %[1]s && chmod 700 %[1]s && : > %[2]s && chmod 600 %[2]s", shellx.QuoteHomePath(ptyParamsDir), shellx.QuoteHomePath(path))
	if out, err := remote.Execute(ctx, prepare); err != nil {
		return fmt.Errorf("prepare pty params: %s: %w", strings.TrimSpace(out), err)
	}
	return nil
}

// mergeUpdateGuardEnv adds the env that disables the agent's own updater
// (infraAgent.GuardFor). This is the one place guard env enters a session; a
// key the caller already set is never overwritten.
func mergeUpdateGuardEnv(env map[string]string, command string) {
	for k, v := range infraAgent.GuardFor(infraAgent.BaseOf(command)).Env {
		if _, set := env[k]; !set {
			env[k] = v
		}
	}
}

// CapturePTYPane returns recent output from a remote PTY session.
func CapturePTYPane(ctx context.Context, remote TerminalExecutor, id string, lines int) (string, error) {
	out, err := remote.Execute(ctx, remoteAimanPreamble+fmt.Sprintf("aiman pty capture %s --lines %d", shellx.Quote(id), lines))
	if err != nil {
		return "", fmt.Errorf("pty capture: %w", err)
	}
	return extractPTYText(out), nil
}

// Terminal size floors. A session narrower or shorter than a classic terminal
// leaves agent TUIs unusable — they assume 80x24 and start dropping columns of
// their own — so fitting a session to a small panel stops here and lets the
// panel scroll instead.
const (
	MinTerminalCols = 80
	MinTerminalRows = 24
)

// ClampTerminalSize applies the floors, reporting whether the request was
// usable at all.
func ClampTerminalSize(cols, rows int) (int, int, bool) {
	if cols <= 0 || rows <= 0 {
		return 0, 0, false
	}
	return max(cols, MinTerminalCols), max(rows, MinTerminalRows), true
}

// ResizeSessionTerminal re-sizes the session's PTY, so the agent repaints its
// UI at the given width instead of at whatever size the terminal that last
// attached happened to be. It reports whether the resize was actually applied.
// Attaching sends the client's own size as part of the handshake, so nothing
// has to be restored afterwards. A legacy tmux row returns its
// *domain.LegacyTmuxError.
func ResizeSessionTerminal(ctx context.Context, remote TerminalExecutor, s domain.Session, cols, rows int) (bool, error) {
	cols, rows, ok := ClampTerminalSize(cols, rows)
	if !ok {
		return false, fmt.Errorf("resize: cols and rows must both be positive")
	}
	if s.IsLegacyTmux() {
		return false, domain.NewLegacyTmuxError(s)
	}
	return ResizePTYSession(ctx, remote, terminalID(s), cols, rows)
}

// ResizePTYSession sets a remote PTY session's window size.
//
// applied is false when a client is attached: shrinking the session to the
// dashboard preview must not resize a fullscreen attach out from under the
// operator.
func ResizePTYSession(ctx context.Context, remote TerminalExecutor, id string, cols, rows int) (bool, error) {
	out, err := remote.Execute(ctx, remoteAimanPreamble+fmt.Sprintf(
		"aiman pty resize %s --cols %d --rows %d", shellx.Quote(id), cols, rows))
	if err != nil {
		return false, fmt.Errorf("pty resize: %s: %w", strings.TrimSpace(out), err)
	}
	return parsePTYResizeApplied(out), nil
}

// parsePTYResizeApplied reads the applied flag from `aiman pty resize` JSON.
// A missing flag is treated as applied so older remotes still fit the preview.
func parsePTYResizeApplied(out string) bool {
	var result struct {
		Applied *bool `json:"applied"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &result); err != nil {
		return true
	}
	if result.Applied != nil && !*result.Applied {
		return false
	}
	return true
}

// SendPTYFile types the contents of a remote file into the session and presses
// Return.
//
// The Return is a second write after a pause, not a "\r" appended to the text.
// An agent TUI that receives the text and the Return in one read treats the lot
// as a paste and inserts a newline instead of submitting, which left every
// prompt sitting in the input box unsent.
func SendPTYFile(ctx context.Context, remote TerminalExecutor, id, remotePath string) error {
	return SendPTYFileConfirmed(ctx, remote, id, remotePath, "")
}

// submitAttempts is how many Returns a composer that will not clear may get,
// the first included.
//
// Live-observed on a host running ~10 concurrent agent sessions: three long
// (multi-KB) follow-up prompts to already-running Codex sessions each left a
// complete, correctly-typed prompt sitting in the composer, unsubmitted — the
// old 3-attempt/~6s budget ran out before the terminal settled enough to take
// Return as submit, not because Return was never delivered (a Return sent
// manually well after the fact submitted cleanly every time, first try).
const submitAttempts = 6

// submitSettle is how long to let the agent redraw before deciding whether the
// composer cleared.
var submitSettle = 2 * time.Second

// initialSettle is how long to wait after typing before the first Return, so
// a long paste has time to finish rendering before Return risks landing mid-
// paste and being read as a literal newline instead of submit.
var initialSettle = 2 * time.Second

// formatSleepSeconds renders d as an argument to the POSIX `sleep` builtin,
// which accepts fractional seconds.
func formatSleepSeconds(d time.Duration) string {
	return strconv.FormatFloat(d.Seconds(), 'f', -1, 64)
}

// SendPTYFileConfirmed types a remote file into the session, presses Return, and
// checks that the text actually left the composer — pressing Return again if it
// did not.
//
// One Return is not reliable. Agents drop input while they are mid-render or
// still booting, so a prompt could sit in the input box fully typed and never
// submitted, which looks from the outside like the agent ignoring its
// instructions. marker is a distinctive tail of the prompt: while it is still
// visible at the bottom of the pane, the turn has not started.
//
// An empty marker skips the check — Return is sent once, as before. Confirmation
// is best-effort: a pane that cannot be captured is not a reason to fail a
// delivery that may well have worked.
//
// Every outcome is logged (session id, attempts, elapsed): a submit this
// heuristic-driven has no other way to leave evidence of a boot slow enough to
// exhaust the retry budget, or an unrecognised composer shape that never
// confirms even though the agent did receive the prompt.
func SendPTYFileConfirmed(ctx context.Context, remote TerminalExecutor, id, remotePath, marker string) error {
	start := time.Now()
	if _, err := remote.Execute(ctx, remoteAimanPreamble+fmt.Sprintf(
		"aiman pty input %[1]s --file %[2]s && sleep %[3]s && aiman pty input %[1]s --key enter",
		shellx.Quote(id), shellx.Quote(remotePath), formatSleepSeconds(initialSettle))); err != nil {
		log.Printf("prompt-deliver session=%s send failed after %s: %v", id, time.Since(start), err)
		return err
	}
	label := "prompt-deliver session=" + id
	if submitMarker(marker) == "" {
		log.Printf("%s sent (no marker to confirm)", label)
		return nil
	}
	_ = confirmSubmit(ctx, label, start, marker, DefaultSubmitTiming(),
		func(ctx context.Context) (string, error) { return CapturePTYPane(ctx, remote, id, 0) },
		func(ctx context.Context) error {
			_, err := remote.Execute(ctx, remoteAimanPreamble+fmt.Sprintf("aiman pty input %s --key enter", shellx.Quote(id)))
			return err
		})
	return nil
}

// SubmitTiming is the budget for submitting a typed prompt: the pause before
// the first Return, the pause before each check that the composer cleared,
// and how many Returns the prompt may get, the first included.
type SubmitTiming struct {
	Initial  time.Duration
	Settle   time.Duration
	Attempts int
}

// DefaultSubmitTiming is the budget the confirmed prompt paths use. See
// submitAttempts and initialSettle for why it is this long.
func DefaultSubmitTiming() SubmitTiming {
	return SubmitTiming{Initial: initialSettle, Settle: submitSettle, Attempts: submitAttempts}
}

// TypeAndSubmit types a prompt with typeText, waits timing.Initial, presses
// Return with enter, and presses it again while capture shows the prompt still
// in the composer, up to timing.Attempts Returns in all. It returns the time
// taken just before the first Return, so a caller can tell agent reports about
// this prompt from earlier ones.
//
// progress skips work a previous attempt already did. A context cancel during
// the wait after typing still presses Return, on a context that cancel cannot
// abort, so the text is not left in the composer for a second type. A cancel
// during confirm returns ErrSubmitUnconfirmed: Return went in, but that is not
// a successful delivery. Giving up after the attempt budget is still success,
// because the text was submitted and typing it again would duplicate it.
func TypeAndSubmit(ctx context.Context, prompt string, timing SubmitTiming, progress SubmitProgress,
	typeText, enter func(context.Context) error,
	capture func(context.Context) (string, error),
) (time.Time, error) {
	if !progress.SubmitAt.IsZero() {
		return confirmOnly(ctx, prompt, timing, progress.SubmitAt, capture, enter)
	}
	if !progress.Typed {
		if err := typeText(ctx); err != nil {
			return time.Time{}, err
		}
	}
	return submitTyped(ctx, prompt, timing, enter, capture)
}

// SubmitProgress is how far an earlier attempt got with the same text.
// A retry passes it back so a note already in the composer is not typed again.
type SubmitProgress struct {
	Typed    bool
	SubmitAt time.Time
}

// ErrTypedNotSubmitted means the text is in the composer and Return was not
// pressed. Retrying must submit that text, not type it again.
var ErrTypedNotSubmitted = errors.New("prompt typed but not submitted")

// ErrSubmitUnconfirmed means Return was pressed but confirmation was canceled.
// That is not a successful delivery, and a retry must not type the text again.
var ErrSubmitUnconfirmed = errors.New("submit unconfirmed")

// submitAfterCancel is how long Return may take after the caller's context
// has ended. The text is already in the composer; this only presses Return.
const submitAfterCancel = 5 * time.Second

func confirmOnly(ctx context.Context, prompt string, timing SubmitTiming, submitAt time.Time,
	capture func(context.Context) (string, error), enter func(context.Context) error,
) (time.Time, error) {
	if err := confirmSubmit(ctx, "", submitAt, prompt, timing, capture, enter); err != nil {
		return submitAt, fmt.Errorf("%w: %w", ErrSubmitUnconfirmed, err)
	}
	return submitAt, nil
}

func submitTyped(ctx context.Context, prompt string, timing SubmitTiming,
	enter func(context.Context) error, capture func(context.Context) (string, error),
) (time.Time, error) {
	enterCtx := ctx
	if err := sleepCtx(ctx, timing.Initial); err != nil {
		// A cancel here has already left the text in the composer. Press Return
		// anyway so the next attempt does not type it a second time.
		var cancel context.CancelFunc
		enterCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), submitAfterCancel)
		defer cancel()
	}
	submitAt := time.Now()
	if err := enter(enterCtx); err != nil {
		return time.Time{}, fmt.Errorf("%w: %w", ErrTypedNotSubmitted, err)
	}
	if err := confirmSubmit(ctx, "", submitAt, prompt, timing, capture, enter); err != nil {
		return submitAt, fmt.Errorf("%w: %w", ErrSubmitUnconfirmed, err)
	}
	return submitAt, nil
}

// confirmSubmit is the shared confirm loop after the first Return: while the
// tail of prompt still sits on the composer line, wait and press Return again.
// A non-empty label logs each outcome. A pane that cannot be read is not an
// error: the delivery may well have worked. A canceled context is an error,
// so a caller does not treat an unfinished confirm as success.
func confirmSubmit(ctx context.Context, label string, start time.Time, prompt string, timing SubmitTiming,
	capture func(context.Context) (string, error),
	enter func(context.Context) error,
) error {
	logf := func(format string, args ...any) {
		if label != "" {
			log.Printf(label+" "+format, args...)
		}
	}
	marker := submitMarker(prompt)
	if marker == "" {
		return nil
	}
	for attempt := 1; attempt < timing.Attempts; attempt++ {
		if err := sleepCtx(ctx, timing.Settle); err != nil {
			logf("confirm canceled after attempt %d/%d: %v", attempt, timing.Attempts, err)
			return err
		}
		out, err := capture(ctx)
		if err != nil {
			if ctx.Err() != nil {
				logf("confirm canceled after attempt %d/%d: %v", attempt, timing.Attempts, ctx.Err())
				return ctx.Err()
			}
			logf("pane unreadable at attempt %d/%d, assuming delivered: %v", attempt, timing.Attempts, err)
			return nil
		}
		if !composerStillHolds(out, marker) {
			logf("submitted after %d/%d attempts (%s)", attempt, timing.Attempts, time.Since(start))
			return nil
		}
		logf("composer still holds prompt at attempt %d/%d, retrying Enter", attempt, timing.Attempts)
		if err := enter(ctx); err != nil {
			if ctx.Err() != nil {
				logf("confirm canceled after attempt %d/%d: %v", attempt, timing.Attempts, ctx.Err())
				return ctx.Err()
			}
			logf("retry Enter failed at attempt %d/%d: %v", attempt, timing.Attempts, err)
			return nil
		}
	}
	logf("gave up after %d attempts (%s) — composer may still hold the prompt", timing.Attempts, time.Since(start))
	return nil
}

// PromptStillInComposer reports whether prompt is still sitting unsent on the
// composer line of pane, using the same tail-of-prompt check as the confirm
// loops here. An empty prompt never counts as held.
func PromptStillInComposer(pane, prompt string) bool {
	return composerStillHolds(pane, submitMarker(prompt))
}

// submitMarker is the tail of the prompt to look for in the composer.
//
// The tail rather than the head: agents wrap and scroll a long prompt, so the
// beginning may be off screen while the end sits on the composer line. Very
// short prompts are matched whole; an empty one disables the check.
func submitMarker(prompt string) string {
	prompt = strings.TrimSpace(strings.ReplaceAll(prompt, "\n", " "))
	if prompt == "" {
		return ""
	}
	r := []rune(prompt)
	const markerRunes = 24
	if len(r) > markerRunes {
		r = r[len(r)-markerRunes:]
	}
	return strings.TrimSpace(string(r))
}

// composerStillHolds reports whether marker is still sitting in the input box
// at the bottom of the pane, not merely present in scrollback.
// Codex/Grok echo the submitted prompt into the transcript above an empty
// input box; a whole-pane match would look stuck forever and keep pressing
// Return into the next turn. So the check starts at the last row that opens
// with a prompt glyph (› or ❯, inside Grok's │ frame too), the input box, and
// reads it with the rows below: a wrapped prompt continues there, and Codex's
// model footer and Claude's status line sit there without the marker.
// Whitespace and frame bars are ignored, since agents wrap long prompts
// mid-word. A pane with no glyph row falls back to its last non-empty row.
func composerStillHolds(rawPane, marker string) bool {
	marker = squashComposerText(marker)
	if marker == "" {
		return false
	}
	text := strings.TrimRight(pane.StripANSI(rawPane), "\n")
	if text == "" {
		return false
	}
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		row := strings.TrimLeft(lines[i], " \t│")
		if strings.HasPrefix(row, "›") || strings.HasPrefix(row, "❯") {
			return strings.Contains(squashComposerText(strings.Join(lines[i:], "\n")), marker)
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return strings.Contains(squashComposerText(line), marker)
		}
	}
	return false
}

// squashComposerText drops whitespace and frame bars, so text wrapped over
// several rows of an input box compares equal to the prompt it came from.
func squashComposerText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == '│' {
			return -1
		}
		return r
	}, s)
}

// sleepCtx waits for d, or returns early when the context ends.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// KillPTYSession stops and removes a remote PTY session. Kill errors when the
// session already exited, which is treated as success.
func KillPTYSession(ctx context.Context, remote TerminalExecutor, id string) error {
	if strings.TrimSpace(id) == "" {
		return nil
	}
	_, _ = remote.Execute(ctx, remoteAimanPreamble+fmt.Sprintf("aiman pty kill %s", shellx.Quote(id)))
	_, err := remote.Execute(ctx, remoteAimanPreamble+fmt.Sprintf("aiman pty forget %s", shellx.Quote(id)))
	if err != nil && !strings.Contains(err.Error(), "not_found") && !strings.Contains(err.Error(), "has exited") {
		return err
	}
	return nil
}

// RecreatePTYSession replaces a holder-backed session: kill, wait until it is
// gone, then create. Creating while the previous holder is still running
// fails with "already exists" and leaves a dead pane. A stale "already exists"
// after get reports gone is killed once more and retried.
func RecreatePTYSession(ctx context.Context, remote TerminalExecutor, spec PTYSpec) error {
	// Refuse before the old process is stopped, not only at create.
	if err := domain.CheckLaunchDir(spec.Dir); err != nil {
		return err
	}
	if err := waitPTYGone(ctx, remote, spec.ID); err != nil {
		return err
	}
	err := CreatePTYSession(ctx, remote, spec)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		return err
	}
	_ = KillPTYSession(ctx, remote, spec.ID)
	if err := waitPTYGone(ctx, remote, spec.ID); err != nil {
		return err
	}
	return CreatePTYSession(ctx, remote, spec)
}

func waitPTYGone(ctx context.Context, remote TerminalExecutor, id string) error {
	_ = KillPTYSession(ctx, remote, id)
	deadline := time.Now().Add(8 * time.Second)
	for PTYSessionExists(ctx, remote, id) {
		if time.Now().After(deadline) {
			return fmt.Errorf("pty: session %s did not stop in time", id)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return nil
}

// PTYRuntimeAvailable reports whether the remote can host PTY sessions right
// now: aiman installed, serve running, runtime reachable.
func PTYRuntimeAvailable(ctx context.Context, remote TerminalExecutor) bool {
	out, err := remote.Execute(ctx, remoteAimanPreamble+"aiman pty list >/dev/null 2>&1 && echo YES || echo NO")
	return err == nil && strings.Contains(out, "YES")
}

// ServeAvailable reports whether the remote's agent API is up and answering the
// surface a remote-side create needs.
//
// Probed with session.list rather than a plain connection check: that is the
// same handler path session.create goes through, so a serve that is running but
// cannot serve sessions is reported as unavailable rather than accepted and then
// failing mid-create.
func ServeAvailable(ctx context.Context, remote TerminalExecutor) bool {
	out, err := remote.Execute(ctx, remoteAimanPreamble+"aiman session list >/dev/null 2>&1 && echo YES || echo NO")
	return err == nil && strings.Contains(out, "YES")
}

// extractPTYText pulls the pane text out of `aiman pty capture` JSON output.
func extractPTYText(raw string) string {
	var result struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &result); err == nil {
		return result.Text
	}
	// Fall back to the raw output so partial/legacy responses still render.
	return raw
}

// CaptureSessionPane captures the session's live pane from the PTY runtime.
// Every preview and classification call site uses it. A legacy tmux row
// returns its *domain.LegacyTmuxError: aiman never reads a tmux pane.
func CaptureSessionPane(ctx context.Context, remote TerminalExecutor, s domain.Session) (string, error) {
	if s.IsLegacyTmux() {
		return "", domain.NewLegacyTmuxError(s)
	}
	return CapturePTYPane(ctx, remote, terminalID(s), 0)
}

// SendSessionPrompt types prompt into the session's PTY and confirms it was
// submitted. The prompt is written remotely first so arbitrary bytes survive.
// A legacy tmux row returns its *domain.LegacyTmuxError.
func SendSessionPrompt(ctx context.Context, remote TerminalExecutor, s domain.Session, prompt string) error {
	if s.IsLegacyTmux() {
		return domain.NewLegacyTmuxError(s)
	}
	path := fmt.Sprintf("/tmp/aiman-prompt-%s.txt", s.ID)
	if err := remote.WriteFile(ctx, path, []byte(prompt)); err != nil {
		return err
	}
	if err := SendPTYFileConfirmed(ctx, remote, terminalID(s), path, prompt); err != nil {
		return err
	}
	_, _ = remote.Execute(ctx, fmt.Sprintf("rm -f %s", shellx.QuoteHomePath(path)))
	return nil
}

// SendSessionKeys writes data to the session's PTY as it is, with no Return
// after it: the keys of a dialog (arrows, digits, space, enter, esc) or text
// typed into one. The bytes travel in a file, so control sequences survive the
// shell. A legacy tmux row returns its *domain.LegacyTmuxError.
func SendSessionKeys(ctx context.Context, remote TerminalExecutor, s domain.Session, data string) error {
	if s.IsLegacyTmux() {
		return domain.NewLegacyTmuxError(s)
	}
	if data == "" {
		return nil
	}
	path := fmt.Sprintf("/tmp/aiman-keys-%s.bin", s.ID)
	if err := remote.WriteFile(ctx, path, []byte(data)); err != nil {
		return err
	}
	out, err := remote.Execute(ctx, remoteAimanPreamble+fmt.Sprintf(
		"aiman pty input %[1]s --file %[2]s; rc=$?; rm -f %[2]s; exit $rc",
		shellx.Quote(terminalID(s)), shellx.Quote(path)))
	if err != nil {
		return fmt.Errorf("send keys: %s: %w", strings.TrimSpace(out), err)
	}
	return nil
}

// TerminateSessionTerminal stops the session's PTY without touching its
// worktree. A session with no id has no PTY to stop.
//
// A legacy tmux row is not touched at all: it returns its
// *domain.LegacyTmuxError so the caller can show the stop command and let
// the user confirm the tmux session is gone before the worktree is removed.
func TerminateSessionTerminal(ctx context.Context, remote TerminalExecutor, s domain.Session) error {
	if s.IsLegacyTmux() {
		return domain.NewLegacyTmuxError(s)
	}
	return KillPTYSession(ctx, remote, terminalID(s))
}

// terminalID is the handle the PTY runtime knows this session by — the aiman
// session ID, matching what create registered.
func terminalID(s domain.Session) string { return s.ID }

// PTYRecord is one session reported by the remote PTY runtime.
type PTYRecord struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Dir     string `json:"dir"`
	Status  string `json:"status"`
	Command string `json:"command"`
	// Role and ParentID come from serve's database; an older serve sends
	// neither.
	Role     domain.SessionRole `json:"role,omitempty"`
	ParentID string             `json:"parent_id,omitempty"`
}

// ErrServeDown means the remote has aiman installed but its serve daemon did
// not answer, so the PTY sessions on that host are unknown. It is never an
// empty list: the merge step reads a known session missing from a scanned
// host as dead.
var ErrServeDown = errors.New("aiman serve is down on the remote")

// serveDownMarker is what scanPTYSessionsCmd prints when `aiman pty list`
// fails.
const serveDownMarker = "AIMAN_SERVE_DOWN"

// scanPTYSessionsCmd asks the remote for its PTY sessions. A remote with no
// aiman binary has no sessions and answers with an empty list. A remote whose
// serve does not answer prints serveDownMarker. Neither exits non-zero, so a
// failed SSH call stays distinct from both.
const scanPTYSessionsCmd = remoteAimanPreamble +
	`if command -v aiman >/dev/null 2>&1; then aiman pty list 2>/dev/null || printf '` + serveDownMarker + `'; else printf '{"sessions":[]}'; fi`

// ScanPTYSessions asks the remote serve daemon what PTY sessions it currently
// holds. A remote without aiman yields an empty list. ErrServeDown means serve
// did not answer; any other error means the remote could not be asked. Callers
// must not read either as "none".
func ScanPTYSessions(ctx context.Context, remote TerminalExecutor) ([]PTYRecord, error) {
	out, err := remote.Execute(ctx, scanPTYSessionsCmd)
	if err != nil {
		return nil, fmt.Errorf("failed to scan pty sessions: %w", err)
	}
	trimmed := strings.TrimSpace(out)
	if strings.Contains(trimmed, serveDownMarker) {
		return nil, ErrServeDown
	}
	if trimmed == "" {
		// A call that succeeded but said nothing means no runtime and so no
		// sessions. Only a failed call is ambiguous, and that is handled above.
		return nil, nil
	}
	var result struct {
		Sessions []PTYRecord `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(trimmed), &result); err != nil {
		return nil, fmt.Errorf("parsing pty session list: %w", err)
	}
	return result.Sessions, nil
}

// PTYSessionExists reports whether the remote runtime currently holds a live
// session with this id.
func PTYSessionExists(ctx context.Context, remote TerminalExecutor, id string) bool {
	out, err := remote.Execute(ctx, remoteAimanPreamble+fmt.Sprintf("aiman pty get %s 2>/dev/null", shellx.Quote(id)))
	if err != nil {
		return false
	}
	return strings.Contains(out, `"running"`)
}

// RevivePTYSession brings back a built-in-PTY session whose process died —
// typically because aiman serve restarted — by relaunching the agent with its
// native resume flag (claude --resume, codex resume, …). The conversation
// continues; only the terminal process was lost.
//
// A legacy tmux row returns its *domain.LegacyTmuxError: its agent may still
// run in tmux, and a second one on the same conversation would fight it.
func RevivePTYSession(ctx context.Context, remote TerminalExecutor, s *domain.Session, opts ReviveOptions) error {
	if s.IsLegacyTmux() {
		return domain.NewLegacyTmuxError(*s)
	}
	launch, err := ReviveCommand(*s, remoteSidecarID(ctx, remote, s), opts)
	if err != nil {
		return err
	}
	if err := InstallLaunchers(ctx, remote, launch.Command); err != nil {
		return err
	}
	env := map[string]string{}
	for k, v := range aimanRuntimeEnv(s) {
		env[k] = v
	}
	if s.HasMembers() {
		TrustWorkspacePaths(ctx, remote, s.WorkingDirectory, "")
		TrustWorkspaceMembers(ctx, remote, *s)
	}
	WriteMuseSessionID(ctx, remote, s.WorkingDirectory, launch.Command, s.ID)
	return CreatePTYSession(ctx, remote, PTYSpec{
		ID:            s.ID,
		Name:          s.TerminalName,
		Dir:           s.WorkingDirectory,
		Command:       launch.Command,
		Env:           env,
		NoUpdateGuard: opts.NoUpdateGuard,
		Role:          s.Role,
		ParentID:      s.ParentID,
	})
}

// Where a revive's resume id came from.
const (
	ResumeFromSidecar = "sidecar"
	ResumeFromStored  = "stored"
)

// ErrReviveNeedsRestart is a revive with no vendor conversation id anywhere:
// relaunching would silently start a fresh conversation.
var ErrReviveNeedsRestart = errors.New("no agent session id to resume; use aiman session restart to relaunch")

// ReviveLaunch is the command a revive runs.
type ReviveLaunch struct {
	// Command is the agent command with its model flags and resume flag.
	Command string
	// ResumeIDSource is ResumeFromSidecar or ResumeFromStored.
	ResumeIDSource string
	// Resumed reports whether the agent took a resume flag, so its own
	// transcript comes back.
	Resumed bool
}

// ReviveCommand builds the command that brings back s's agent with its
// conversation: the binary and interactive flags, the launch model, then the
// resume flag. sidecarID, the id the hooks last wrote, wins over the stored
// one; the caller checks it fits the agent (SidecarFits). It runs nothing.
func ReviveCommand(s domain.Session, sidecarID string, opts ReviveOptions) (ReviveLaunch, error) {
	if s.IsLegacyTmux() {
		return ReviveLaunch{}, domain.NewLegacyTmuxError(s)
	}
	if strings.TrimSpace(s.AgentName) == "" {
		return ReviveLaunch{}, fmt.Errorf("session %s cannot be revived: no agent recorded", s.ID)
	}
	command := reviveAgentCommand(s.AgentName, s.WorkingDirectory, !opts.NoUpdateGuard)
	command = skills.WithLaunchModel(command, reviveAgentBinary(s.AgentName), s.LaunchModel, s.LaunchEffort)
	id, source := strings.TrimSpace(sidecarID), ResumeFromSidecar
	if id == "" {
		source = ResumeFromStored
		if agenthook.NativeIdentityFitsCommand(command, s.AgentSessionPath) {
			id = strings.TrimSpace(s.AgentSessionID)
		}
	}
	if id == "" {
		return ReviveLaunch{}, fmt.Errorf("session %s: %w", s.ID, ErrReviveNeedsRestart)
	}
	resumed := agenthook.WithResume(command, id)
	return ReviveLaunch{Command: resumed, ResumeIDSource: source, Resumed: resumed != command}, nil
}

// SidecarFits reports whether a sidecar report belongs to s's agent, so revive
// cannot --resume a Claude id into grok (or the reverse).
func SidecarFits(s domain.Session, n agenthook.Report) bool {
	if n.ID == "" {
		return false
	}
	command := reviveAgentCommand(s.AgentName, s.WorkingDirectory, true)
	return agenthook.NativeIdentityFitsCommand(command, n.Path) && agenthook.NativeVendorFitsCommand(command, n.Vendor)
}

// InstallLaunchers writes the launcher script command runs through, for the
// agents that launch through one.
func InstallLaunchers(ctx context.Context, remote TerminalExecutor, command string) error {
	if strings.Contains(command, "deepcode-launch.sh") {
		if err := skills.InstallDeepcodeLauncher(ctx, remote); err != nil {
			return err
		}
	}
	if strings.Contains(command, "opencode-launch.sh") {
		if err := skills.InstallOpenCodeLauncher(ctx, remote); err != nil {
			return err
		}
	}
	if strings.Contains(command, "freehand-launch.sh") {
		if err := skills.InstallFreehandLauncher(ctx, remote); err != nil {
			return err
		}
	}
	return nil
}

// LaunchEnv adds what every pty launch of command gets on top of env: the
// update guard env unless noUpdateGuard, and Qwen's local key. A key already
// set is kept.
func LaunchEnv(env map[string]string, command string, noUpdateGuard bool) {
	if !noUpdateGuard {
		mergeUpdateGuardEnv(env, command)
	}
	if infraAgent.CommandBase(command) == "qwen" {
		// Qwen's local-model entries name this variable as their envKey.
		if _, set := env["AIMAN_LOCAL_KEY"]; !set {
			env["AIMAN_LOCAL_KEY"] = "none"
		}
	}
}

// TrustWorkspaceMembers adds safe.directory for each member worktree of a
// session with members, a workspace session or a plain one with attached
// repositories: every member is its own git repository, and the agent runs
// git in them from the session directory. Other sessions are left alone.
func TrustWorkspaceMembers(ctx context.Context, remote TerminalExecutor, s domain.Session) {
	for _, mem := range s.Members {
		if mem.WorktreePath == "" {
			continue
		}
		_, _ = remote.Execute(ctx, "git config --global --add safe.directory "+shellx.Quote(mem.WorktreePath))
	}
}

// ReviveOptions carries the launch settings revive cannot read from the
// session row.
type ReviveOptions struct {
	// NoUpdateGuard leaves the agent's own updater on: no guard flags and no
	// guard env (agents.update.mode off, config.AgentUpdateGuards false).
	NoUpdateGuard bool
}

// ReviveIfNeeded revives the session only when the remote runtime no longer
// holds it. Returns whether a revival happened. An empty backend revives like
// pty; a legacy tmux row returns its *domain.LegacyTmuxError without asking
// the remote anything.
func ReviveIfNeeded(ctx context.Context, remote TerminalExecutor, s *domain.Session, opts ReviveOptions) (bool, error) {
	if s.IsLegacyTmux() {
		return false, domain.NewLegacyTmuxError(*s)
	}
	if PTYSessionExists(ctx, remote, s.ID) {
		return false, nil
	}
	if err := RevivePTYSession(ctx, remote, s, opts); err != nil {
		return false, err
	}
	pointAtHandover(ctx, remote, s.ID)
	return true, nil
}

// reviveAgentCommand maps a persisted AgentName ("Codex CLI") to the binary
// plus interactive flags. WithResume must see the binary, not the display name,
// or it produces `Codex resume <id> CLI` and the holder falls through to bash.
// guard adds the self-update guard flags.
func reviveAgentCommand(agentName, worktree string, guard bool) string {
	return skills.InteractiveLaunch(reviveAgentBinary(agentName), worktree, guard)
}

// reviveAgentBinary maps a persisted AgentName to the agent's binary.
func reviveAgentBinary(agentName string) string {
	if known, ok := infraAgent.FindKnown(agentName); ok {
		return known.Command
	}
	return strings.TrimSpace(agentName)
}

// NativeSessionID resolves the vendor conversation id for a session. The
// remote sidecar file the hooks maintain wins: it reflects what the agent is
// actually working on right now, while the stored field may lag behind.
// A sidecar whose transcript path belongs to a different agent is ignored so
// revive cannot --resume a Claude id into grok (or the reverse).
func NativeSessionID(ctx context.Context, remote TerminalExecutor, s *domain.Session) string {
	if id := remoteSidecarID(ctx, remote, s); id != "" {
		return id
	}
	command := reviveAgentCommand(s.AgentName, s.WorkingDirectory, true)
	if !agenthook.NativeIdentityFitsCommand(command, s.AgentSessionPath) {
		return ""
	}
	return strings.TrimSpace(s.AgentSessionID)
}

// remoteSidecarID reads the remote sidecar and, when it fits the agent,
// applies it to s and returns its id.
func remoteSidecarID(ctx context.Context, remote TerminalExecutor, s *domain.Session) string {
	safe := agenthook.SafeSessionID(s.ID)
	if safe == "" {
		return ""
	}
	out, err := remote.Execute(ctx, fmt.Sprintf("cat \"$HOME/.aiman/native-sessions/%s\" 2>/dev/null || true", safe))
	if err != nil {
		return ""
	}
	n := agenthook.ParseStored([]byte(out))
	if !SidecarFits(*s, n) {
		return ""
	}
	agenthook.ApplyReport(s, n, time.Now())
	return n.ID
}

// PrepareRevive runs the host steps a revive takes before its holder starts,
// as a restart does: trust the working directory and worktree (only the
// working directory of a review or fixer, whose tree is an untrusted PR
// checkout) and each workspace member, write Muse's session id, and install
// the launcher script command runs through.
func PrepareRevive(ctx context.Context, remote TerminalExecutor, s domain.Session, command string) error {
	dir := RestartWorkingDir(s)
	root := restartRoot(s, dir)
	if s.ReviewPR != "" || s.FixPR != "" {
		root = ""
	}
	TrustWorkspacePaths(ctx, remote, dir, root)
	TrustWorkspaceMembers(ctx, remote, s)
	WriteMuseSessionID(ctx, remote, dir, command, s.ID)
	return InstallLaunchers(ctx, remote, command)
}
