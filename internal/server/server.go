package server

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bouwerp/aiman/internal/agentupdate"
	"github.com/bouwerp/aiman/internal/artifact"
	"github.com/bouwerp/aiman/internal/cgroup"
	"github.com/bouwerp/aiman/internal/ciwatch"
	"github.com/bouwerp/aiman/internal/coordinator"
	"github.com/bouwerp/aiman/internal/design"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/handoverchild"
	"github.com/bouwerp/aiman/internal/hoststats"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/limits"
	"github.com/bouwerp/aiman/internal/memory"
	"github.com/bouwerp/aiman/internal/memoryjob"
	"github.com/bouwerp/aiman/internal/notify"
	"github.com/bouwerp/aiman/internal/ptyruntime"
	"github.com/bouwerp/aiman/internal/review"
	"github.com/bouwerp/aiman/internal/secretstore"
	"github.com/bouwerp/aiman/internal/selfupdate"
	"github.com/bouwerp/aiman/internal/todo"
	"github.com/bouwerp/aiman/internal/usage"
	"github.com/bouwerp/aiman/internal/verify"
)

// rememberedPane is the last rendered screen served for one session. The next
// capture diffs against it. One memory per session, not per client: a client
// whose hash does not match gets a full screen.

type sessionCreator interface {
	CreateSession(ctx context.Context, cfg domain.SessionConfig) (*domain.Session, error)
}

// PTYRuntime is the slice of the PTY runtime serve uses. Production passes a
// *ptyruntime.Manager; a nil runtime means serve hosts no terminals.
type PTYRuntime interface {
	Create(spec ptyruntime.Spec) (*ptyruntime.SessionInfo, error)
	List() []ptyruntime.SessionInfo
	Get(id string) (*ptyruntime.SessionInfo, error)
	Write(id string, data []byte) error
	Resize(id string, cols, rows int) error
	Capture(id string, maxBytes int) ([]byte, error)
	CaptureScreen(id string) (string, error)
	CaptureFrame(id string) (view, all string, err error)
	TakeRedrawn(id string) []string
	OnAltScreen(id string) bool
	Kill(id string) error
	Forget(id string) error
	Subscribe(id string) ([]byte, <-chan []byte, func(), error)
}

var _ PTYRuntime = (*ptyruntime.Manager)(nil)

// isNilPTY reports a nil interface or an interface holding a nil pointer, so
// a typed nil never reaches the s.pty != nil checks.
func isNilPTY(p PTYRuntime) bool {
	if p == nil {
		return true
	}
	v := reflect.ValueOf(p)
	return v.Kind() == reflect.Pointer && v.IsNil()
}

