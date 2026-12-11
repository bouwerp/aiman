package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/agenthook"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/ptyruntime"
	"github.com/bouwerp/aiman/internal/usecase"
)

const (
	// ReviveBootWait bounds the wait for a revived agent's composer.
	ReviveBootWait = 20 * time.Second
	// SessionReviveTimeout bounds one session.revive: the holder start and
	// the boot wait.
	SessionReviveTimeout = ReviveBootWait + 40*time.Second
	// reviveBootPoll is how often the boot wait reads the screen.
	reviveBootPoll = 250 * time.Millisecond
	// reviveTrustSettle is the pause after a trust or update answer, which the
	// agent needs before it draws the next screen.
	reviveTrustSettle = time.Second
)

// Why a revive ran, as session.revived records it.
const (
	reviveAttach = "attach"
	revivePrompt = "prompt"
	reviveRPC    = "rpc"
	reviveParent = "parent"
)

// ReviveDeps is what serve's revive needs beyond the session row.
type ReviveDeps struct {
	// AimanDir is ~/.aiman; the native sidecar is
	// <AimanDir>/native-sessions/<id>.
	AimanDir string
	// BootWait is the boot wait budget; zero is ReviveBootWait.
	BootWait time.Duration
}

// SetReviveDeps turns serve's revive on. Before it, no call revives.
func (s *Server) SetReviveDeps(d ReviveDeps) {
	if d.BootWait <= 0 {
		d.BootWait = ReviveBootWait
	}
	s.revive = &d
}

// reviveRefusal is a revive serve will not run, with the code to answer.
type reviveRefusal struct {
	code, msg string
	// skip marks a session revive never applies to (a hidden helper, no
	// agent): attach and prompt go on as before instead of answering it.
	skip bool
}

func (r *reviveRefusal) Error() string { return r.msg }

// reviveErrResp answers a failed revive.
func reviveErrResp(id string, err error) Response {
	var r *reviveRefusal
	if errors.As(err, &r) {
		return errResp(id, r.code, r.msg)
	}
	return errResp(id, CodeCreateFailed, "revive: "+err.Error())
}

// reviveIfNeeded starts sess's agent again with its resume flag when its
// holder is gone, and reports whether it did. Callers decide who may revive:
// operator calls, and a parent prompting its own live descendant. The session
// lock covers only the liveness re-check and the create; the boot wait is the
// caller's (waitBoot).
func (s *Server) reviveIfNeeded(ctx context.Context, sess domain.Session, reason, by string) (bool, error) {
	if s.revive == nil || s.pty == nil {
		return false, nil
	}
	if err := reviveEligible(sess); err != nil {
		return false, err
	}
	if s.ptyRunning(sess.ID) {
		return false, nil
	}
	unlock := s.lockSession(sess.ID)
	launch, err := s.startRevive(ctx, sess)
	unlock()
	if err != nil || launch == nil {
		return false, err
	}
	s.afterRevive(ctx, sess, *launch, reason, by)
	return true, nil
}

// reviveEligible refuses a session revive does not apply to.
func reviveEligible(sess domain.Session) error {
	switch {
	case sess.Role.Hidden():
		return &reviveRefusal{code: CodeInvalidParams, msg: "session " + sess.ID + " is a hidden helper and is not revived", skip: true}
	case sess.IsLegacyTmux():
		return &reviveRefusal{code: CodeLegacyTerminal, msg: domain.NewLegacyTmuxError(sess).Error()}
	case sess.Backend != "" && sess.Backend != domain.BackendPTY:
		return &reviveRefusal{code: CodeInvalidParams, msg: "session " + sess.ID + " has no pty terminal", skip: true}
	case sess.AgentName == "":
		return &reviveRefusal{code: CodeInvalidParams, msg: "session " + sess.ID + " has no agent recorded", skip: true}
	}
	return nil
}

// startRevive re-checks liveness and creates the holder. It runs under the
// session lock and returns nil when another call revived it first.
func (s *Server) startRevive(ctx context.Context, sess domain.Session) (*usecase.ReviveLaunch, error) {
	if s.ptyRunning(sess.ID) {
		return nil, nil
	}
	sess = s.liveSession(ctx, sess)
	launch, err := usecase.ReviveCommand(sess, s.sidecarID(sess), usecase.ReviveOptions{NoUpdateGuard: s.noUpdateGuard()})
	if errors.Is(err, usecase.ErrReviveNeedsRestart) {
		return nil, &reviveRefusal{code: CodeReviveNeedsRestart, msg: fmt.Sprintf(
			"session %s has no agent session id to resume; run aiman session restart %s to relaunch it", sess.ID, sess.ID)}
	}
	if err != nil {
		return nil, err
	}
	if s.remote != nil {
		if err := usecase.PrepareRevive(ctx, s.remote, sess, launch.Command); err != nil {
			return nil, err
		}
	}
	if _, err := s.pty.Create(s.ptySpec(ctx, ptyruntime.Spec{
		ID:       sess.ID,
		Name:     sess.TerminalName,
		Dir:      usecase.RestartWorkingDir(sess),
		Command:  launch.Command,
		Env:      s.reviveEnv(ctx, sess, launch.Command),
		Role:     string(sess.Role),
		ParentID: sess.ParentID,
	})); err != nil {
		return nil, err
	}
	return &launch, nil
}

