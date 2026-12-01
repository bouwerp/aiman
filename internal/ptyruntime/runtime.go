// Package ptyruntime is a thin client over the ptyhold contract: sessions are
// owned by detached holder processes (which survive serve restarts), and this
// package merely spawns holders and proxies operations to the session
// directory's files and socket. See internal/ptyhold for the contract.
package ptyruntime

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/cgroup"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/ptyhold"
)

// ErrNotFound is returned when a session id does not exist.
var ErrNotFound = errors.New("pty session not found")

// killTimeout covers the holder's internal SIGTERM->SIGKILL grace plus slack.
const killTimeout = 8 * time.Second

// FitsClient reports whether this command's layout is the terminal width and
// repaints that layout in place. Deep Code is one. Muse is not: a size change
// makes it reprint history as ordinary newlines.
func FitsClient(command string) bool {
	return agentToken(command) == "deepcode"
}

// SizesWithClient reports whether the agent lays out from the PTY's winsize
// and otherwise stays at the 80x24 it was created with. Muse, Codex and
// Cursor are inline, and Deep Code repaints in place. A full-screen agent
// already paints into the size it has.
func SizesWithClient(command string) bool {
	switch agentToken(command) {
	case "muse", "codex", "cursor", "deepcode":
		return true
	default:
		return false
	}
}

// SizeDiffers reports whether cols x rows is a real change from the session's
// current "WxH" size. A same-size TIOCSWINSZ makes the holder nudge by one
// cell and restore, and Muse and Codex start a new layout for each signal, so
// they never settle on the size they were just given.
func SizeDiffers(current string, cols, rows int) bool {
	if cols <= 0 || rows <= 0 {
		return false
	}
	parts := strings.SplitN(strings.TrimSpace(current), "x", 2)
	if len(parts) != 2 {
		return true
	}
	sc, err1 := strconv.Atoi(parts[0])
	sr, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || sc <= 0 || sr <= 0 {
		return true
	}
	return sc != cols || sr != rows
}

// agentToken is the agent binary named by a launch command or a display name.
// "Muse Code" and "muse --yolo" are both muse. "Deep Code" and the deepcode
// launcher are both deepcode.
func agentToken(name string) string {
	compact := strings.ReplaceAll(strings.ToLower(name), " ", "")
	if strings.Contains(compact, "deepcode") {
		return "deepcode"
	}
	for _, field := range strings.Fields(strings.ToLower(name)) {
		field = strings.Trim(field, `"'`)
		if i := strings.LastIndex(field, "/"); i >= 0 {
			field = field[i+1:]
		}
		switch field {
		case "muse", "codex":
			return field
		case "cursor", "cursor-agent":
			return "cursor"
		}
	}
	return ""
}

// Spec describes a session to create.
type Spec struct {
	// ID is the aiman session id the PTY belongs to. Required; one PTY per id.
	ID string
	// Name is a human-facing handle (the branch-derived terminal name).
	Name string
	// Dir is the working directory for the spawned command.
	Dir string
	// Command runs under `bash -l -c '<command>; exec bash -i'` inside the PTY.
	Command string
	// Env is added on top of the holder's inherited environment.
	Env map[string]string
	// Cols/Rows set the initial window size (0 defaults to 80x24).
	Cols, Rows int
	// Role and ParentID are the aiman session's, recorded with the holder.
	Role, ParentID string
	// AgentNice is the nice increment the command starts at; see
	// ptyhold.Spec.AgentNice.
	AgentNice int
	// ScopeKey names the cgroup scope the holder runs in: the session the
	// terminal belongs to. Empty is ID. Limits are that scope's limits.
	// Both do nothing while the manager has no Scopes.
	ScopeKey string
	Limits   cgroup.Limits
}

// Scoper places a holder in a session's cgroup scope.
type Scoper interface {
	// Launch returns the command prefix that starts a holder in a new scope
	// for key, or, when that scope already exists, the cgroup directory the
	// holder joins.
	Launch(key string, limits cgroup.Limits) (prefix []string, join string)
}