type Server struct {
	procsLogMu sync.Mutex
	procsLogAt time.Time // last "procs:" line, at most one a minute

	ln   *Listener
	repo domain.SessionRepository
	// feed is the feed.* RPCs' wiring (SetFeed); nil until serve wires it.
	feed     atomic.Pointer[FeedDeps]
	sessList sessionListCache
	remote   domain.RemoteExecutor
	create   sessionCreator
	ctxStore domain.ContextStore
	// notesState is the note store's wiring (SetNotes and friends).
	notesState
	pty PTYRuntime
	// procInSession overrides inHolderTree, so tests can fake the ancestry check.
	procInSession func(pid int) bool
	// sessionOfPID overrides holderSessionOf, so tests can fake which
	// holder owns a pid.
	sessionOfPID func(pid int) (string, bool)
	// peerNotesOff is sessions.peer_notes: false.
	peerNotesOff atomic.Bool
	// steerHooksOff is sessions.steer_hooks: false.
	steerHooksOff atomic.Bool
	// steerDir is the root of the steering flag files (~/.aiman/steer), set
	// before EnableTodos; empty writes no flags.
	steerDir string
	// agentNice is host.load.agent_nice, the nice increment pty.create
	// gives every agent pty.
	agentNice atomic.Int32
	// resources is the resources block: per-session cgroup limits and
	// scratch directories. Nil until SetResources.
	resources atomic.Pointer[ResourceOptions]
	// sampler holds the resource sampler once RunResources started it.
	sampler atomic.Pointer[cgroup.Sampler]
	// resourcesMu serialises every change of session limits that reaches
	// systemd: resources.settings_set, session.limits, a holder's scope
	// step and an adoption, so none applies limits another has replaced.
	resourcesMu sync.Mutex
	// resourcesHost is the host's resources store and the pushed block;
	// see SetResourcesStore and SetResourcesPushed.
	resourcesHost atomic.Pointer[resourcesHost]
	// onResources run under resourcesMu after the session defaults change.
	onResources []func(cgroup.Limits)
	// scratch is the last scratch janitor pass.
	scratch atomic.Pointer[scratchPass]
	// press is the host pressure gate, made on first use (pressure()).
	pressOnce sync.Once
	press     *pressureGate
	version   string
	// harness runs scenarios for testers; nil until SetHarness.
	harness *harnessState

	// hub carries events published by handlers to session.events streams.
	hub *eventHub

	mu     sync.Mutex
	sessMu map[string]*sync.Mutex

	// attaches counts live pty.attach streams per session so a dashboard
	// preview fit cannot shrink a session out from under a fullscreen client.
	attachMu sync.Mutex
	attaches map[string]int

	// panes remembers the last rendered capture per session so a preview poll
	// can return a row patch instead of the whole screen.
	paneMu sync.Mutex
	panes  map[string]rememberedPane

	// todos holds each session's to-do list and steer queues notes for agents.
	// Both stay nil until EnableTodos; Kick and Forget on a nil steerer are
	// no-ops, so handlers call them unconditionally.
	todos todoStore
	steer *steerer

	// steerMu guards in-flight typing and the time confirm last finished.
	// A timeout after the text is in the composer must not type it again, and
	// the classifier quiet window runs from confirm, not from the first Return.
	steerMu      sync.Mutex
	steerFlights map[string]steerFlight
	steerSettled map[string]time.Time
	// target is the session side of steering, the Server itself outside tests.
	target steerTarget

	// usage follows transcripts. reporter prices the stored buckets for usage.get.
	// Both stay nil until EnableUsage, and a nil tracker kick is a no-op.
	usage    *usage.Tracker
	reporter usageReporter
	// usageDefaultBudget is usage.budgets.default_tokens; 0 is none.
	usageDefaultBudget int64
	// todoLocks holds one *sync.Mutex per session id around a to-do write and
	// its render.
	todoLocks sync.Map
	// uncertainPanes holds the hash of the last low-confidence pane recorded
	// per session id, so a pane that does not change is recorded once.
	uncertainPanes sync.Map
	// sessionStates holds one cachedState per session id, written by the state
	// sweep and read by the event stream.
	sessionStates sync.Map
	// sweepMu is held while a sweep runs, so sweeps never stack. sweepSkipped
	// counts ticks lost to a running or overlong sweep.
	sweepMu      sync.Mutex
	sweepSkipped atomic.Int64
	// sweepMemos holds, per session id, the hook state the last pass saw and
	// the pass that last captured it; sweepPass counts passes. Both are guarded
	// by sweepMu. A pass drops the memo of every session no longer active.
	sweepMemos map[string]*sweepMemo
	sweepPass  uint64
	// sweepEvery is the sweep's current period in nanoseconds; zero is
	// notifySweepEvery.
	sweepEvery atomic.Int64

	// memoryJobs queues handover-derived memory candidates for the laptop.
	memoryJobs *memoryjob.Queue
	// handoverNotePut stores handover candidates as notes (SetHandoverNotePutter).
	handoverNotePut HandoverNotePutter
	// memBroker answers memory.recall and the other shared-memory methods;
	// nil while memory is off (SetMemory).
	memBroker atomic.Pointer[memory.Broker]
	// memEngineState reads the engine reconciler's state and error for
	// memory.status; nil answers "" for both.
	memEngineState atomic.Pointer[func() (string, string)]
	// memLLMInfo reads the engine's resolved LLM provider and host logins
	// for memory.status (SetMemoryLLMInfo).
	memLLMInfo atomic.Pointer[func() MemoryLLMInfo]
	// memHome is the home memory.import reads agent memories under; empty
	// is the user's home (SetMemoryHome).
	memHome atomic.Pointer[string]

	// ciWatch polls watched sessions' PRs; nil until SetCIWatcher.
	ciWatch *ciwatch.Watcher
	// ciLocal runs the local CI gate and answers ci.gate; nil until SetCILocal.
	ciLocal *ciLocalState
	// verifier runs reviewer sessions; nil until SetVerifier.
	verifier *verify.Manager
	// land holds session.land's lock directory and local gate.
	land landDeps
	// children holds the child-care pass's verdicts and the probe's memo.
	children childCare
	// handovers runs handover child agents; nil until SetHandovers, and then
	// writeHandover keeps the mechanical write and enqueues the memory job.
	handovers *handoverchild.Manager
	// designer publishes design pages; nil until SetDesignPublisher.
	designer *design.Publisher
	// artifacts publishes artifact pages; nil until SetArtifactPublisher.
	artifacts *artifact.Publisher
	// secrets is the per-session secret store; nil until SetSecretStore.
	secrets *secretstore.Store
	// secretValues caches exactRedactions' read of the store.
	secretValues secretValueCache
	// artifactDefaults is the host's default share list; nil until
	// SetArtifactDefaults.
	artifactDefaults ArtifactDefaultsStore
	// google is the Google integration; nil until SetGoogle.
	google *googleService
	// inbox holds files the operator shares; nil until SetInboxRoot.
	inbox *fileInbox
	// transcripts opens vendor transcripts; nil until SetTranscripts.
	transcripts TranscriptSource
	// trPins are the readers session.transcript opened lately, which the
	// event poll watches.
	trPins transcriptPins

	// agents is the model tiers from this host's config; agentInstalled
	// reports whether a command resolves on this host. session.create with no
	// agent picks from the tiers. Both stay empty until SetAgentChoice.
	agents         config.AgentsConfig
	agentInstalled func(ctx context.Context, command string) bool
	// consultDir holds consult scratch directories; empty is
	// ~/.aiman/consults (SetConsultDir).
	consultDir string
	// overview is the running overview run; overviewDir holds runs (empty is
	// ~/.aiman/overviews), overviewTimeout bounds one and overviewPoll is how
	// often its watcher looks for the report (zero is the default).
	overviewMu      sync.Mutex
	overview        overviewState
	overviewDir     string
	overviewTimeout time.Duration
	overviewPoll    time.Duration

	// reviewGH reads PRs and reviewWT makes their worktrees; review creates
	// fail until both are set. reviewDir holds each review's state file and
	// scratch directory; empty is ~/.aiman/pr-reviews. reviewLocks holds one
	// *sync.Mutex per PR ref around a review create.
	reviewGH     review.GitHub
	reviewWT     ReviewWorktrees
	reviewDir    string
	reviewLocks  sync.Map
	reviewRunner review.Runner
	reviewCfg    config.ReviewConfig
	reviewRepos  map[string]config.RepoBootstrap

	// repos caches repo.list; empty until SetRepoLister.
	repos repoCache
	// restart is what session.restart needs beyond the session; empty until
	// SetRestartDeps, and a restart then launches the bare agent command.
	restart RestartDeps
	// revive is what serve's own revive needs; nil until SetReviveDeps, and
	// nothing is revived then.
	revive *ReviveDeps
	// pointers records when serve last queued a handover pointer per session.
	pointers pointerLog
	// hostStats samples /proc for host.stats, on its first call.
	hostStats *hoststats.Sampler
	// limits caches each provider's remaining allowance; nil until SetLimits.
	limits *limits.Manager
	aws    *awsState
	// holderHeld overrides heldByHolder, so tests can fake a holder.
	holderHeld func(pid int) bool
	// cgroupOf overrides cgroup.Of, and adoptProcs the Systemd.Adopt call,
	// so tests can fake a host's cgroups.
	cgroupOf   func(pid int) string
	adoptProcs func(ctx context.Context, key string, l cgroup.Limits, pids func() []int) (int, error)
	// adoptOutside gates the one log line of a serve outside the user
	// manager; adoptErrs holds the last failure logged per session.
	adoptOutside sync.Once
	adoptMu      sync.Mutex
	adoptErrs    map[string]string

	// agentUpdates reports and applies agent CLI updates; nil until
	// SetAgentUpdates. agentHost names this host in its replies.
	agentUpdates *agentupdate.Manager
	agentHost    string
	// agentModels is what each agent's own listing printed on this host
	// (agent_models.go).
	agentModels hostModels

	// hostUpdates keeps serve on the latest release; nil until SetHostUpdates,
	// which means updates are off. hostName names this host in host.version.
	hostUpdates   *selfupdate.Manager
	hostName      string
	hostUpdatesMu sync.RWMutex
	// daemons backs host.daemons, host.logs and host.restart.
	daemons daemonControl

	// inflight counts long calls running over the socket; the host update
	// gate waits for it to reach zero.
	inflight atomic.Int64

	// adm is the admission gate and request accounting; admission() makes it.
	adm     *admission
	admOnce sync.Once

	notifyRec *notify.Recorder
	notifyLog NotifyLog
	notifyMu  sync.RWMutex

	// localModels is the host's local-models reconciler; nil until SetLocalModels.
	localModels atomic.Pointer[LocalModels]
}

