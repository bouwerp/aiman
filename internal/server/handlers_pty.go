package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/pane"
	"github.com/bouwerp/aiman/internal/ptyruntime"
)

// PTY methods are the socket API surface for the built-in PTY runtime. All are
// plain request/response except pty.attach, which switches the connection into
// a raw bidirectional byte stream after a single confirmation line.

// SetAgentNice sets host.load.agent_nice, the nice increment pty.create gives
// every pty it starts (agents and the helper ptys sessions create). The holder
// keeps its own priority. Unset is 0: commands run at the holder's niceness.
func (s *Server) SetAgentNice(n int) { s.agentNice.Store(int32(min(max(n, 0), 19))) } //nolint:gosec // G115: clamped to [0,19]

func (s *Server) handlePTYCreate(ctx context.Context, req Request) Response {
	var params struct {
		ID      string            `json:"id"`
		Name    string            `json:"name"`
		Dir     string            `json:"dir"`
		Command string            `json:"command"`
		Env     map[string]string `json:"env"`
		Cols    int               `json:"cols"`
		Rows    int               `json:"rows"`
		// Role and ParentID are the aiman session's; see ptyruntime.Spec.
		Role     string `json:"role"`
		ParentID string `json:"parent_id"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	if params.ID == "" || params.Command == "" {
		return errResp(req.ID, CodeInvalidParams, "id and command are required")
	}
	if refused, ok := s.refuseCreateOutOfScope(ctx, req, params.ID, params.ParentID); ok {
		return refused
	}
	info, err := s.pty.Create(s.ptySpec(ctx, ptyruntime.Spec{
		ID:      params.ID,
		Name:    params.Name,
		Dir:     params.Dir,
		Command: params.Command,
		Env:     params.Env,
		Cols:    params.Cols,
		Rows:    params.Rows,

		Role:     params.Role,
		ParentID: params.ParentID,
	}))
	if err != nil {
		return s.ptyErrResp(req.ID, err)
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "pty_session", "session": info}}
}

// handlePTYList lists the runtime's sessions with the role and parent serve's
// database holds for each. The laptop builds sessions from this list, so a
// hidden helper (reviewer, handover) without them would show up as an ordinary
// session. The holder's own record covers the seconds before the row exists.
func (s *Server) handlePTYList(ctx context.Context, req Request) Response {
	list := s.pty.List()
	rows := map[string]domain.Session{}
	if s.repo != nil {
		stored, err := s.storedSessions(ctx)
		if err != nil {
			// The runtime list is still right; only the annotation is missing.
			log.Printf("pty.list: sessions: %v", err)
		}
		for _, row := range stored {
			rows[row.ID] = row
		}
	}
	for i := range list {
		row := rows[list[i].ID]
		if row.Role != "" {
			list[i].Role = string(row.Role)
		}
		if row.ParentID != "" {
			list[i].ParentID = row.ParentID
		}
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "pty_list", "sessions": list}}
}

func (s *Server) resolvePTYID(req Request) (string, Response, bool) {
	var params struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil || params.ID == "" {
		return "", errResp(req.ID, CodeInvalidParams, "id is required"), false
	}
	return params.ID, Response{}, true
}

// resolvePTYTarget is resolvePTYID for a method that acts on the pty: a session
// caller must have it in scope.
func (s *Server) resolvePTYTarget(ctx context.Context, req Request) (string, Response, bool) {
	id, fail, ok := s.resolvePTYID(req)
	if !ok {
		return "", fail, false
	}
	if refused, out := s.refuseOutOfScope(ctx, req, id); out {
		return "", refused, false
	}
	return id, Response{}, true
}

func (s *Server) handlePTYGet(ctx context.Context, req Request) Response {
	id, fail, ok := s.resolvePTYID(req)
	if !ok {
		return fail
	}
	info, err := s.pty.Get(id)
	if err != nil {
		return s.ptyErrResp(req.ID, err)
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "pty_session", "session": info}}
}

func (s *Server) handlePTYInput(ctx context.Context, req Request) Response {
	id, fail, ok := s.resolvePTYTarget(ctx, req)
	if !ok {
		return fail
	}
	var params struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil || params.Data == "" {
		return errResp(req.ID, CodeInvalidParams, "data is required")
	}
	if err := s.pty.Write(id, []byte(params.Data)); err != nil {
		return s.ptyErrResp(req.ID, err)
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "pty_input", "sent": true}}
}

const waitOutputSpoolBytes = 256 * 1024
const waitOutputTailRunes = 4000
const waitOutputPoll = 200 * time.Millisecond
const waitOutputDefaultMS = 120000

func appendRunEnter(command string) string {
	if strings.HasSuffix(command, "\r") || strings.HasSuffix(command, "\n") {
		return command
	}
	return command + "\r"
}

func (s *Server) handlePTYRun(ctx context.Context, req Request) Response {
	id, fail, ok := s.resolvePTYTarget(ctx, req)
	if !ok {
		return fail
	}
	var params struct {
		Command string `json:"command"`
		Text    string `json:"text"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	cmd := params.Command
	if cmd == "" {
		cmd = params.Text
	}
	if strings.TrimSpace(cmd) == "" {
		return errResp(req.ID, CodeInvalidParams, "command is required")
	}
	if s.pty == nil {
		return errResp(req.ID, CodeInvalidParams, "no PTY runtime on this host")
	}
	if err := s.pty.Write(id, []byte(appendRunEnter(cmd))); err != nil {
		return s.ptyErrResp(req.ID, err)
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "pty_run", "sent": true}}
}