// ThrottleLifter is a Scoper that can lift the memory throttle of the scope
// whose cgroup directory is dir. A scope over its memory.high throttles every
// process in it, the holder included, so a stop must lift it first or the
// holder cannot act on the kill marker in time. Dirs that are not a session
// scope are left alone.
type ThrottleLifter interface {
	LiftThrottle(dir string) error
}

// Status describes the lifecycle state of a session.
type Status string

const (
	StatusRunning Status = "running"
	StatusExited  Status = "exited"
)

// SessionInfo is the wire-safe view of a session.
type SessionInfo struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Dir     string    `json:"dir"`
	Command string    `json:"command,omitempty"`
	Status  Status    `json:"status"`
	PID     int       `json:"pid,omitempty"`
	ExitErr string    `json:"exit_error,omitempty"`
	Started time.Time `json:"started_at"`
	Size    string    `json:"size,omitempty"`
	// Role and ParentID are what the creator recorded. pty.list fills them
	// from serve's database when the holder has none.
	Role     string `json:"role,omitempty"`
	ParentID string `json:"parent_id,omitempty"`

	// What the session's own output says about it, published by the holder as it
	// passes (see ptyhold.Activity). Reading this is O(1), where judging a
	// session from its rendered screen means replaying the spool through an
	// emulator and pattern-matching the result.
	LastOutput   time.Time `json:"last_output,omitempty"`
	OutputBytes  int64     `json:"output_bytes,omitempty"`
	Title        string    `json:"title,omitempty"`
	TitleChanged time.Time `json:"title_changed_at,omitempty"`

	// AltScreen and Mouse are the terminal modes the agent turned on for
	// itself. Attach mirrors them instead of asserting a fixed set.
	AltScreen bool `json:"alt_screen,omitempty"`
	Mouse     bool `json:"mouse,omitempty"`
}

// Manager creates and tracks holder-backed PTY sessions. It holds no process
// state: every call reads the contract files or talks to the live socket.
type Manager struct {
	root string
	// HolderCmd invokes the holder binary; default is this executable with
	// "pty hold". Injectable for tests.
	HolderCmd []string

	// Scopes puts each holder in its session's cgroup scope. Nil spawns
	// holders in the caller's own cgroup.
	Scopes Scoper
	// CgroupOf reads a process's cgroup directory; nil is cgroup.Of.
	CgroupOf func(pid int) string

	mu    sync.Mutex
	conns map[string]net.Conn // cached input connections per session id

	// Long-lived terminal emulators, one per session being looked at, so a
	// capture costs the output since the last one rather than the session's
	// entire history (see screen.go).
	screenMu sync.Mutex
	screens  map[string]*screen

	subs sync.WaitGroup
}

// NewManager returns a manager rooted at the aiman config directory.
func NewManager() *Manager {
	return &Manager{
		root:  mustRoot(),
		conns: map[string]net.Conn{},
	}
}

// NewManagerWithRoot returns a manager over an explicit root (tests).
func NewManagerWithRoot(root string, holderCmd []string) *Manager {
	return &Manager{root: root, HolderCmd: holderCmd, conns: map[string]net.Conn{}}
}

func mustRoot() string {
	dir, err := config.GetDir()
	if err != nil {
		home, herr := os.UserHomeDir()
		if herr != nil {
			return "."
		}
		return filepath.Join(home, ".aiman")
	}
	return dir
}

func (m *Manager) holderCmd() []string {
	if len(m.HolderCmd) > 0 {
		return m.HolderCmd
	}
	// Under `go test`, os.Executable() is the *test binary*, and a Go test
	// binary ignores unknown positional args — so re-execing it as
	// "<binary> pty hold <id>" silently re-runs the whole test suite instead
	// of holding a PTY. Any suite that then creates a session forks another
	// full suite, exponentially: this once grew to ~2000 resident processes
	// and OOM-killed the dev box. Fail loudly instead; tests must inject
	// HolderCmd (see NewManagerWithRoot).
	if testing.Testing() {
		panic("ptyruntime: HolderCmd must be set explicitly under go test — " +
			"defaulting to os.Executable() would re-exec the test binary as its own holder")
	}
	exe, err := os.Executable()
	if err != nil {
		return []string{"aiman", "pty", "hold"}
	}
	return []string{exe, "pty", "hold"}
}