// SetMemoryJobs attaches the memory-candidate queue. It stays nil when serve
// could not open the queue; memory.jobs then returns an empty list.
func (s *Server) SetMemoryJobs(q *memoryjob.Queue) {
	s.memoryJobs = q
}

// SetAgentChoice sets the model tiers and the probe that reports whether a
// command is installed on this host.
func (s *Server) SetAgentChoice(agents config.AgentsConfig, installed func(ctx context.Context, command string) bool) {
	s.agents = config.AgentsConfig{
		Smart:     append([]config.PreferredAgent(nil), agents.Smart...),
		Preferred: append([]config.PreferredAgent(nil), agents.Preferred...),
		Update:    agents.Update,
	}
	s.agentInstalled = installed
}

// pickAgent returns the first installed entry of tier, falling back to the
// other tier when it has none.
func (s *Server) pickAgent(ctx context.Context, tier string) (coordinator.Pick, error) {
	var installed []string
	if s.agentInstalled != nil {
		for _, tier := range []string{config.TierSmart, config.TierWorker} {
			for _, e := range s.agents.Tier(tier) {
				name := e.Command()
				if name == "" || slices.Contains(installed, name) {
					continue
				}
				if s.agentInstalled(ctx, name) {
					installed = append(installed, name)
				}
			}
		}
	}
	return coordinator.PickTier(s.agents, tier, installed)
}