func (s *Server) handlePTYWaitOutput(ctx context.Context, req Request) Response {
	id, fail, ok := s.resolvePTYID(req)
	if !ok {
		return fail
	}
	var params struct {
		Match     string `json:"match"`
		Regex     string `json:"regex"`
		TimeoutMS *int   `json:"timeout_ms"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	if (params.Match == "") == (params.Regex == "") {
		return errResp(req.ID, CodeInvalidParams, "exactly one of match or regex is required")
	}
	var re *regexp.Regexp
	if params.Regex != "" {
		compiled, cerr := regexp.Compile(params.Regex)
		if cerr != nil {
			return errResp(req.ID, CodeInvalidParams, "invalid regex: "+cerr.Error())
		}
		re = compiled
	}
	if s.pty == nil {
		return errResp(req.ID, CodeInvalidParams, "no PTY runtime on this host")
	}
	matches := func(plain string) bool {
		if re != nil {
			return re.MatchString(plain)
		}
		return strings.Contains(plain, params.Match)
	}
	snapshot := func() (string, error) {
		raw, err := s.pty.Capture(id, waitOutputSpoolBytes)
		if err != nil {
			return "", err
		}
		return pane.StripANSI(string(raw)), nil
	}
	ms := waitOutputDefaultMS
	if params.TimeoutMS != nil {
		ms = *params.TimeoutMS
	}
	waitCtx := ctx
	cancel := func() {}
	if ms > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
	}
	defer cancel()

	plain, err := snapshot()
	if err != nil {
		return s.ptyErrResp(req.ID, err)
	}
	if matches(plain) {
		return Response{ID: req.ID, Result: map[string]any{
			"type": "wait_output", "matched": true, "text": tailRunes(plain, waitOutputTailRunes),
		}}
	}
	ticker := time.NewTicker(waitOutputPoll)
	defer ticker.Stop()
	for {
		select {
		case <-waitCtx.Done():
			return Response{
				ID: req.ID,
				Result: map[string]any{
					"type": "wait_output", "matched": false, "text": tailRunes(plain, waitOutputTailRunes),
				},
				Error: &Error{Code: CodeTimeout, Message: waitCtx.Err().Error()},
			}
		case <-ticker.C:
			next, serr := snapshot()
			if serr != nil {
				return s.ptyErrResp(req.ID, serr)
			}
			plain = next
			if matches(plain) {
				return Response{ID: req.ID, Result: map[string]any{
					"type": "wait_output", "matched": true, "text": tailRunes(plain, waitOutputTailRunes),
				}}
			}
		}
	}
}

func tailRunes(s string, n int) string {
	r := []rune(s)
	if n <= 0 || len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}

func (s *Server) handlePTYCapture(ctx context.Context, req Request) Response {
	id, fail, ok := s.resolvePTYID(req)
	if !ok {
		return fail
	}
	var params struct {
		MaxBytes int    `json:"max_bytes"`
		Lines    int    `json:"lines"`
		HaveHash string `json:"have_hash"`
	}
	_ = json.Unmarshal(req.Params, &params)
	// Rendered, not raw: the caller wants a screen. MaxBytes is deliberately not applied to the spool here —
	// truncating the byte stream would cut mid-escape-sequence and corrupt the
	// replay; the rendered screen is already bounded by the session's size.
	text, err := s.pty.CaptureScreen(id)
	if err != nil {
		return s.ptyErrResp(req.ID, err)
	}
	if params.Lines > 0 {
		text = tailLines(text, params.Lines)
	}
	// The activity fields ride along so a caller judging what the session is
	// doing gets the screen and the timings in one round trip. Silence and a
	// moving title are what actually decide the answer; the screen is the
	// fallback evidence.
	reply := s.previewReply(id, text, params.HaveHash)
	result := paneCaptureFields(reply)
	result["type"] = "pane_read"
	if info, ierr := s.pty.Get(id); ierr == nil {
		if !info.LastOutput.IsZero() {
			result["last_output"] = info.LastOutput.UTC().Format(time.RFC3339Nano)
		}
		if !info.TitleChanged.IsZero() {
			result["title_changed_at"] = info.TitleChanged.UTC().Format(time.RFC3339Nano)
		}
		if info.Title != "" {
			result["title"] = info.Title
		}
	}
	return Response{ID: req.ID, Result: result}
}

// paneCaptureFields is the wire body of a pane capture. A scroll sends the
// dropped-line count and the new tail, not the screen the client already has.
func paneCaptureFields(reply pane.CaptureReply) map[string]any {
	result := map[string]any{"hash": reply.Hash}
	switch {
	case reply.Unchanged:
		result["unchanged"] = true
	case len(reply.Rows) > 0:
		result["rows"] = reply.Rows
	case reply.Append != "" || reply.Drop > 0:
		if reply.Drop > 0 {
			result["drop"] = reply.Drop
		}
		if reply.Append != "" {
			result["append"] = reply.Append
		}
	default:
		result["text"] = reply.Text
	}
	return result
}

func (s *Server) previewReply(id, text, haveHash string) pane.CaptureReply {
	s.paneMu.Lock()
	defer s.paneMu.Unlock()
	if s.panes == nil {
		s.panes = map[string]rememberedPane{}
	}
	reply := pane.ReplyFor(s.panes[id].text, text, haveHash)
	s.panes[id] = rememberedPane{text: text}
	return reply
}

func (s *Server) dropPaneMemory(id string) {
	s.paneMu.Lock()
	delete(s.panes, id)
	s.paneMu.Unlock()
}

func (s *Server) handlePTYKill(ctx context.Context, req Request) Response {
	id, fail, ok := s.resolvePTYTarget(ctx, req)
	if !ok {
		return fail
	}
	s.stopDebugPTY(id)
	if err := s.pty.Kill(id); err != nil {
		return s.ptyErrResp(req.ID, err)
	}
	if sess, ok := s.findSession(ctx, id); ok {
		s.downReviewSandbox(ctx, sess)
	}
	s.dropPaneMemory(id)
	return Response{ID: req.ID, Result: map[string]any{"type": "pty_kill", "killed": true}}
}

func (s *Server) handlePTYForget(ctx context.Context, req Request) Response {
	id, fail, ok := s.resolvePTYTarget(ctx, req)
	if !ok {
		return fail
	}
	if err := s.pty.Forget(id); err != nil {
		return s.ptyErrResp(req.ID, err)
	}
	s.dropPaneMemory(id)
	// A terminal with no session row owns its scratch directory; a session's
	// goes with the session, and a helper's belongs to its session.
	if !s.hasRow(ctx, id) && s.scopeKey(ctx, id) == id {
		s.forgetResources(id)
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "pty_forget", "forgotten": true}}
}

// handlePTYResize sets a session's window size outside an attach stream. The
// dashboard's preview panel is far narrower than the terminal that last sized
// the session, and a viewer that is not attached has no other way to fit it.
func (s *Server) handlePTYResize(ctx context.Context, req Request) Response {
	id, fail, ok := s.resolvePTYTarget(ctx, req)
	if !ok {
		return fail
	}
	var params struct {
		Cols int `json:"cols"`
		Rows int `json:"rows"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return errResp(req.ID, CodeInvalidParams, "invalid params")
	}
	if params.Cols <= 0 || params.Rows <= 0 {
		return errResp(req.ID, CodeInvalidParams, "cols and rows must both be positive")
	}
	if s.attachCount(id) > 0 {
		return Response{ID: req.ID, Result: map[string]any{
			"type": "pty_resize", "id": id, "cols": params.Cols, "rows": params.Rows,
			"applied": false, "reason": "attached",
		}}
	}
	if err := s.pty.Resize(id, params.Cols, params.Rows); err != nil {
		return s.ptyErrResp(req.ID, err)
	}
	return Response{ID: req.ID, Result: map[string]any{
		"type": "pty_resize", "id": id, "cols": params.Cols, "rows": params.Rows,
		"applied": true,
	}}
}