// Create spawns a new holder-backed PTY session.
func (m *Manager) Create(spec Spec) (*SessionInfo, error) {
	if spec.ID == "" {
		return nil, errors.New("pty: id is required")
	}
	if spec.Command == "" {
		return nil, errors.New("pty: command is required")
	}
	switch insp := ptyhold.InspectSession(m.root, spec.ID); insp.Status {
	case ptyhold.StatusRunning:
		return nil, fmt.Errorf("pty: session %s already exists", spec.ID)
	case ptyhold.StatusExited:
		// Previous run's leftovers; clear them so the fresh holder starts clean.
		if err := ptyhold.Cleanup(m.root, spec.ID); err != nil {
			return nil, fmt.Errorf("pty: clean stale session: %w", err)
		}
	}
	holderCmd := m.holderCmd()
	var prefix []string
	var join string
	if m.Scopes != nil {
		key := spec.ScopeKey
		if key == "" {
			key = spec.ID
		}
		prefix, join = m.Scopes.Launch(key, spec.Limits)
	}
	hspec := ptyhold.Spec{
		ID:      spec.ID,
		Name:    spec.Name,
		Dir:     spec.Dir,
		Command: spec.Command,
		Env:     spec.Env,
		Cols:    spec.Cols,
		Rows:    spec.Rows,

		Role:     spec.Role,
		ParentID: spec.ParentID,

		AgentNice:  spec.AgentNice,
		JoinCgroup: join,
	}
	err := ptyhold.Spawn(m.root, hspec, append(append([]string(nil), prefix...), holderCmd...))
	var launch *ptyhold.LaunchError
	if len(prefix) > 0 && errors.As(err, &launch) {
		// The scope could not be created. A session without its own limits
		// beats no session.
		log.Printf("pty: %s: no cgroup scope, starting the holder without one: %v", spec.ID, err)
		_ = ptyhold.Cleanup(m.root, spec.ID)
		err = ptyhold.Spawn(m.root, hspec, holderCmd)
	}
	if err != nil {
		return nil, fmt.Errorf("pty: start %q: %w", spec.Command, err)
	}
	return m.Get(spec.ID)
}

// List returns every session known to the contract, sorted by start time.
func (m *Manager) List() []SessionInfo {
	ids, err := ptyhold.ScanIDs(m.root)
	if err != nil {
		return nil
	}
	out := make([]SessionInfo, 0, len(ids))
	for _, id := range ids {
		if info, err := m.Get(id); err == nil {
			out = append(out, *info)
		}
	}
	sortSessions(out)
	return out
}

// Get returns one session by id.
func (m *Manager) Get(id string) (*SessionInfo, error) {
	insp := ptyhold.InspectSession(m.root, id)
	if insp.Status == ptyhold.StatusGone && insp.Exit == "" {
		if _, err := os.Stat(ptyhold.Dir(m.root, id)); err != nil {
			return nil, ErrNotFound
		}
	}
	status := Status(insp.Status)
	info := SessionInfo{
		ID:      id,
		Name:    insp.Meta.Name,
		Dir:     insp.Meta.Dir,
		Command: insp.Meta.Command,
		PID:     insp.Meta.PID,
		Status:  status,
		ExitErr: insp.Exit,
		Size:    insp.Meta.Size,

		Role:     insp.Meta.Role,
		ParentID: insp.Meta.ParentID,
	}
	if t, terr := time.Parse(time.RFC3339, insp.Meta.Started); terr == nil {
		info.Started = t
	}
	act := ptyhold.ReadActivity(m.root, id)
	info.OutputBytes = act.Bytes
	info.Title = act.Title
	info.AltScreen = act.AltScreen
	info.Mouse = act.Mouse
	if t, ok := act.LastOutputAt(); ok {
		info.LastOutput = t
	}
	if t, ok := act.TitleChangedAt(); ok {
		info.TitleChanged = t
	}
	return &info, nil
}