// todoStore is the to-do persistence serve needs: the shared Store plus the
// merge of an agent's own task-list snapshot.
type todoStore interface {
	todo.Store
	Mirror(sessionID string, snap []domain.TodoSnapshotItem, deliveredAt time.Time) (domain.TodoList, todo.Change, error)
}

// NotifyLog reads the notification ledger.
type NotifyLog interface {
	NotificationsSince(ctx context.Context, after int64, limit int) ([]domain.Notification, error)
	LastNotificationSeq(ctx context.Context) (int64, error)
}

const (
	notifySweepEvery = 2 * time.Second
	notifyRetention  = 7 * 24 * time.Hour
)

type rememberedPane struct {
	text string
}

func New(ln *Listener, repo domain.SessionRepository, remote domain.RemoteExecutor, create sessionCreator, ctxStore domain.ContextStore, ptyMgr PTYRuntime, version string) *Server {
	if version == "" {
		version = "dev"
	}
	if isNilPTY(ptyMgr) {
		ptyMgr = nil
	}
	s := &Server{
		ln:       ln,
		repo:     repo,
		remote:   remote,
		create:   create,
		ctxStore: ctxStore,
		pty:      ptyMgr,
		version:  version,
		sessMu:   map[string]*sync.Mutex{},
		attaches: map[string]int{},
		hub:      newEventHub(),

		hostStats: hoststats.New(),
	}
	s.target = s
	s.watchSessionList(repo)
	return s
}

