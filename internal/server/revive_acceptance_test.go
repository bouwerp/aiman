package server

// Acceptance tests for the serve-revive design (piece P2). Do not edit.
//
// Contract assumed:
//
//	type ReviveDeps struct {
//		AimanDir string        // ~/.aiman; the sidecar is <AimanDir>/native-sessions/<id>
//		BootWait time.Duration // boot wait budget; zero is ReviveBootWait
//	}
//	func (s *Server) SetReviveDeps(d ReviveDeps)
//	const ReviveBootWait = 20 * time.Second
//	const SessionReviveTimeout time.Duration          // session.revive's handler limit
//	const CodeReviveNeedsRestart = "revive_needs_restart"
//	domain.EventSessionRevived = "session.revived"    // payload {reason, agent, resume_id_source, by}
//	SessionInfo.Terminal string `json:"terminal"`     // "running" or "exited"
//	session.revive {session} -> {"type":"session","session":…,"revived":bool}
//
// Revive creates the holder through s.pty.Create with the same spec helper as
// pty.create (AgentNice, ScopeKey, Limits, tmpEnv), the env restart builds
// (aimanRuntimeEnv, AWS from AWSConfig, stored secrets) and the command from
// usecase.ReviveCommand. The boot wait polls s.pty captures for a ready
// composer outside the session lock with the admission slot paused.
//
// The handover pointer: serve records when it last queued a handover pointer
// for a session (handover.point / queueHandoverPointer). A resume revive of
// claude queues none unless .aiman_handover.md is newer than that.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/agenthook"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/ptyruntime"
	"github.com/bouwerp/aiman/internal/ptyruntime/ptyfake"
	"github.com/bouwerp/aiman/internal/todo"
)

const (
	rvID     = "rv-sess"
	rvParent = "rv-parent"
	rvChild  = "rv-child"
	rvPeer   = "rv-peer"

	// rvReady is a claude composer; rvBooting is a splash with no composer.
	rvReady   = "╭────╮\n│ ❯  │\n╰────╯\n  ? for shortcuts"
	rvBooting = "Loading Claude Code…"
)

func rvRow(id, parent, stored string) domain.Session {
	return domain.Session{
		ID: id, Name: id, Group: "g", TerminalName: id, ParentID: parent,
		Backend: domain.BackendPTY, WorkingDirectory: "/w/" + id,
		AgentName: "claude", AgentSessionID: stored,
	}
}

// reviveServer stores rows whose holders are all exited, with captures showing
// screen and a boot wait of bootWait.
func reviveServer(t *testing.T, screen string, bootWait time.Duration, rows ...domain.Session) (*Server, *ptyfake.FakePTY, *fakeRemote, string) {
	t.Helper()
	srv, pty, remote := ptyServer(t, rows...)
	for _, r := range rows {
		pty.Add(ptyruntime.SessionInfo{ID: r.ID, Name: r.TerminalName, Dir: r.WorkingDirectory, Status: ptyruntime.StatusExited})
	}
	pty.SetDefaultScreen(screen)
	aimanDir := t.TempDir()
	srv.SetReviveDeps(ReviveDeps{AimanDir: aimanDir, BootWait: bootWait})
	srv.procInSession = func(int) bool { return false }
	return srv, pty, remote, aimanDir
}

func writeSidecar(t *testing.T, aimanDir, id, native string) {
	t.Helper()
	if err := agenthook.WriteStored(aimanDir, id, agenthook.Report{Native: agenthook.Native{ID: native}}); err != nil {
		t.Fatal(err)
	}
}

func createsFor(pty *ptyfake.FakePTY, id string) []ptyruntime.Spec {
	var out []ptyruntime.Spec
	for _, c := range pty.Creates() {
		if c.ID == id {
			out = append(out, c)
		}
	}
	return out
}

func revivedEvents(t *testing.T, srv *Server, id string) []domain.SessionEvent {
	t.Helper()
	lister, ok := srv.repo.(interface {
		ListSessionEvents(ctx context.Context, sessionID string, sinceSeq int64, limit int) ([]domain.SessionEvent, error)
	})
	if !ok {
		t.Fatal("test repo cannot list session events")
	}
	events, err := lister.ListSessionEvents(context.Background(), id, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	var out []domain.SessionEvent
	for _, ev := range events {
		if ev.Kind == domain.EventSessionRevived {
			out = append(out, ev)
		}
	}
	return out
}

func eventPayload(t *testing.T, ev domain.SessionEvent) map[string]any {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		t.Fatalf("payload %s: %v", ev.Payload, err)
	}
	return p
}