// Write sends raw bytes to the session's terminal via the live socket.
func (m *Manager) Write(id string, data []byte) error {
	conn, err := m.inputConn(id)
	if err != nil {
		return err
	}
	if _, werr := conn.Write(data); werr != nil {
		// One redial on a stale connection, then give up.
		m.dropConn(id)
		conn, err = m.inputConn(id)
		if err != nil {
			return err
		}
		if _, werr := conn.Write(data); werr != nil {
			return fmt.Errorf("pty: write %s: %w", id, werr)
		}
	}
	return nil
}

func (m *Manager) inputConn(id string) (net.Conn, error) {
	m.mu.Lock()
	conn, ok := m.conns[id]
	m.mu.Unlock()
	if ok {
		return conn, nil
	}
	conn, err := ptyhold.Dial(m.root, id)
	if err != nil {
		return nil, fmt.Errorf("pty: session %s has exited", id)
	}
	m.mu.Lock()
	m.conns[id] = conn
	m.mu.Unlock()
	return conn, nil
}

func (m *Manager) dropConn(id string) {
	m.mu.Lock()
	conn, ok := m.conns[id]
	delete(m.conns, id)
	m.mu.Unlock()
	if ok {
		_ = conn.Close()
	}
}

// Resize asks the holder to set the window size.
func (m *Manager) Resize(id string, cols, rows int) error {
	if err := ptyhold.RequestResize(m.root, id, cols, rows); err != nil {
		return err
	}
	return nil
}

// Capture returns up to maxBytes of recent output from the spool files.
func (m *Manager) Capture(id string, maxBytes int) ([]byte, error) {
	if _, err := m.Get(id); err != nil {
		return nil, err
	}
	return ptyhold.ReadSpool(m.root, id, maxBytes), nil
}

// CaptureScreen is Capture rendered through a terminal emulator, at the
// session's own size — the PTY equivalent of `tmux capture-pane -p -S -`.
//
// Lines that scrolled off the top of the primary screen are included above the
// live view, so the preview can page through them. An inline agent such as
// Muse scrolls its transcript inside a region that is not the full screen, and
// a normal terminal scrollback never receives those lines.
//
// Callers that display or classify a session want this, not Capture: the raw
// spool is a byte stream full of cursor addressing and redraws, not a screen.
//
// The emulator is kept between calls and fed only the output since the last one,
// so this costs what the session has produced recently rather than everything it
// has ever produced.
func (m *Manager) CaptureScreen(id string) (string, error) {
	_, all, err := m.CaptureFrame(id)
	return all, err
}

// CaptureViewport is the live screen only.
func (m *Manager) CaptureViewport(id string) (string, error) {
	view, _, err := m.CaptureFrame(id)
	return view, err
}

// CaptureFrame returns the live screen and the same screen with scrolled-off
// lines above it. Attach uses both: the live screen is what it paints, and
// the lines above it are written into the terminal's scrollback.
func (m *Manager) CaptureFrame(id string) (view, all string, err error) {
	info, err := m.Get(id)
	if err != nil {
		return "", "", err
	}
	cols, rows := parseSize(info.Size)
	if cols <= 0 {
		cols = defaultCols
	}
	if rows <= 0 {
		rows = defaultRows
	}
	view, all = m.screenFor(id).capture(m.root, id, cols, rows)
	return view, all, nil
}

// TakeRedrawn returns transcript lines that left the viewport by a repaint,
// not by a linefeed, since the last call. Attach uses them so the terminal's
// own scrollback gains a line the raw PTY bytes will not scroll.
func (m *Manager) TakeRedrawn(id string) []string {
	sc := m.screenFor(id)
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.takeRedrawn()
}