func (s *Server) Serve(ctx context.Context) error {
	if s.steer != nil {
		go s.steer.Run(ctx)
	}
	go s.runStateSweep(ctx)
	go func() {
		<-ctx.Done()
		_ = s.ln.Close()
	}()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go s.handleConn(ctx, conn)
	}
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	pid, pidOK := peerPID(conn)
	ctx = withPeerPID(ctx, pid, pidOK)
	r := bufio.NewReader(conn)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			if errorsIsEOF(err) {
				return
			}
			return
		}
		line = bytesTrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if isPTYAttach(line) {
			s.handlePTYAttachConn(ctx, conn, line)
			return
		}
		// Like pty.attach, the event stream takes over the connection instead of
		// answering once.
		if isSessionEvents(line) {
			s.handleSessionEventsConn(ctx, conn, line)
			return
		}
		resp := s.dispatch(ctx, line)
		out, encErr := EncodeResponse(resp)
		if encErr != nil {
			return
		}
		if _, err := conn.Write(out); err != nil {
			return
		}
	}
}

// Inflight is the number of long calls running now.
func (s *Server) Inflight() int {
	return int(s.inflight.Load())
}

// track counts method in Inflight while it runs when it is a long call; the
// returned func ends the count.
func (s *Server) track(method string) func() {
	if !longCall(method) {
		return func() {}
	}
	s.inflight.Add(1)
	return func() { s.inflight.Add(-1) }
}

// decodeAdmit decodes a request line and passes it through admission. It
// returns the request, its context and the func that ends it, or the answer
// to send instead.
func (s *Server) decodeAdmit(ctx context.Context, line []byte) (Request, context.Context, func(), *Response) {
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		return req, ctx, nil, &Response{ID: "", Error: &Error{Code: CodeInvalidParams, Message: err.Error()}}
	}
	ctx, done, refused := s.admit(ctx, req)
	if refused != nil {
		return req, ctx, done, refused
	}
	// The pressure gate answers after admission, so its refusal is counted.
	if gated := s.pressureRefusal(ctx, req); gated != nil {
		done()
		return req, ctx, nil, gated
	}
	return req, ctx, done, nil
}

// dispatchVerify routes the verify methods.
func (s *Server) dispatchVerify(ctx context.Context, req Request) Response {
	if req.Method == "verify.start" {
		return s.handleVerifyStart(ctx, req)
	}
	return s.handleVerifyStatus(ctx, req)
}