// typedPrompt reports whether serve typed a prompt into id (the prompt file
// SendSessionPrompt hands to the terminal).
func typedPrompt(remote *fakeRemote, id string) bool {
	remote.mu.Lock()
	defer remote.mu.Unlock()
	for _, e := range remote.execs {
		if strings.Contains(e, "aiman-prompt-"+id) {
			return true
		}
	}
	return false
}

func rvResult(t *testing.T, resp Response) map[string]any {
	t.Helper()
	return lifecycleResult(t, resp)
}

// --- pty.attach ---

func TestReviveOperatorAttachStartsHolderAndAttachesAtOnce(t *testing.T) {
	srv, pty, _, _ := reviveServer(t, rvBooting, 10*time.Second, rvRow(rvID, "", "stored-1"))
	start := time.Now()
	first, _ := attachLines(t, srv, "", scopeNoPID, rvID)
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("attach took %s: it must not wait for the boot", took)
	}
	resp := decodeAttachLine(t, first)
	if got := rvResult(t, resp); got["type"] != "pty_attached" {
		t.Fatalf("first line = %q, want pty_attached", first)
	}
	specs := createsFor(pty, rvID)
	if len(specs) != 1 {
		t.Fatalf("creates = %+v, want one revive", pty.Creates())
	}
	if !strings.Contains(specs[0].Command, "--resume stored-1") {
		t.Fatalf("command = %q, want --resume stored-1", specs[0].Command)
	}
	if specs[0].Dir != "/w/"+rvID {
		t.Fatalf("dir = %q", specs[0].Dir)
	}
	evs := revivedEvents(t, srv, rvID)
	if len(evs) != 1 || eventPayload(t, evs[0])["reason"] != "attach" {
		t.Fatalf("revived events = %+v, want one with reason attach", evs)
	}
}

func TestReviveAttachPrefersSidecarID(t *testing.T) {
	srv, pty, _, aimanDir := reviveServer(t, rvReady, 2*time.Second, rvRow(rvID, "", "stored-1"))
	writeSidecar(t, aimanDir, rvID, "side-1")
	attachLines(t, srv, "", scopeNoPID, rvID)
	specs := createsFor(pty, rvID)
	if len(specs) != 1 {
		t.Fatalf("creates = %+v", pty.Creates())
	}
	if !strings.Contains(specs[0].Command, "--resume side-1") || strings.Contains(specs[0].Command, "stored-1") {
		t.Fatalf("command = %q, want the sidecar id only", specs[0].Command)
	}
}

func TestReviveOperatorAttachRevivesEndedAgent(t *testing.T) {
	row := rvRow(rvID, "", "stored-1")
	row.AgentEnded = true
	srv, pty, _, _ := reviveServer(t, rvReady, 2*time.Second, row)
	attachLines(t, srv, "", scopeNoPID, rvID)
	if len(createsFor(pty, rvID)) != 1 {
		t.Fatalf("operator attach did not revive an ended agent: %+v", pty.Creates())
	}
}

func TestReviveSessionCallerAttachNeverRevives(t *testing.T) {
	srv, pty, _, _ := reviveServer(t, rvReady, 2*time.Second,
		rvRow(rvParent, "", "p-1"), rvRow(rvChild, rvParent, "c-1"))
	pty.Add(ptyruntime.SessionInfo{ID: rvParent, Name: rvParent, Dir: "/w/" + rvParent})
	attachLines(t, srv, rvParent, scopeNoPID, rvChild)
	if n := len(pty.Creates()); n != 0 {
		t.Fatalf("a session caller's attach revived: %+v", pty.Creates())
	}
}

func TestReviveAttachToRunningHolderDoesNotCreate(t *testing.T) {
	srv, pty, _, _ := reviveServer(t, rvReady, 2*time.Second, rvRow(rvID, "", "stored-1"))
	pty.Add(ptyruntime.SessionInfo{ID: rvID, Name: rvID, Dir: "/w/" + rvID})
	first, _ := attachLines(t, srv, "", scopeNoPID, rvID)
	if got := rvResult(t, decodeAttachLine(t, first)); got["type"] != "pty_attached" {
		t.Fatalf("first line = %q", first)
	}
	if len(pty.Creates()) != 0 {
		t.Fatalf("a running session was revived: %+v", pty.Creates())
	}
}