// reviveEnv is the environment a restart gives the agent: AWS from the row,
// the stored secrets, the AIMAN_* runtime env (which secrets cannot
// override), Kilo's allow list, the update guard and Qwen's key.
func (s *Server) reviveEnv(ctx context.Context, sess domain.Session, command string) map[string]string {
	env := map[string]string{}
	if sess.AWSConfig != nil {
		env = usecase.SharedSessionAWSEnv(sess.AWSConfig.SourceProfile, sess.AWSConfig.Region)
	}
	if s.repo != nil {
		secrets, err := s.repo.ListSecrets(ctx)
		if err != nil {
			log.Printf("revive %s: list secrets: %v", sess.ID, err)
		}
		for _, sec := range secrets {
			env[sec.Key] = sec.Value
		}
	}
	for k, v := range usecase.SessionRuntimeEnv(&sess) {
		env[k] = v
	}
	if s.remote != nil {
		usecase.ApplyKiloAllowEnv(ctx, s.remote, command, env)
	}
	usecase.LaunchEnv(env, command, s.noUpdateGuard())
	return env
}

// noUpdateGuard reports whether serve's config leaves agents' own updaters on.
func (s *Server) noUpdateGuard() bool {
	return s.restart.Config != nil && !s.restart.Config.AgentUpdateGuards()
}

// ptySpec completes a holder spec the way every pty serve creates is: the
// agent nice level, the cgroup scope and limits of its scope key, and the
// scope's TMPDIR.
func (s *Server) ptySpec(ctx context.Context, spec ptyruntime.Spec) ptyruntime.Spec {
	res := s.resourceOptions()
	scope := s.scopeKey(ctx, spec.ID)
	spec.Env = res.tmpEnv(scope, spec.Env)
	spec.AgentNice = int(s.agentNice.Load())
	spec.ScopeKey = scope
	spec.Limits = res.sessionLimits(scope)
	return spec
}

// sidecarID is the native id the hooks last wrote for sess, when it fits the
// session's agent.
func (s *Server) sidecarID(sess domain.Session) string {
	path, err := agenthook.StoredPath(s.revive.AimanDir, sess.ID)
	if err != nil {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	n := agenthook.ParseStored(raw)
	if !usecase.SidecarFits(sess, n) {
		return ""
	}
	return n.ID
}

// afterRevive records the revive, retracts a stored SessionEnd (the agent
// runs again) and points the agent at its handover only when its resume does
// not bring the conversation back or the handover is newer than the last
// pointer.
func (s *Server) afterRevive(ctx context.Context, sess domain.Session, launch usecase.ReviveLaunch, reason, by string) {
	s.appendEvent(ctx, sess.ID, domain.EventActorUser, domain.EventSessionRevived, map[string]any{
		"reason": reason, "agent": sess.AgentName, "resume_id_source": launch.ResumeIDSource, "by": by,
	})
	if clr, ok := s.repo.(agentEndedClearer); ok && sess.AgentEnded {
		if err := clr.ClearAgentEnded(ctx, sess.ID); err != nil {
			log.Printf("revive %s: clear ended: %v", sess.ID, err)
		}
	}
	if launch.Resumed && !s.handoverNewerThanPointer(sess) {
		return
	}
	s.queueHandoverPointer(ctx, sess, "restart")
}

// handoverNewerThanPointer reports whether sess's handover file changed after
// the last pointer serve queued for it.
func (s *Server) handoverNewerThanPointer(sess domain.Session) bool {
	dir, err := handoverDir(sess)
	if err != nil {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, domain.AimanHandoverFileName))
	if err != nil || info.IsDir() {
		return false
	}
	return info.ModTime().After(s.pointers.last(s.pointerDir(), sess.ID))
}