func (s *Server) dispatch(ctx context.Context, line []byte) Response {
	req, ctx, done, refused := s.decodeAdmit(ctx, line)
	if refused != nil {
		return *refused
	}
	defer done()
	defer s.track(req.Method)()
	switch req.Method {
	case "ping":
		return Response{ID: req.ID, Result: map[string]any{
			"type":     "pong",
			"version":  s.version,
			"protocol": ProtocolVersion,
		}}
	case "session.list", "session.get", "session.children":
		return s.dispatchSessionReads(ctx, req)
	case "session.read":
		return s.handleRead(ctx, req)
	case "session.log":
		return s.handleSessionLog(ctx, req)
	case "session.replay":
		return s.handleSessionReplay(ctx, req)
	case "session.prompt":
		return s.handlePrompt(ctx, req)
	case "session.wait":
		return s.handleWait(ctx, req)
	case "session.create":
		return s.handleCreate(ctx, req)
	case "session.rename":
		return s.handleRename(ctx, req)
	case "session.move":
		return s.handleMove(ctx, req)
	case "session.pin":
		return s.handlePin(ctx, req)
	case "session.forget":
		return s.handleForget(ctx, req)
	case "session.restart", "session.revive", "session.terminate", "session.land", "session.limits", "session.adopt_scope", "repo.list", "host.stats", "host.version", "host.update", "resources.get", "resources.settings", "resources.settings_set":
		return s.dispatchLifecycle(ctx, req)
	case "host.daemons", "host.logs", "host.restart":
		return s.dispatchHostDaemons(ctx, req)
	case "session.register":
		return s.handleRegister(ctx, req)
	case "session.report_agent_session":
		return s.handleReportAgentSession(ctx, req)
	case "notify.since":
		return s.handleNotifySince(ctx, req)
	case "session.events_since":
		return s.handleEventsSince(ctx, req)
	case "verify.start", "verify.status":
		return s.dispatchVerify(ctx, req)
	case "ci.get", "ci.watch", "ci.local", "ci.status", "ci.gate", "ci.ready":
		return s.dispatchCI(ctx, req)
	case "context.put", "context.get", "context.list", "context.find", "context.pack", "context.stats", "context.verify",
		"context.vote", "context.promote", "context.pin", "context.forget", "context.import":
		return s.dispatchContext(ctx, req)
	case "usage.get", "limits.get":
		return s.dispatchUsage(ctx, req)
	case "feed.status", "feed.batches", "feed.events", "feed.search", "feed.event", "feed.insights", "feed.intel", "feed.sources",
		"feed.source_add", "feed.source_set", "feed.source_remove", "feed.source_test", "feed.source_backfill", "feed.source_purge", "feed.source_dryrun":
		return s.dispatchFeed(ctx, req)
	case "overview.run", "overview.get", "overview.list":
		return s.dispatchOverview(ctx, req)
	case "aws.status", "aws.login_start", "aws.login_status", "aws.log", "aws.login_code", "aws.logout", "aws.setup_script", "aws.mint_spec", "aws.credentials_put":
		return s.dispatchAWS(ctx, req)
	case "agents.status", "agents.update", "agents.install", "agents.move_prefix", "agents.models":
		return s.dispatchAgents(ctx, req)
	case "session.transcript", "session.transcript_item", "session.process_output", "session.file":
		return s.dispatchTranscript(ctx, req)
	case "harness.up", "harness.check", "harness.status", "harness.result", "harness.down", "harness.logs", "harness.verdict", "harness.list",
		"harness.image_status", "harness.image_approve", "harness.debug", "harness.files", "harness.file",
		"harness.evm_txs", "harness.evm_trace", "harness.capture", "harness.db",
		"harness.aws", "harness.aws_plan", "harness.aws_calls", "harness.aws_write":
		return s.dispatchHarness(ctx, req)
	case "gateway.announce", "harness.share", "harness.unshare", "harness.share_get":
		return s.dispatchHarnessShare(ctx, req)
	case "secret.set", "secret.list", "secret.delete", "secret.get",
		"file.put_start", "file.put_chunk", "file.put_finish", "file.list", "file.get", "file.delete":
		return s.dispatchShare(ctx, req)
	case "design.publish":
		return s.handleDesignPublish(ctx, req)
	case "artifact.publish", "artifact.list", "artifact.get", "artifact.share", "artifact.unshare", "artifact.delete",
		"artifact.defaults", "artifact.defaults_set":
		return s.dispatchArtifact(ctx, req)
	case "google.status", "google.client_set", "google.auth_start", "google.logout",
		"google.meet_list", "google.meet_transcript", "google.calendar_list",
		"google.drive_search", "google.drive_read", "google.gmail_search", "google.gmail_thread":
		return s.dispatchGoogle(ctx, req)
	case "local_models.list", "local_models.detect", "local_models.add", "local_models.set", "local_models.remove":
		return s.dispatchLocalModels(ctx, req)
	case "review.reveal", "review.post", "review.refresh", "review.run", "review.debug", "review.coverage",
		"review.fix", "review.push", "review.assess", "review.approve":
		return s.dispatchReview(ctx, req)
	case "handover.write", "handover.point":
		return s.dispatchHandover(ctx, req)
	case "memory.jobs", "memory.done":
		return s.dispatchMemory(ctx, req)
	case "memory.import":
		return s.handleMemoryImport(ctx, req)
	case "memory.recall", "memory.retain", "memory.retain_turns", "memory.reflect", "memory.pages", "memory.forget", "memory.status":
		return s.dispatchSharedMemory(ctx, req)
	case "todo.get", "todo.summary", "todo.add", "todo.update", "todo.move", "todo.remove", "todo.mirror", "todo.ensure_done", "todo.mark_met", "todo.gate", "todo.approve_design", "todo.approve_review", "steer.send":
		return s.handleTodo(ctx, req)
	case "steer.claim", "steer.ack":
		return s.handleSteerClaim(ctx, req)
	case "pty.create", "pty.list", "pty.get", "pty.input", "pty.run", "pty.wait-output", "pty.capture", "pty.resize", "pty.kill", "pty.forget":
		return s.dispatchPTY(ctx, req)
	default:
		return Response{ID: req.ID, Error: &Error{Code: CodeInvalidParams, Message: "unknown method " + req.Method}}
	}
}