func (s *Server) beginAttach(id string) {
	s.attachMu.Lock()
	if s.attaches == nil {
		s.attaches = map[string]int{}
	}
	s.attaches[id]++
	s.attachMu.Unlock()
}

func (s *Server) endAttach(id string) {
	s.attachMu.Lock()
	s.attaches[id]--
	if s.attaches[id] <= 0 {
		delete(s.attaches, id)
	}
	s.attachMu.Unlock()
}

func (s *Server) attachCount(id string) int {
	s.attachMu.Lock()
	defer s.attachMu.Unlock()
	return s.attaches[id]
}

func (s *Server) ptyErrResp(id string, err error) Response {
	if errors.Is(err, ptyruntime.ErrNotFound) {
		return errResp(id, CodeNotFound, err.Error())
	}
	return errResp(id, CodeInvalidParams, err.Error())
}

// handlePTYAttach answers once, then streams raw output to the connection and
// consumes framed client messages (input + live resize) until either side
// closes.
func (s *Server) handlePTYAttach(ctx context.Context, conn io.ReadWriter, req Request) {
	var params struct {
		ID   string `json:"id"`
		Cols int    `json:"cols"`
		Rows int    `json:"rows"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil || params.ID == "" {
		writeResponse(conn, errResp(req.ID, CodeInvalidParams, "id is required"))
		return
	}
	// Attaching reads the screen and types into it, so a session caller needs
	// the target in its tree. The refusal is the only line on the connection.
	if refused, out := s.refuseOutOfScope(ctx, req, params.ID); out {
		writeResponse(conn, refused)
		return
	}
	if failed := s.attachRevive(ctx, req, params.ID); failed != nil {
		writeResponse(conn, *failed)
		return
	}
	_, live, unsub, err := s.pty.Subscribe(params.ID)
	if err != nil {
		writeResponse(conn, s.ptyErrResp(req.ID, err))
		return
	}
	defer unsub()
	s.beginAttach(params.ID)
	defer s.endAttach(params.ID)

	writeResponse(conn, Response{ID: req.ID, Result: map[string]any{"type": "pty_attached"}})
	endSetup(ctx)

	// An agent on the alternate screen scrolls that buffer itself, and the
	// attaching terminal has to be on it too. The emulator is consulted as
	// well as activity.json: the alt-screen request is sent once, and a
	// scanner that missed it leaves the file false while the spool still
	// contains the sequence. An agent that asked for mouse reporting also
	// owns the wheel and redraws with cursor addressing. Repainting those
	// frames as primary-screen newlines resets the scroll region and the
	// pane stops following the agent. An inline agent (Muse) does neither,
	// and painting it on the alt screen would take away the scrollback the
	// wheel moves.
	view, all, _ := s.pty.CaptureFrame(params.ID)
	alt := s.pty.OnAltScreen(params.ID)
	mouse := false
	sessionSize := ""
	if info, ierr := s.pty.Get(params.ID); ierr == nil {
		alt = alt || info.AltScreen
		mouse = info.Mouse
		sessionSize = info.Size
		// Muse, Codex, Cursor and Deep Code are created at 80x24 and lay out from
		// that size. The attach request carries the client size. Apply it
		// when it differs. A same-size TIOCSWINSZ makes the holder nudge,
		// and a second layout starts before the first one has settled.
		if ptyruntime.SizesWithClient(info.Command) && ptyruntime.SizeDiffers(sessionSize, params.Cols, params.Rows) {
			_ = s.pty.Resize(params.ID, params.Cols, params.Rows)
		}
	}
	raw := alt || mouse
	var paint []byte
	switch {
	case alt:
		// CUP, not LF. Attach runs the client in raw mode, where LF is
		// cursor-down without CR.
		paint = attachAltPaint(view, sessionSize, params.Cols, params.Rows, func(cols, rows int) error {
			return s.pty.Resize(params.ID, cols, rows)
		})
	case mouse:
		paint = encodeViewport(view)
	default:
		paint = inlineHistoryPaint(scrollbackAbove(all, view), view, params.Rows)
	}
	if _, err := conn.Write(paint); err != nil {
		return
	}
	// Do not resize again here. A same-size TIOCSWINSZ makes the holder nudge
	// so the kernel will signal, and that second layout clears the frame
	// just painted. Deep Code and a mismatched alt screen are fitted above.

	// Connection -> session (framed: input + resize).
	go handlePTYAttachConnInput(ctx, params.ID, func(data []byte) error {
		return s.pty.Write(params.ID, data)
	}, func(cols, rows int) error {
		return s.pty.Resize(params.ID, cols, rows)
	}, conn)

	// Live -> connection (output).
	seeded := ""
	if !raw {
		seeded = scrollbackAbove(all, view)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case chunk, ok := <-live:
			if !ok {
				return
			}
			out := chunk
			if !raw {
				// Muse replaces the transcript with cursor addressing, so the
				// raw bytes never push the line that left into this terminal's
				// scrollback. Paint that line, then the live screen.
				out = s.inlineFollow(params.ID, params.Rows, &seeded, chunk)
			}
			if _, werr := conn.Write(out); werr != nil {
				return
			}
		}
	}
}

// inlineFollow forwards raw output until the preview history grows. The new
// lines are then written the same way attach seeds scrollback, and the raw
// chunk is not forwarded: it is the delta that produced the screen we just
// painted.
func (s *Server) inlineFollow(id string, rows int, seeded *string, chunk []byte) []byte {
	view, all, err := s.pty.CaptureFrame(id)
	if err != nil {
		return chunk
	}
	hist := scrollbackAbove(all, view)
	extra := historySuffix(*seeded, hist)
	redrawn := s.pty.TakeRedrawn(id)
	*seeded = hist
	// A chunk that only line-feeds already scrolls the attached terminal.
	// Repainting it would drop the raw bytes a shell uses to edit a line.
	return followOutput(chunk, extra, redrawn, view, rows)
}

func followOutput(chunk []byte, extra string, redrawn []string, view string, rows int) []byte {
	if len(redrawn) == 0 || extra == "" {
		return chunk
	}
	return inlineHistoryPaint(extra, view, rows)
}

func historySuffix(prev, next string) string {
	if next == "" || next == prev {
		return ""
	}
	if prev == "" {
		return next
	}
	prefix := prev + "\n"
	if strings.HasPrefix(next, prefix) {
		return next[len(prefix):]
	}
	return ""
}

func inlineHistoryPaint(extra, view string, rows int) []byte {
	// One synchronized update. The terminal applies every line before it
	// paints, so attach opens on the live rows and the history is already
	// scrollback. Without it, each CR LF is its own frame and the transcript
	// scrolls past from the first line. Home sits inside the update so the
	// viewport fills the screen when the cursor was left on the last row.
	body := encodeInlineAttach(extra, view, rows)
	out := make([]byte, 0, len(body)+16)
	out = append(out, "\x1b[?2026h\x1b[r\x1b[H"...)
	out = append(out, body...)
	out = append(out, "\x1b[?2026l"...)
	return out
}

func attachScreenReset() []byte {
	return []byte("\x1b[?1049h\x1b[2J\x1b[H")
}

// attachAltPaint is the first frame of a full-screen attach.
//
// The captured frame is painted as-is so the session is on screen even when
// the agent does not redraw. A second size is sent only when the attaching
// terminal differs: that is one SIGWINCH, and the agent reflows once. A
// same-size change would make the holder nudge and restore, which is two
// more clears.
func attachAltPaint(view, sessionSize string, cols, rows int, resize func(int, int) error) []byte {
	sc, sr := sessionWinsize(sessionSize)
	if sc > 0 && sr > 0 && cols > 0 && rows > 0 && (sc != cols || sr != rows) {
		_ = resize(cols, rows)
	}
	return encodeAttachScreen(view, true)
}

func sessionWinsize(size string) (int, int) {
	parts := strings.SplitN(strings.TrimSpace(size), "x", 2)
	if len(parts) != 2 {
		return 0, 0
	}
	cols, err1 := strconv.Atoi(parts[0])
	rows, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || cols <= 0 || rows <= 0 {
		return 0, 0
	}
	return cols, rows
}

// scrollbackAbove is the part of a capture that sits above the live screen.
func scrollbackAbove(all, view string) string {
	if view == "" || all == view || !strings.HasSuffix(all, view) {
		return ""
	}
	return strings.TrimSuffix(strings.TrimSuffix(all, view), "\n")
}

func encodeAttachScreen(text string, altScreen bool) []byte {
	if !altScreen {
		return encodeInlineAttach("", text, 0)
	}
	if strings.TrimSpace(text) == "" {
		// The client has already entered the alt screen. Clearing again
		// flashes a blank frame with nothing to put back.
		return []byte("\x1b[?1049h")
	}
	out := make([]byte, 0, len(text)+len(attachScreenReset()))
	out = append(out, attachScreenReset()...)
	out = append(out, encodeViewport(text)...)
	return out
}

// encodeViewport paints the live rows with cursor addressing. The client is
// in raw mode, where a bare linefeed moves down without returning to column
// one, so each row is placed explicitly and cleared to the end.
func encodeViewport(text string) []byte {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var b strings.Builder
	for i, row := range strings.Split(text, "\n") {
		fmt.Fprintf(&b, "\x1b[%d;1H%s\x1b[K", i+1, row)
	}
	return []byte(b.String())
}

// encodeInlineAttach paints an inline agent on the primary screen.
//
// History lines are CR LF, so each one scrolls into the terminal's scrollback
// once the cursor is at the bottom. The live rows follow, padded out to the
// attaching terminal's height, and the last row has no newline — a newline
// there would scroll the live screen off. The alternate screen is not used:
// it has no scrollback, and the wheel would have nothing to move.
func encodeInlineAttach(history, viewport string, rows int) []byte {
	var hist []string
	if history != "" {
		hist = strings.Split(history, "\n")
	}
	var view []string
	if viewport != "" {
		view = strings.Split(viewport, "\n")
	}
	if rows <= 0 {
		rows = len(view)
	}
	if rows <= 0 {
		rows = 1
	}
	if len(view) > rows {
		hist = append(hist, view[:len(view)-rows]...)
		view = view[len(view)-rows:]
	}
	for len(view) < rows {
		view = append(view, "")
	}
	var b strings.Builder
	for _, line := range hist {
		b.WriteString(line)
		b.WriteString("\x1b[K\r\n")
	}
	last := len(view) - 1
	for i, line := range view {
		b.WriteByte('\r')
		b.WriteString(line)
		b.WriteString("\x1b[K")
		if i != last {
			b.WriteString("\r\n")
		}
	}
	return []byte(b.String())
}

func writeResponse(conn io.Writer, resp Response) {
	out, err := EncodeResponse(resp)
	if err != nil {
		return
	}
	_, _ = conn.Write(out)
}

func tailLines(text string, lines int) string {
	parts := strings.Split(text, "\n")
	if len(parts) > lines {
		return strings.Join(parts[len(parts)-lines:], "\n")
	}
	return text
}

// isPTYAttach reports whether a request line switches this connection to raw
// relay mode.
func isPTYAttach(line []byte) bool {
	var probe struct {
		Method string `json:"method"`
	}
	if err := json.Unmarshal(line, &probe); err != nil {
		return false
	}
	return probe.Method == "pty.attach"
}

// handlePTYAttachConn wraps handlePTYAttach with the net.Conn typed context
// cancellation the raw loop needs.
func (s *Server) handlePTYAttachConn(ctx context.Context, conn net.Conn, line []byte) {
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		writeResponse(conn, errResp("", CodeInvalidParams, err.Error()))
		return
	}
	// The stream holds an admission slot only while it is set up:
	// handlePTYAttach ends the hold once it has answered.
	ctx, admitted, refused := s.admit(ctx, req)
	if refused != nil {
		writeResponse(conn, *refused)
		return
	}
	defer admitted()
	s.handlePTYAttach(ctx, conn, req)
}

// dispatchPTY routes the plain pty.* methods; pty.attach takes over its
// connection and is routed before dispatch.
func (s *Server) dispatchPTY(ctx context.Context, req Request) Response {
	switch req.Method {
	case "pty.create":
		return s.handlePTYCreate(ctx, req)
	case "pty.list":
		return s.handlePTYList(ctx, req)
	case "pty.get":
		return s.handlePTYGet(ctx, req)
	case "pty.input":
		return s.handlePTYInput(ctx, req)
	case "pty.run":
		return s.handlePTYRun(ctx, req)
	case "pty.wait-output":
		return s.handlePTYWaitOutput(ctx, req)
	case "pty.capture":
		return s.handlePTYCapture(ctx, req)
	case "pty.resize":
		return s.handlePTYResize(ctx, req)
	case "pty.kill":
		return s.handlePTYKill(ctx, req)
	default: // pty.forget
		return s.handlePTYForget(ctx, req)
	}
}