// --- session.prompt ---

func TestReviveOperatorPromptWaitsForBootThenTypes(t *testing.T) {
	srv, pty, remote, _ := reviveServer(t, rvBooting, 10*time.Second, rvRow(rvID, "", "stored-1"))
	answer := make(chan Response, 1)
	go func() {
		answer <- rpc(t, srv, "", "session.prompt", map[string]any{"id": rvID, "text": "carry on", "force": true})
	}()
	waitFor(t, "the revive", func() bool { return len(createsFor(pty, rvID)) == 1 })
	time.Sleep(400 * time.Millisecond)
	if typedPrompt(remote, rvID) {
		t.Fatal("the prompt was typed before the composer was ready")
	}
	pty.SetDefaultScreen(rvReady)
	select {
	case resp := <-answer:
		if resp.Error != nil {
			t.Fatalf("prompt after revive: %+v", resp.Error)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("prompt did not finish after the composer became ready")
	}
	if !typedPrompt(remote, rvID) {
		t.Fatal("the prompt was never typed")
	}
	evs := revivedEvents(t, srv, rvID)
	if len(evs) != 1 || eventPayload(t, evs[0])["reason"] != "prompt" {
		t.Fatalf("revived events = %+v, want one with reason prompt", evs)
	}
}

func TestReviveParentPromptRevivesDescendantKilledByReboot(t *testing.T) {
	srv, pty, _, _ := reviveServer(t, rvReady, 3*time.Second,
		rvRow(rvParent, "", "p-1"), rvRow(rvChild, rvParent, "c-1"))
	pty.Add(ptyruntime.SessionInfo{ID: rvParent, Name: rvParent, Dir: "/w/" + rvParent})
	resp := rpc(t, srv, rvParent, "session.prompt", map[string]any{"id": rvChild, "text": "status?", "force": true})
	if resp.Error != nil {
		t.Fatalf("parent prompt: %+v", resp.Error)
	}
	specs := createsFor(pty, rvChild)
	if len(specs) != 1 || !strings.Contains(specs[0].Command, "--resume c-1") {
		t.Fatalf("creates = %+v, want the child revived with --resume c-1", pty.Creates())
	}
	evs := revivedEvents(t, srv, rvChild)
	if len(evs) != 1 || eventPayload(t, evs[0])["reason"] != "parent" {
		t.Fatalf("revived events = %+v, want one with reason parent", evs)
	}
}

func TestReviveParentPromptLeavesEndedDescendant(t *testing.T) {
	child := rvRow(rvChild, rvParent, "c-1")
	child.AgentEnded = true
	srv, pty, _, _ := reviveServer(t, rvReady, 2*time.Second, rvRow(rvParent, "", "p-1"), child)
	pty.Add(ptyruntime.SessionInfo{ID: rvParent, Name: rvParent, Dir: "/w/" + rvParent})
	rpc(t, srv, rvParent, "session.prompt", map[string]any{"id": rvChild, "text": "status?", "force": true})
	if len(pty.Creates()) != 0 {
		t.Fatalf("a parent revived a finished child: %+v", pty.Creates())
	}
}

func TestRevivePeerPromptNeverRevives(t *testing.T) {
	old := steerCoalesceWindow
	steerCoalesceWindow = testSteerWindow
	t.Cleanup(func() { steerCoalesceWindow = old })
	srv, pty, _, _ := reviveServer(t, rvReady, 2*time.Second, rvRow(rvPeer, "", "x-1"), rvRow(rvID, "", "stored-1"))
	pty.Add(ptyruntime.SessionInfo{ID: rvPeer, Name: rvPeer, Dir: "/w/" + rvPeer})
	srv.target = &fakeSteerTarget{held: steerHeldWorking}
	srv.EnableTodos(todo.NewFiles(t.TempDir()), &fakeSteerStore{})
	rpc(t, srv, rvPeer, "session.prompt", map[string]any{"id": rvID, "text": "hi"})
	rpc(t, srv, rvPeer, "steer.send", map[string]any{"session": rvID, "text": "hi"})
	if len(pty.Creates()) != 0 {
		t.Fatalf("a peer revived a session: %+v", pty.Creates())
	}
}

// --- refusals ---

func TestReviveNoNativeIDNeedsRestart(t *testing.T) {
	srv, pty, _, _ := reviveServer(t, rvReady, 2*time.Second, rvRow(rvID, "", ""))
	for _, m := range []struct {
		method string
		params map[string]any
	}{
		{"session.revive", map[string]any{"session": rvID}},
		{"session.prompt", map[string]any{"id": rvID, "text": "hi", "force": true}},
	} {
		resp := rpc(t, srv, "", m.method, m.params)
		wantCode(t, resp, CodeReviveNeedsRestart)
		if !strings.Contains(resp.Error.Message, "aiman session restart") {
			t.Fatalf("%s: message %q must name aiman session restart", m.method, resp.Error.Message)
		}
	}
	if len(pty.Creates()) != 0 {
		t.Fatalf("revived with no native id: %+v", pty.Creates())
	}
}

func TestReviveLegacyTmuxIsLegacyTerminal(t *testing.T) {
	srv, pty, _ := ptyServer(t, legacyRow())
	srv.SetReviveDeps(ReviveDeps{AimanDir: t.TempDir(), BootWait: time.Second})
	wantCode(t, rpc(t, srv, "", "session.revive", map[string]any{"session": "old"}), CodeLegacyTerminal)
	if len(pty.Creates()) != 0 {
		t.Fatalf("a legacy row was revived: %+v", pty.Creates())
	}
}

func TestReviveHiddenRoleNeverRevived(t *testing.T) {
	row := rvRow(rvID, "", "stored-1")
	row.Role = domain.SessionRoleConsult
	srv, pty, _, _ := reviveServer(t, rvReady, 2*time.Second, row)
	attachLines(t, srv, "", scopeNoPID, rvID)
	wantCode(t, rpc(t, srv, "", "session.revive", map[string]any{"session": rvID}), CodeInvalidParams)
	rpc(t, srv, "", "session.prompt", map[string]any{"id": rvID, "text": "hi", "force": true})
	if len(pty.Creates()) != 0 {
		t.Fatalf("a hidden helper was revived: %+v", pty.Creates())
	}
}

// --- session.revive ---

func TestReviveRPCAnswersRevived(t *testing.T) {
	srv, pty, _, _ := reviveServer(t, rvReady, 3*time.Second, rvRow(rvID, "", "stored-1"))
	got := rvResult(t, rpc(t, srv, "", "session.revive", map[string]any{"session": rvID}))
	if got["type"] != "session" || got["revived"] != true {
		t.Fatalf("first revive = %v, want revived true", got)
	}
	sess, _ := got["session"].(map[string]any)
	if sess["id"] != rvID {
		t.Fatalf("session = %v", got["session"])
	}
	if len(createsFor(pty, rvID)) != 1 {
		t.Fatalf("creates = %+v", pty.Creates())
	}
	// The holder now runs: a second call starts nothing.
	got = rvResult(t, rpc(t, srv, "", "session.revive", map[string]any{"session": rvID}))
	if got["revived"] != false {
		t.Fatalf("second revive = %v, want revived false", got)
	}
	if len(createsFor(pty, rvID)) != 1 {
		t.Fatalf("a running session was created again: %+v", pty.Creates())
	}
}

// After a reboot serve may not list the holder at all.
func TestReviveRPCRevivesAMissingHolder(t *testing.T) {
	srv, pty, _ := ptyServer(t, rvRow(rvID, "", "stored-1"))
	pty.SetDefaultScreen(rvReady)
	srv.SetReviveDeps(ReviveDeps{AimanDir: t.TempDir(), BootWait: 3 * time.Second})
	got := rvResult(t, rpc(t, srv, "", "session.revive", map[string]any{"session": rvID}))
	if got["revived"] != true || len(createsFor(pty, rvID)) != 1 {
		t.Fatalf("revive = %v, creates %+v", got, pty.Creates())
	}
}

func TestReviveRPCNeedsOperator(t *testing.T) {
	srv, pty, _, _ := reviveServer(t, rvReady, 2*time.Second,
		rvRow(rvParent, "", "p-1"), rvRow(rvChild, rvParent, "c-1"))
	pty.Add(ptyruntime.SessionInfo{ID: rvParent, Name: rvParent, Dir: "/w/" + rvParent})
	wantCode(t, rpc(t, srv, rvParent, "session.revive", map[string]any{"session": rvChild}), CodeNeedsOperator)
	if len(pty.Creates()) != 0 {
		t.Fatalf("a session caller revived: %+v", pty.Creates())
	}
}

// --- what the revived holder gets ---

type secretSaver interface {
	SaveSecret(ctx context.Context, s domain.Secret) error
}

func TestReviveEnvMatchesRestart(t *testing.T) {
	row := rvRow(rvID, "", "stored-1")
	row.AWSConfig = &domain.AWSConfig{Region: "eu-west-1"}
	srv, pty, _, _ := reviveServer(t, rvReady, 3*time.Second, row)
	saver, ok := srv.repo.(secretSaver)
	if !ok {
		t.Fatal("test repo cannot save secrets")
	}
	if err := saver.SaveSecret(context.Background(), domain.Secret{Key: "MY_API_KEY", Value: "v-1"}); err != nil {
		t.Fatal(err)
	}
	tmpRoot := t.TempDir()
	srv.SetResources(ResourceOptions{TmpRoot: tmpRoot})
	srv.SetAgentNice(7)

	rvResult(t, rpc(t, srv, "", "session.revive", map[string]any{"session": rvID}))
	specs := createsFor(pty, rvID)
	if len(specs) != 1 {
		t.Fatalf("creates = %+v", pty.Creates())
	}
	spec := specs[0]
	for k, v := range map[string]string{
		"AWS_REGION": "eu-west-1",
		"MY_API_KEY": "v-1",
		"AIMAN_ID":   rvID,
		"AIMAN_ENV":  "1",
	} {
		if spec.Env[k] != v {
			t.Errorf("env %s = %q, want %q (env %v)", k, spec.Env[k], v, spec.Env)
		}
	}
	if tmp := spec.Env["TMPDIR"]; !strings.HasPrefix(tmp, tmpRoot) || !strings.Contains(tmp, rvID) {
		t.Errorf("TMPDIR = %q, want the session's under %s", tmp, tmpRoot)
	}
	if spec.AgentNice != 7 {
		t.Errorf("agent nice = %d, want 7", spec.AgentNice)
	}
	if spec.ScopeKey != rvID {
		t.Errorf("scope key = %q, want %q", spec.ScopeKey, rvID)
	}
}

// The boot wait holds neither the session lock nor an admission slot.
func TestReviveBootWaitHoldsNoLockOrSlot(t *testing.T) {
	srv, pty, _, _ := reviveServer(t, rvBooting, 4*time.Second, rvRow(rvID, "", "stored-1"))
	srv.SetHostLoad(config.HostLoadConfig{MaxInflight: 1})
	answer := make(chan Response, 1)
	go func() {
		answer <- admCall(context.Background(), t, srv, "", scopeNoPID, "session.revive", map[string]any{"session": rvID})
	}()
	t.Cleanup(func() { <-answer })
	waitFor(t, "the revive to create the holder", func() bool { return len(createsFor(pty, rvID)) == 1 })
	time.Sleep(100 * time.Millisecond)

	locked := make(chan struct{})
	go func() { srv.lockSession(rvID)(); close(locked) }()
	select {
	case <-locked:
	case <-time.After(time.Second):
		t.Fatal("the session lock is held during the boot wait")
	}

	got := make(chan Response, 1)
	go func() {
		got <- admCall(context.Background(), t, srv, "", scopeNoPID, "session.get", map[string]any{"id": rvID})
	}()
	select {
	case resp := <-got:
		if resp.Error != nil {
			t.Fatalf("session.get during the boot wait: %+v", resp.Error)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("session.get blocked behind the boot wait")
	}
}

func TestReviveLedgerNeverHoldsTheID(t *testing.T) {
	srv, _, _, aimanDir := reviveServer(t, rvReady, 3*time.Second,
		rvRow(rvID, "", "stored-1"), rvRow(rvChild, "", "stored-2"))
	writeSidecar(t, aimanDir, rvID, "side-1")
	rvResult(t, rpc(t, srv, "", "session.revive", map[string]any{"session": rvID}))
	rvResult(t, rpc(t, srv, "", "session.revive", map[string]any{"session": rvChild}))

	for _, c := range []struct{ id, source, secret string }{
		{rvID, "sidecar", "side-1"},
		{rvChild, "stored", "stored-2"},
	} {
		evs := revivedEvents(t, srv, c.id)
		if len(evs) != 1 {
			t.Fatalf("%s: revived events = %+v", c.id, evs)
		}
		p := eventPayload(t, evs[0])
		if p["reason"] != "rpc" || p["agent"] != "claude" || p["resume_id_source"] != c.source {
			t.Fatalf("%s: payload = %v", c.id, p)
		}
		if strings.Contains(string(evs[0].Payload), c.secret) || strings.Contains(string(evs[0].Payload), "stored-1") {
			t.Fatalf("%s: payload holds the native id: %s", c.id, evs[0].Payload)
		}
	}
}

func TestReviveTerminalFieldOnListAndGet(t *testing.T) {
	srv, pty, _, _ := reviveServer(t, rvReady, 2*time.Second,
		rvRow(rvID, "", "stored-1"), rvRow(rvPeer, "", "x-1"))
	pty.Add(ptyruntime.SessionInfo{ID: rvPeer, Name: rvPeer, Dir: "/w/" + rvPeer})

	var list struct {
		Sessions []map[string]any `json:"sessions"`
	}
	rpcOK(t, srv, "", "session.list", map[string]any{}, &list)
	got := map[string]any{}
	for _, s := range list.Sessions {
		got[s["id"].(string)] = s["terminal"]
	}
	if got[rvID] != "exited" || got[rvPeer] != "running" {
		t.Fatalf("terminal = %v, want %s exited and %s running", got, rvID, rvPeer)
	}
	var one struct {
		Session map[string]any `json:"session"`
	}
	rpcOK(t, srv, "", "session.get", map[string]any{"id": rvID}, &one)
	if one.Session["terminal"] != "exited" {
		t.Fatalf("session.get terminal = %v, want exited", one.Session["terminal"])
	}
}

// --- the handover pointer ---

func restartPointers(store *fakeSteerStore, id string) int {
	store.mu.Lock()
	defer store.mu.Unlock()
	n := 0
	for _, r := range store.recs {
		if r.SessionID == id && strings.Contains(r.Text, HandoverRestartNote) {
			n++
		}
	}
	return n
}

// pointerServer is a revive server whose session has a handover file and one
// pointer already queued through handover.point.
func pointerServer(t *testing.T) (*Server, *fakeSteerStore, string) {
	t.Helper()
	old := steerCoalesceWindow
	steerCoalesceWindow = testSteerWindow
	t.Cleanup(func() { steerCoalesceWindow = old })
	row := rvRow(rvID, "", "stored-1")
	row.WorkingDirectory = t.TempDir()
	file := filepath.Join(row.WorkingDirectory, domain.AimanHandoverFileName)
	if err := os.WriteFile(file, []byte("# Handover\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, _, _, _ := reviveServer(t, rvReady, 3*time.Second, row)
	srv.target = &fakeSteerTarget{held: steerHeldWorking}
	store := &fakeSteerStore{}
	srv.EnableTodos(todo.NewFiles(t.TempDir()), store)
	rpcOK(t, srv, "", "handover.point", map[string]any{"session": rvID}, nil)
	waitFor(t, "the first pointer", func() bool { return restartPointers(store, rvID) == 1 })
	return srv, store, file
}

func TestRevivePointerSkippedWithNoNewerHandover(t *testing.T) {
	srv, store, file := pointerServer(t)
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(file, past, past); err != nil {
		t.Fatal(err)
	}
	rvResult(t, rpc(t, srv, "", "session.revive", map[string]any{"session": rvID}))
	time.Sleep(300 * time.Millisecond)
	if n := restartPointers(store, rvID); n != 1 {
		t.Fatalf("pointers = %d, want no new pointer after a claude resume revive", n)
	}
}

func TestRevivePointerQueuedWhenHandoverIsNewer(t *testing.T) {
	srv, store, file := pointerServer(t)
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(file, future, future); err != nil {
		t.Fatal(err)
	}
	rvResult(t, rpc(t, srv, "", "session.revive", map[string]any{"session": rvID}))
	waitFor(t, "a pointer at the newer handover", func() bool { return restartPointers(store, rvID) == 2 })
}

// --- client deadlines and the update gate ---

func TestReviveAndPromptAreSlowCalls(t *testing.T) {
	d, long := slowCall("session.revive")
	if !long {
		t.Fatal("session.revive is not a long call for the update gate")
	}
	if d <= SessionReviveTimeout || SessionReviveTimeout < ReviveBootWait {
		t.Fatalf("session.revive deadline %s must pass its handler limit %s (boot wait %s)", d, SessionReviveTimeout, ReviveBootWait)
	}
	if _, long := slowCall("session.prompt"); !long {
		t.Fatal("session.prompt is not a long call for the update gate")
	}
	if callDeadline("session.prompt") < 30*time.Second {
		t.Fatalf("session.prompt deadline %s shrank", callDeadline("session.prompt"))
	}
}