func errorsIsEOF(err error) bool {
	return err == io.EOF || strings.Contains(err.Error(), "use of closed network connection")
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

func (s *Server) lockSession(id string) func() {
	s.mu.Lock()
	m, ok := s.sessMu[id]
	if !ok {
		m = &sync.Mutex{}
		s.sessMu[id] = m
	}
	s.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// dispatchContext routes the context.* methods.
func (s *Server) dispatchContext(ctx context.Context, req Request) Response {
	switch req.Method {
	case "context.put":
		return s.handleContextPut(ctx, req)
	case "context.get":
		return s.handleContextGet(ctx, req)
	case "context.list":
		return s.handleContextList(ctx, req)
	case "context.find":
		return s.handleContextFind(ctx, req)
	case "context.pack":
		return s.handleContextPack(ctx, req)
	case "context.stats":
		return s.handleContextStats(ctx, req)
	case "context.vote":
		return s.handleContextVote(ctx, req)
	case "context.promote":
		return s.handleContextPromote(ctx, req)
	case "context.pin":
		return s.handleContextPin(ctx, req)
	case "context.forget":
		return s.handleContextForget(ctx, req)
	case "context.import":
		return s.handleContextImport(ctx, req)
	default:
		return s.handleContextVerify(ctx, req)
	}
}

// dispatchMemory routes the memory.* methods.
func (s *Server) dispatchMemory(ctx context.Context, req Request) Response {
	if req.Method == "memory.done" {
		return s.handleMemoryDone(ctx, req)
	}
	return s.handleMemoryJobs(ctx, req)
}

// dispatchAgents routes the agents.* methods.
func (s *Server) dispatchAgents(ctx context.Context, req Request) Response {
	switch req.Method {
	case "agents.update":
		return s.handleAgentsUpdate(ctx, req)
	case "agents.install":
		return s.handleAgentsInstall(ctx, req)
	case "agents.move_prefix":
		return s.handleAgentsMovePrefix(ctx, req)
	case "agents.models":
		return s.handleAgentsModels(ctx, req)
	default:
		return s.handleAgentsStatus(ctx, req)
	}
}

func errResp(id, code, msg string) Response {
	return Response{ID: id, Error: &Error{Code: code, Message: msg}}
}

// EnableNotifications wires the notification recorder and log. Must be called before Serve.
func (s *Server) EnableNotifications(rec *notify.Recorder, log NotifyLog) {
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()
	s.notifyRec = rec
	s.notifyLog = log
	rec.SetRedact(s.redactNotice)
}

// dispatchHandover routes the handover methods.
func (s *Server) dispatchHandover(ctx context.Context, req Request) Response {
	if req.Method == "handover.point" {
		return s.handleHandoverPoint(ctx, req)
	}
	return s.handleHandoverWrite(ctx, req)
}

// NotifyRecorder returns the recorder if notifications are enabled.
func (s *Server) NotifyRecorder() *notify.Recorder {
	s.notifyMu.RLock()
	defer s.notifyMu.RUnlock()
	return s.notifyRec
}

// HubPublish publishes an event to all subscribers.
func (s *Server) HubPublish(ev SessionEvent) {
	if s.hub != nil {
		s.hub.Publish(ev)
	}
}