// Kill terminates a session via the kill marker and waits for the holder to
// finish its cleanup.
func (m *Manager) Kill(id string) error {
	insp := ptyhold.InspectSession(m.root, id)
	if insp.Status == ptyhold.StatusGone {
		return ErrNotFound
	}
	if insp.Status != ptyhold.StatusRunning {
		return fmt.Errorf("pty: session %s has exited", id)
	}
	m.liftThrottle(id, insp.Meta.PID)
	if err := ptyhold.RequestKill(m.root, id); err != nil {
		return err
	}
	deadline := time.Now().Add(killTimeout)
	for time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		if now := ptyhold.InspectSession(m.root, id); now.Status != ptyhold.StatusRunning {
			m.dropConn(id)
			return nil
		}
	}
	m.dropConn(id)
	return fmt.Errorf("pty: session %s did not stop in time", id)
}

// liftThrottle lifts the memory throttle of the scope the session's command
// runs in, so its holder and command can act on the kill marker. The scope
// keeps its memory.max, and the next holder to join it applies the session's
// limits again (Scoper.Launch).
func (m *Manager) liftThrottle(id string, pid int) {
	lifter, ok := m.Scopes.(ThrottleLifter)
	if !ok || pid <= 0 {
		return
	}
	of := m.CgroupOf
	if of == nil {
		of = cgroup.Of
	}
	dir := of(pid)
	if dir == "" {
		return
	}
	if err := lifter.LiftThrottle(dir); err != nil {
		log.Printf("pty: %s: lift memory throttle before stop: %v", id, err)
	}
}

// Forget removes an exited session's directory entirely.
func (m *Manager) Forget(id string) error {
	insp := ptyhold.InspectSession(m.root, id)
	if insp.Status == ptyhold.StatusRunning {
		return fmt.Errorf("pty: session still running")
	}
	if insp.Status == ptyhold.StatusGone {
		// "Gone" means no meta and no exit file — but a leftover *directory* in
		// that state is the single most forgettable thing there is, and it is
		// what a killed-then-partly-cleaned session leaves behind. Refusing here
		// made such entries permanently unremovable: List and Get report them
		// (they only require the directory to exist), while Forget denied they
		// existed at all. Only a genuinely absent directory is not found.
		if _, err := os.Stat(ptyhold.Dir(m.root, id)); err != nil {
			return ErrNotFound
		}
	}
	m.dropScreen(id)
	return ptyhold.Cleanup(m.root, id)
}

// Subscribe returns everything currently in the spool for immediate replay
// plus a live channel fed from the session's socket. unsub must be called when
// the consumer goes away.
func (m *Manager) Subscribe(id string) ([]byte, <-chan []byte, func(), error) {
	if _, err := m.Get(id); err != nil {
		return nil, nil, nil, err
	}
	replay := ptyhold.ReadSpool(m.root, id, 1<<20)
	live := make(chan []byte, 256)

	conn, err := ptyhold.Dial(m.root, id)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("pty: session %s has exited", id)
	}
	done := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() {
			close(done)
			_ = conn.Close()
		})
	}
	m.subs.Add(1)
	go func() {
		defer m.subs.Done()
		defer close(live)
		buf := make([]byte, 16<<10)
		for {
			n, rerr := conn.Read(buf)
			if n > 0 {
				chunk := append([]byte(nil), buf[:n]...)
				select {
				case live <- chunk:
				case <-done:
					return
				}
			}
			if rerr != nil {
				return
			}
		}
	}()
	return replay, live, stop, nil
}

// CloseAll releases only serve-side resources. Holders are deliberately left
// running — surviving serve restarts and updates is their entire purpose.
func (m *Manager) CloseAll() {
	m.mu.Lock()
	conns := m.conns
	m.conns = map[string]net.Conn{}
	m.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	m.screenMu.Lock()
	m.screens = nil
	m.screenMu.Unlock()
	m.subs.Wait()
}

func sortSessions(list []SessionInfo) {
	for i := 1; i < len(list); i++ {
		for j := i; j > 0 && list[j].Started.Before(list[j-1].Started); j-- {
			list[j], list[j-1] = list[j-1], list[j]
		}
	}
}