// waitBoot waits for a revived agent's composer, answering an update dialog
// with its skip key and a workspace-trust dialog with enter, once. It holds no
// session lock and gives its admission slot back while it sleeps. A composer
// that never shows is logged and the caller goes on, as the create path does.
func (s *Server) waitBoot(ctx context.Context, id string) {
	budget := ReviveBootWait
	if s.revive != nil {
		budget = s.revive.BootWait
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	sl := slotFrom(ctx)
	trusted := false
	for {
		pause := reviveBootPoll
		screen, err := s.captureScreen(id)
		if err == nil {
			switch step, key := usecase.ReadBootScreen(screen); step {
			case usecase.BootReady:
				return
			case usecase.BootUpdateDialog:
				_ = s.pty.Write(id, bootKey(key))
				pause = reviveTrustSettle
			case usecase.BootTrustDialog:
				if !trusted {
					trusted = true
					_ = s.pty.Write(id, []byte("\r"))
					pause = reviveTrustSettle
				}
			}
		}
		sl.pause()
		select {
		case <-ctx.Done():
			sl.resume(context.WithoutCancel(ctx))
			log.Printf("revive %s: boot wait ended before a ready composer: %v", id, ctx.Err())
			return
		case <-time.After(pause):
		}
		sl.resume(ctx)
	}
}

// bootKey is the bytes of an update dialog's skip key.
func bootKey(key string) []byte {
	switch key {
	case "enter":
		return []byte("\r")
	case "esc":
		return []byte("\x1b")
	}
	return []byte(key)
}

// waitBootInBackground answers a revived agent's boot dialogs after attach
// has answered; the attaching client watches the boot.
func (s *Server) waitBootInBackground(id string) {
	go s.waitBoot(context.Background(), id)
}

// handleSessionRevive is session.revive {session}: start the agent of a
// session whose holder is gone and wait for its boot. Operator only.
func (s *Server) handleSessionRevive(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "session.revive is the operator's: a session cannot revive one")
	}
	sess, fail, ok := s.resolveReq(ctx, req)
	if !ok {
		return fail
	}
	if s.revive == nil || s.pty == nil {
		return errResp(req.ID, CodeUnavailable, "revive is not available on this serve")
	}
	if err := reviveEligible(sess); err != nil {
		return reviveErrResp(req.ID, err)
	}
	ctx, cancel := context.WithTimeout(ctx, SessionReviveTimeout)
	defer cancel()
	revived, err := s.reviveIfNeeded(ctx, sess, reviveRPC, "operator")
	if err != nil {
		return reviveErrResp(req.ID, err)
	}
	if revived {
		s.waitBoot(ctx, sess.ID)
	}
	info := sessionInfo(s.liveSession(ctx, sess), req.Caller)
	s.decorateState(ctx, &info, sess)
	return Response{ID: req.ID, Result: map[string]any{"type": "session", "session": info, "revived": revived}}
}

// promptRevive revives a prompt's target when the caller may: the operator,
// or a session prompting its own descendant whose agent did not end (a child
// killed by a reboot). It waits for the composer before the prompt is typed.
func (s *Server) promptRevive(ctx context.Context, req Request, sess domain.Session, scope sessionScope, isSession bool) *Response {
	reason, by := revivePrompt, "operator"
	if isSession {
		if sess.ID == scope.caller || !scope.descends(sess.ID) || s.liveSession(ctx, sess).AgentEnded {
			return nil
		}
		reason, by = reviveParent, scope.caller
	}
	revived, err := s.reviveIfNeeded(ctx, sess, reason, by)
	var refusal *reviveRefusal
	if errors.As(err, &refusal) && refusal.skip {
		return nil
	}
	if err != nil {
		r := reviveErrResp(req.ID, err)
		return &r
	}
	if revived {
		s.waitBoot(ctx, sess.ID)
	}
	return nil
}

// attachRevive revives an attach target for an operator call. The boot wait
// runs in the background so the client sees the boot screens.
func (s *Server) attachRevive(ctx context.Context, req Request, id string) *Response {
	if s.revive == nil || s.isSessionCall(ctx, req) {
		return nil
	}
	sess, ok := s.findSession(ctx, id)
	if !ok {
		return nil
	}
	revived, err := s.reviveIfNeeded(ctx, sess, reviveAttach, "operator")
	var refusal *reviveRefusal
	if errors.As(err, &refusal) && refusal.skip {
		return nil
	}
	if err != nil {
		r := reviveErrResp(req.ID, err)
		return &r
	}
	if revived {
		s.waitBootInBackground(sess.ID)
	}
	return nil
}

// pointerLog remembers when serve last queued a handover pointer for each
// session, on disk under the aiman dir when there is one so a reboot keeps it.
type pointerLog struct {
	mu sync.Mutex
	at map[string]time.Time
}

func (p *pointerLog) record(dir, id string, at time.Time) {
	p.mu.Lock()
	if p.at == nil {
		p.at = map[string]time.Time{}
	}
	p.at[id] = at
	p.mu.Unlock()
	if dir == "" || agenthook.SafeSessionID(id) == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	path := filepath.Join(dir, agenthook.SafeSessionID(id))
	raw, _ := json.Marshal(map[string]any{"at": at.UTC()})
	_ = os.WriteFile(path, raw, 0o600)
}

func (p *pointerLog) last(dir, id string) time.Time {
	p.mu.Lock()
	at, ok := p.at[id]
	p.mu.Unlock()
	if ok || dir == "" || agenthook.SafeSessionID(id) == "" {
		return at
	}
	raw, err := os.ReadFile(filepath.Join(dir, agenthook.SafeSessionID(id)))
	if err != nil {
		return time.Time{}
	}
	var rec struct {
		At time.Time `json:"at"`
	}
	if json.Unmarshal(raw, &rec) != nil {
		return time.Time{}
	}
	return rec.At
}

// pointerDir holds the pointer log, or is empty before SetReviveDeps.
func (s *Server) pointerDir() string {
	if s.revive == nil || s.revive.AimanDir == "" {
		return ""
	}
	return filepath.Join(s.revive.AimanDir, "handover-pointers")
}
