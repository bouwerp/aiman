package main

import (
	"context"
	"fmt"
	"github.com/bouwerp/aiman/internal/cgroup"
	"github.com/bouwerp/aiman/internal/cigate"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/bouwerp/aiman/internal/agenthook"
	"github.com/bouwerp/aiman/internal/agentupdate"
	"github.com/bouwerp/aiman/internal/aimanskill"
	"github.com/bouwerp/aiman/internal/awscli"
	"github.com/bouwerp/aiman/internal/awsconsole"
	"github.com/bouwerp/aiman/internal/awslogin"
	"github.com/bouwerp/aiman/internal/ciwatch"
	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/coordinator"
	"github.com/bouwerp/aiman/internal/debuglog"
	"github.com/bouwerp/aiman/internal/design"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/handoverchild"
	"github.com/bouwerp/aiman/internal/infra/agent"
	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/git"
	"github.com/bouwerp/aiman/internal/infra/jira"
	"github.com/bouwerp/aiman/internal/infra/local"
	"github.com/bouwerp/aiman/internal/infra/skills"
	"github.com/bouwerp/aiman/internal/infra/slack"
	"github.com/bouwerp/aiman/internal/infra/sqlite"
	"github.com/bouwerp/aiman/internal/limits"
	"github.com/bouwerp/aiman/internal/localmodels"
	"github.com/bouwerp/aiman/internal/memoryjob"
	"github.com/bouwerp/aiman/internal/notify"
	"github.com/bouwerp/aiman/internal/ptyruntime"
	"github.com/bouwerp/aiman/internal/review"
	"github.com/bouwerp/aiman/internal/secretstore"
	"github.com/bouwerp/aiman/internal/server"
	"github.com/bouwerp/aiman/internal/todo"
	"github.com/bouwerp/aiman/internal/usage"
	"github.com/bouwerp/aiman/internal/usecase"
	"github.com/bouwerp/aiman/internal/verify"
)

// awsCredentialsWriter writes the device flow's credentials into the host file.
type awsCredentialsWriter struct {
	path, lockPath string
}

func (w awsCredentialsWriter) WriteHostCredentials(profile string, creds *awsdelegation.SessionCredentials) error {
	return awsdelegation.WriteHostCredentials(w.path, w.lockPath, profile, creds)
}

// wireAWSLogin starts the device-flow engine when this host has delegations and
// returns the call that stops it, else nil and the aws.* methods stay unavailable.
func wireAWSLogin(srv *server.Server, delegations []config.ServeAWSDelegation, home string) (func(), *awslogin.Manager) {
	if len(delegations) == 0 {
		return nil, nil
	}
	if home == "" {
		log.Printf("aws sign-in unavailable: no home directory")
		return nil, nil
	}
	credentials := filepath.Join(home, ".aws", "credentials")
	engine := awslogin.New(awslogin.Options{Home: home, Writer: awsCredentialsWriterFor(home)})
	srv.SetAWS(config.ServeAWSConfig{Delegations: delegations}, credentials, engine)
	// The watchers stop first so none reads the engine while it closes and
	// writes a finished row for a login serve is abandoning.
	return func() {
		srv.CloseAWSLogin()
		engine.Close()
	}, engine
}

func awsCredentialsWriterFor(home string) awsCredentialsWriter {
	return awsCredentialsWriter{
		path:     filepath.Join(home, ".aws", "credentials"),
		lockPath: filepath.Join(home, config.DirName, "aws-credentials.lock"),
	}
}

// wireAWSConsole starts the console sign-in engine when a delegation names an
// account and wireAWSLogin has set up the aws.* methods. It returns the call
// that stops it, else nil. Call it after wireAWSLogin and close it after
// that closer, so no watcher reads the engine while it closes.
func wireAWSConsole(ctx context.Context, srv *server.Server, delegations []config.ServeAWSDelegation, home string, cli func() awscli.Info) func() {
	if cli == nil || home == "" || !hasConsoleDelegation(delegations) {
		return nil
	}
	console := awsconsole.New(awsconsole.Options{
		Home:     home,
		AWSPath:  func() string { return cli().Path },
		Writer:   awsCredentialsWriterFor(home),
		OnEvent:  srv.RecordAWSConsoleEvent,
		Replaced: awsConsoleReplaced(filepath.Join(home, ".aws", "credentials")),
	})
	srv.SetAWSConsole(console, cli)
	srv.SetAWSConsoleUserReader(awsConsoleUserReader(cli))
	resumeCtx, cancel := context.WithCancel(ctx)
	go resumeAWSConsole(resumeCtx, console, delegations, cli)
	return func() {
		cancel()
		console.Close()
	}
}

func hasConsoleDelegation(ds []config.ServeAWSDelegation) bool {
	for _, d := range ds {
		if d.AccountID != "" {
			return true
		}
	}
	return false
}

// awsConsoleReplaced reports a host profile that no longer holds what the
// console engine minted: a laptop push wrote it.
func awsConsoleReplaced(credentialsPath string) func(string, time.Time) bool {
	return func(profile string, minted time.Time) bool {
		sections, err := awsdelegation.ReadHostCredentialProfiles(credentialsPath)
		if err != nil {
			return false
		}
		for _, sec := range sections {
			if sec.Name == profile {
				return !sec.HasExpiry || !sec.ExpiresAt.Truncate(time.Second).Equal(minted.Truncate(time.Second))
			}
		}
		return false
	}
}

// resumeAWSConsole waits for the AWS CLI, then resumes the console sessions a
// previous serve left.
func resumeAWSConsole(ctx context.Context, m *awsconsole.Manager, ds []config.ServeAWSDelegation, cli func() awscli.Info) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	deadline := time.After(10 * time.Minute)
	for cli().State != awscli.StateOK {
		select {
		case <-ctx.Done():
			return
		case <-deadline:
			return
		case <-tick.C:
		}
	}
	var out []awsconsole.Delegation
	for _, d := range ds {
		out = append(out, awsconsole.Delegation{
			Profile: d.Profile, AccountID: d.AccountID, RoleName: d.RoleName, Regions: d.Regions,
			SessionPolicy: d.SessionPolicy, ConsoleRegion: d.ConsoleRegion, ConsoleUser: d.ConsoleUser,
		})
	}
	m.Resume(ctx, out)
}

func runServe() error {
	if serveWantsHelp(os.Args[2:]) {
		printServeUsage(os.Stdout)
		return nil
	}
	if err := config.EnsureDir(); err != nil {
		return err
	}
	logPath, err := config.GetServeLogPath()
	if err != nil {
		return err
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("opening serve log: %w", err)
	}
	defer f.Close()
	writers := []io.Writer{os.Stderr, f}
	if w := debuglog.Writer(); w != nil {
		writers = append(writers, w)
	}
	log.SetOutput(io.MultiWriter(writers...))

	cfg, err := config.Load()
	cfgLoaded := err == nil
	if err != nil {
		cfg = &config.Config{}
	}

	dbPath, err := config.GetDBPath()
	if err != nil {
		return err
	}
	db, err := sqlite.NewRepository(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	home, _ := os.UserHomeDir()
	root := config.ServeGitRoot(cfg, home, config.DirExists)
	localExec := local.NewExecutor(root)
	jiraCfg := jira.Config{
		URL:                     cfg.Integrations.Jira.URL,
		Email:                   cfg.Integrations.Jira.Email,
		APIToken:                cfg.Integrations.Jira.APIToken,
		IssueStatuses:           cfg.Integrations.Jira.IssueStatuses,
		AcceptanceCriteriaField: cfg.Integrations.Jira.AcceptanceCriteriaField,
	}
	if _, err := jira.MigrateFromConfig(home, jiraCfg); err != nil {
		log.Printf("jira token migration: %v", err)
	}
	jiraProvider, err := jira.ProviderFromHome(home, jiraCfg)
	if err != nil {
		log.Printf("jira auth file: %v", err)
	}
	gitManager := git.NewManager(&cfg.Git)
	flow := usecase.NewFlowManager(jiraProvider, &cfg.Integrations.Jira, gitManager, localExec, domain.NewGitSlugger(), skills.NewEngine(cfg))
	flow.SetRepoBootstrap(cfg.Repos)
	flow.SetRoles(cfg.Roles)
	flow.SetUpdateGuards(cfg.AgentUpdateGuards())
	flow.SetSessionStore(db)

	dir, err := config.GetDir()
	if err != nil {
		return err
	}
	ln, err := server.Listen(dir)
	if err != nil {
		return err
	}
	defer ln.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	extendServePath()
	ensureAimanSkill(ctx, db)
	ensureAgentHooks(agentHookOptions(cfg))
	store := contextstore.NewFiles(contextstore.Root(dir))
	if ix, err := contextstore.OpenIndex(db.DB(), db.Reader()); err != nil {
		log.Printf("context index unavailable: %v", err)
	} else {
		reindexStart := time.Now()
		updated, removed, err := store.Reindex(ctx)
		if err != nil {
			log.Printf("context index reindex: %v", err)
		} else {
			log.Printf("context index: reindexed %d, removed %d in %s", updated, removed, time.Since(reindexStart).Round(time.Millisecond))
		}
		store.AttachIndex(ix)
	}
	ptyMgr := ptyruntime.NewManager()
	defer ptyMgr.CloseAll()
	srv := server.New(ln, db, localExec, flow, store, ptyMgr, version)
	if err := srv.BackfillNames(ctx); err != nil {
		log.Printf("session name backfill: %v", err)
	}
	flow.SetDoneItems(srv.DoneItems())
	if jobs, err := memoryjob.Open(db.DB(), db.Reader()); err != nil {
		log.Printf("memory jobs unavailable: %v", err)
	} else {
		srv.SetMemoryJobs(jobs)
	}
	todos := todo.NewFiles(filepath.Join(dir, "todos"))
	srv.SetSteerDir(filepath.Join(dir, "steer"))
	srv.SetSteerHooks(cfg.Sessions.SteerHooksOn())
	srv.EnableTodos(todos, db)
	srv.SetSecretStore(secretstore.New(filepath.Join(dir, "secrets")))
	go srv.RunSecretSweep(ctx)
	srv.SetPeerNotes(cfg.Sessions.PeerNotesOn())
	srv.SetHostLoad(cfg.Host.Load)
	srv.SetPressureGate(cfg.Host.Load.PressureGate)
	go srv.RunPressure(ctx)
	srv.SetAgentNice(cfg.Host.Load.AgentNiceOrDefault())
	sd := wireResources(ctx, srv, ptyMgr, cfg.Resources, dir)
	go srv.RunResources(ctx)
	runLaunch := runScopeLauncher(sd, srv.SessionDefaults)
	ciRunner := &cigate.Runner{
		Dir:         filepath.Join(dir, "ci-local"),
		MaxParallel: cfg.Host.Load.CIParallel,
		MayStart:    srv.PressureOpen,
		Launch:      runLaunch,
		TmpDir:      filepath.Join(dir, "tmp"),
	}
	srv.OnPressureOpen(ciRunner.Kick)
	srv.SetCILocal(server.CILocalDeps{
		Runner:   ciRunner,
		Repos:    cfg.Repos,
		ChildPRs: cfg.CoordinatorChildPRs(),
	})
	if closeHarness := wireHarness(ctx, srv, cfg, dir); closeHarness != nil {
		defer closeHarness()
	}
	if closeFeed := wireFeed(ctx, srv, cfg, dir, db); closeFeed != nil {
		defer closeFeed()
	}
	// SIGUSR1 (aiman host dump) and a run at the in-flight cap write a dump
	// here, where the journal cannot drop it.
	go srv.HandleDumpSignals(ctx, filepath.Join(dir, "logs"))
	tracker := usage.NewTracker(db, db, srv.PublishUsage)
	tracker.SetContextWindow(cfg.Usage.ContextWindowTokens)
	tracker.SetTestCommands(cfg.Usage.TestCommands)
	tracker.SetDefaultBudget(cfg.Usage.Budgets.DefaultTokens)
	tracker.SetBudgetHandler(srv.PublishBudget)
	srv.SetUsageDefaultBudget(cfg.Usage.Budgets.DefaultTokens)
	rep := usage.Reporter{
		Store:  db,
		Prices: usage.DefaultPrices().Merge(usagePrices(cfg)),
		Now:    time.Now,
	}
	srv.EnableUsage(ctx, tracker, rep)
	limitsManager := limits.NewManager(limits.DefaultSources(limits.HostEnv()), time.Now)
	defer limitsManager.Close()
	srv.SetLimits(limitsManager)
	awsCLI := wireAWSCLI(ctx, cfg.AWS.Delegations, home)
	closeAWS, awsEngine := wireAWSLogin(srv, cfg.AWS.Delegations, home)
	closeConsole := wireAWSConsole(ctx, srv, cfg.AWS.Delegations, home, awsCLI)
	wireAWSPhoneMint(ctx, srv, cfg.AWS.Delegations, cfg.AWS.PhoneMint, home, awsCLI)
	if closeConsole != nil {
		defer closeConsole() // runs after closeAWS, which stops the watchers first
	}
	if closeAWS != nil {
		defer closeAWS()
	}

	// notifications
	n := cfg.Notifications
	host, _ := os.Hostname()
	publish := func(nt domain.Notification) {
		srv.HubPublish(server.SessionEvent{Type: "notify", ID: nt.SessionID, Kind: string(nt.Kind), Text: nt.Text})
	}
	events := map[domain.NotifyKind]bool{}
	for _, k := range n.EventKinds() {
		events[k] = true
	}
	rec := notify.NewRecorder(db, notify.Settings{Events: events, MinInterval: n.MinIntervalDuration(), Host: host}, publish)
	srv.EnableNotifications(rec, db)
	var sinks []notify.Sink
	if n.Webhook != "" {
		sinks = append(sinks, &notify.WebhookSink{URL: n.Webhook})
	}
	if n.SlackChannel != "" {
		path := slack.TokenPath(dir)
		if _, err := slack.ReadToken(path); err == nil {
			sinks = append(sinks, &notify.SlackSink{Client: &slack.Client{Tokens: slack.Tokens(path)}, Channel: n.SlackChannel})
		} else {
			log.Printf("notify: slack_channel set but no Slack user token; run aiman slack auth")
		}
	}
	if len(sinks) > 0 {
		go notify.NewDispatcher(notify.StoreSource{Store: db}, notify.StoreCursor{Name: "serve", DB: db}, sinks...).Run(ctx, 2*time.Second)
	}

	var localModelsRef *localmodels.Reconciler
	agentUpdates := newAgentUpdates(cfg.Agents.Update, dir, agentUpdateDeps{
		Exec:         pathExec{base: agentupdate.LocalExec{}, home: home},
		HTTP:         agentupdate.HTTPFetcher{},
		EnsureHooks:  func() { ensureAgentHooks(withLocalQwen(agentHookOptions(cfg), localModelsRef, home)) },
		Home:         home,
		Version:      version,
		PressureOpen: srv.PressureOpen,
	})
	agentUpdates.Sessions = srv.LiveAgentSessions
	agentUpdates.BaseCtx = ctx
	wireAgentUpdateNotify(ctx, agentUpdates, srv.NotifyRecorder(), host)
	if notify := agentUpdates.OnApplied; notify != nil {
		// A new agent version can list other models.
		agentUpdates.OnApplied = func(a agentupdate.Applied) {
			srv.ResetAgentModels()
			notify(a)
		}
	}
	// A config that failed to load says nothing about local_models, so
	// nothing is applied or removed. A pushed local_models block is imported
	// once into the host store; remotes[].local_models stays for one release.
	var localModels *localmodels.Reconciler
	if cfgLoaded {
		opts := localmodels.ReconcilerOptions{Home: home}
		server.WireLocalModelsCallbacks(srv, &opts)
		prevChange := opts.OnChange
		opts.OnChange = func(st localmodels.State) {
			if prevChange != nil {
				prevChange(st)
			}
			srv.ResetAgentModels()
			ensureAgentHooks(withLocalQwen(agentHookOptions(cfg), localModels, home))
		}
		localModels = localmodels.NewReconciler(opts)
		localModelsRef = localModels
		if err := localModels.Import(ctx, cfg.LocalModels); err != nil {
			log.Printf("local models: import: %v", err)
		}
		srv.SetLocalModels(localModels)
		agentUpdates.OnApplied = localModelsOnApplied(localModels, agentUpdates.OnApplied)
		go localModels.Run(ctx)
	}
	srv.SetAgentUpdates(agentUpdates, host)
	go agentUpdates.Run(ctx)

	ciDeps := ciwatch.Deps{
		Sessions: db,
		GitHub:   srv.PRCacheGitHub(ciwatch.GHCLI{}),
		Todos:    srv.TodoAccess(),
		Steer: func(id string, author domain.TodoAuthor, text string) {
			srv.Steerer().Enqueue(server.SteerNote{SessionID: id, Author: author, Text: text})
		},
		State:         db,
		TrustedLogins: cfg.CI.TrustedLogins,
	}
	// A nil *Recorder in the interface would not compare equal to nil.
	if rec := srv.NotifyRecorder(); rec != nil {
		ciDeps.Notify = rec
	}
	ciWatcher := ciwatch.New(ciDeps)
	srv.SetCIWatcher(ciWatcher)
	go ciWatcher.Run(ctx)

	scanner := agent.NewScanner(localExec)
	srv.SetAgentChoice(cfg.Agents, scanner.Installed)
	srv.SetRepoLister(gitManager)
	srv.SetRestartDeps(server.RestartDeps{Config: cfg, Engine: flow.SkillEngine, Ignorer: gitManager})
	if home != "" {
		// Revive on first use (attach, prompt, session.revive), never in bulk at start.
		srv.SetReviveDeps(server.ReviveDeps{AimanDir: filepath.Join(home, config.DirName)})
	}
	srv.SetConsultDir(filepath.Join(dir, "consults"))
	srv.SetInboxRoot(filepath.Join(dir, "inbox"))
	srv.SetOverviewDir(filepath.Join(dir, "overviews"))
	srv.SetOverviewTimeout(cfg.Overview.RunTimeout())
	srv.CleanStaleOverviews(ctx)
	// Deferred after ptyMgr.CloseAll, so it runs first: the run records its
	// end while the terminal runtime still answers.
	defer srv.CloseOverview()
	if g := srv.CILandGate(); g != nil {
		srv.SetLandGate(g)
	}
	srv.SetLandDir(filepath.Join(dir, "land"))
	srv.SetReviewGitHub(&review.GHCLI{Run: review.ExecRun, RunInput: review.ExecRunInput})
	srv.SetReviewWorktrees(gitManager)
	srv.SetReviewDir(filepath.Join(dir, "pr-reviews"))
	srv.SetReviewRunner(review.Runner{Docker: review.DockerExec, UID: os.Getuid(), GID: os.Getgid()})
	srv.SetReviewConfig(cfg.Review, cfg.Repos)
	verifyDeps := srv.VerifyDeps(verify.NewStore(filepath.Join(dir, "reviews")), func(command string) bool {
		return scanner.Installed(ctx, command)
	})
	// Only a passing review with evidence ticks Done-when met.
	verifyDeps.Done = srv.DoneItems()
	verifyDeps.Launch = runLaunch
	verifyDeps.TmpDir = filepath.Join(dir, "tmp")
	verifier := verify.NewManager(
		verify.Config{Agents: cfg.ReviewerCandidates(), BeforePR: cfg.Verify.BeforePR, Timeout: cfg.Verify.Timeout, TestCommand: cfg.Verify.TestCommand, Reproduce: cfg.Verify.Reproduce},
		verifyDeps,
	)
	srv.SetVerifier(verifier)
	verifier.Resume(ctx)
	defer verifier.Close()

	var handovers *handoverchild.Manager
	if cfg.Handover.ChildEnabled() {
		handoverDeps := srv.HandoverDeps(handoverchild.NewStore(filepath.Join(dir, "handover-runs")), func(command string) bool {
			return scanner.Installed(ctx, command)
		})
		handoverDeps.Candidates = cfg.HandoverCandidates
		handoverDeps.BaseDir = filepath.Join(dir, "handovers")
		handoverDeps.Timeout = cfg.Handover.ChildTimeout()
		handovers = handoverchild.NewManager(handoverDeps)
		// Resume first so a run left active by the last serve absorbs new
		// triggers instead of starting a second child.
		handovers.Resume(ctx)
		srv.SetHandovers(handovers)
		defer handovers.Close()
	}

	hostUpdates := newHostUpdates(cfg.Host.Update, dir, version, hostUpdateDeps{
		Busy: []func() int{hostLongCalls(srv.Inflight, agentUpdates), awsEngine.Pending, handovers.Starting, srv.OverviewStarting, agentUpdates.Updating},
	})
	startHostUpdates(ctx, srv, hostUpdates, host)
	srv.SetDaemonControl(newHostDaemons(hostUpdates, version, home))

	srv.SetDesignPublisher(&design.Publisher{Cfg: cfg.Design, Home: home, Run: design.ExecRun})
	artifacts, err := config.HostArtifacts(home, cfg.Artifacts)
	if err != nil {
		log.Printf("artifacts: %v", err)
	}
	if pub, why := newServeArtifactPublisher(artifacts, dir, home, db.DB(), srv.ArtifactCanWrite); pub != nil {
		srv.SetArtifactPublisher(pub)
	} else if artifacts.Configured() {
		log.Printf("artifacts: publishing off: %s", why)
	}
	wireArtifactDefaults(srv, home)
	// Serve is the host's only Google caller: it holds the client and login
	// under ~/.aiman and runs the consent listener on google.ListenAddr.
	srv.SetGoogle(server.GoogleOptions{Home: home})
	transcripts := server.NewTranscriptSource(home)
	srv.SetTranscripts(transcripts)
	wireMemory(ctx, srv, cfg.Memory, home, db.DB(), server.NewMemoryTurns(transcripts))

	childTracker := &coordinator.Tracker{
		Todos:    srv.TodoAccess(),
		Sessions: func() ([]domain.Session, error) { return db.List(ctx) },
		PR:       coordinator.GHPR,
		Passed: func(childID string) bool {
			r, ok := verifier.LatestFor(childID)
			return ok && r.Passed()
		},
		// verify.before_pr does not gate child completion until nl-10.
		BeforePR: func(string) bool { return false },
		// coordinator.child_prs false lands children with aiman land.
		ChildPRs:    func(domain.Session) bool { return cfg.CoordinatorChildPRs() },
		LandedLocal: srv.LandedLocal,
		Report:      coordinator.ExecReport(localExec),
		Steer: func(id, text string) {
			srv.Steerer().Enqueue(server.SteerNote{SessionID: id, Author: domain.AuthorAiman, Text: text})
		},
		Ledger:         srv.AppendLedger,
		Retire:         srv.RetireConsult,
		Finish:         landedChildFinisher(cfg, srv),
		KeepReport:     srv.KeepConsultReport,
		Alive:          srv.ConsultAlive,
		ConsultTimeout: cfg.Handover.ChildTimeout(),
		// A review session's consults get review.consult_timeout instead.
		ConsultTimeoutFor: coordinator.ConsultTimeouts(cfg.Review.ConsultTimeoutOrDefault(), cfg.Handover.ChildTimeout()),
		FixTimeout:        cfg.Review.FixTimeoutOrDefault(),

		Care: func() coordinator.CareConfig { return childCareConfig(cfg) },
		Probe: srv.ChildProbe(server.ChildCareDeps{
			Report: coordinator.ExecReport(localExec),
			PR:     coordinator.GHPR,
		}),
		Sample:     srv.ChildSample,
		OnVerdicts: srv.SetChildVerdicts,
		LastSent:   srv.ChildLastSent,
	}
	if rec := srv.NotifyRecorder(); rec != nil {
		childTracker.Notify = rec
	}
	go childTracker.Run(ctx, coordinator.TrackInterval)
	go childTracker.RunChildCare(ctx, coordinator.ChildInterval)

	log.Printf("aiman serve listening on %s", filepath.Join(dir, "aiman.sock"))
	return srv.Serve(ctx)
}

func ensureAimanSkill(ctx context.Context, db domain.SessionRepository) {
	home, err := os.UserHomeDir()
	if err != nil {
		log.Printf("aiman skill: home: %v", err)
		return
	}
	var roots []string
	if db != nil {
		sessions, err := db.List(ctx)
		if err != nil {
			log.Printf("aiman skill: list sessions: %v", err)
		} else {
			roots = skillRoots(sessions)
		}
	}
	results, err := aimanskill.EnsureOnHost(home, roots)
	if err != nil {
		log.Printf("aiman skill: %v", err)
	}
	log.Printf("aiman skill: %s", aimanskill.Summarize(results))
}

// skillRoots are the session directories the bundled skill is copied into. A
// review's worktree and a fixer's fix tree are untrusted PR checkouts and get
// no copy; their agents run in the scratch working directory. A copy in a fix
// tree would also dirty it, which review.push refuses.
func skillRoots(sessions []domain.Session) []string {
	var roots []string
	for _, s := range sessions {
		if s.ReviewPR == "" && s.FixPR == "" {
			roots = append(roots, s.WorktreePath)
		}
		roots = append(roots, s.WorkingDirectory)
	}
	return roots
}

// agentHookOptions is what serve's config asks of the agent hooks.
// The CI gate hook goes in when children land locally or any repo has a
// local gate list.
func agentHookOptions(cfg *config.Config) agenthook.Options {
	return agenthook.Options{
		BeforePR:    cfg.Verify.BeforePR,
		CIGate:      !cfg.CoordinatorChildPRs() || anyRepoCILocal(cfg.Repos),
		SteerHooks:  cfg.Sessions.SteerHooksOn(),
		MemoryHooks: cfg.Memory.EnabledOrDefault(),
		UpdateMode:  cfg.Agents.Update.Mode,
	}
}

// withLocalQwen adds the last local_models result and its ledger to opts. A
// missing result (config load error, first apply not done) leaves Qwen's
// model entries alone.
func withLocalQwen(opts agenthook.Options, h localModelsQwen, home string) agenthook.Options {
	if h == nil {
		return opts
	}
	res, ok := h.LastResult()
	if !ok {
		return opts
	}
	ledger, err := localmodels.LoadLedger(home)
	if err != nil {
		log.Printf("aiman hooks: local models ledger: %v", err)
		return opts
	}
	opts.QwenModels, opts.QwenLedger = res.Qwen, ledger
	return opts
}

func anyRepoCILocal(repos map[string]config.RepoBootstrap) bool {
	for _, r := range repos {
		if len(r.CI.Local) > 0 {
			return true
		}
	}
	return false
}

func ensureAgentHooks(opts agenthook.Options) {
	home, err := os.UserHomeDir()
	if err != nil {
		log.Printf("aiman hooks: home: %v", err)
		return
	}
	results, err := agenthook.EnsureOnHostWith(home, opts)
	if err != nil {
		log.Printf("aiman hooks: %v", err)
	}
	log.Printf("aiman hooks: %s", agenthook.Summarize(results))
	// Codex app-server can take seconds to start; serve does not wait for it.
	go trustCodexHooks(home)
}

// trustCodexHooks marks aiman's Codex hooks trusted. A failure only costs the
// user Codex's review prompt, so it is logged.
func trustCodexHooks(home string) {
	keys, err := agenthook.TrustCodexHooks(context.Background(), home, agentPATH(home))
	if err != nil {
		log.Printf("aiman hooks: codex trust: %v", err)
		return
	}
	if len(keys) > 0 {
		log.Printf("aiman hooks: codex trusted %d aiman hooks", len(keys))
	}
}

func serveWantsHelp(args []string) bool {
	for _, a := range args {
		if a == "-h" || a == "--help" {
			return true
		}
	}
	return false
}

// usagePrices turns configured USD-per-million rows into confirmed prices.
// An empty table leaves the built-in defaults in place.
func usagePrices(cfg *config.Config) usage.PriceTable {
	if cfg == nil || len(cfg.Usage.Prices) == 0 {
		return nil
	}
	out := make(usage.PriceTable, len(cfg.Usage.Prices))
	for id, p := range cfg.Usage.Prices {
		out[id] = usage.Price{
			Input:        p.Input,
			Output:       p.Output,
			CacheRead:    p.CacheRead,
			CacheWrite5m: p.CacheWrite5m,
			CacheWrite1h: p.CacheWrite1h,
			Confirmed:    true,
		}
	}
	return out
}

func printServeUsage(w io.Writer) {
	fmt.Fprint(w, `aiman serve — agent API on THIS host

In-pane agents talk to this process over ~/.aiman/aiman.sock
(aiman session …, aiman context …, and the skill). One instance per host.

Do not run this on your laptop to enable remotes. Start it from the TUI:

  m  →  Agent API  →  select the remote  →  i  install/enable
  s restart   c reload   u update   ctrl+k stop   r probe

Foreground on the remote (debugging):
  aiman serve

systemd --user (installed by the TUI):
  systemctl --user status aiman-serve

On start it installs or updates the bundled agent skill under $HOME
and in each known session worktree, and registers native-session hooks
in each installed agent's config (Claude, Grok, Cursor, Codex, Copilot,
agy, Kilo Code, Pi, Muse Code). Deep Code has no hook API: the same
start installs ~/.aiman/hooks/deepcode-launch.sh, which watches
~/.deepcode/projects/<code>/sessions-index.json via
aiman session deepcode-watch. Resume is deepcode --resume <uuid>.
Model and effort are DEEPCODE_MODEL and DEEPCODE_REASONING_EFFORT.
Permissions stay the user's defaultMode. Ageni is not hooked.
usage.get reports token totals from Claude and Codex transcripts.
limits.get reports what each provider's allowance or balance has left.
It watches the PR of each session with watch_pr on (the default for
autonomous sessions) and steers failed checks and review comments.
verify.start runs a hidden reviewer from a different agent on a snapshot
of a session's tree; REQUIRED findings become that session's to-dos.
`)
}

// runScopeLauncher puts each CI run and verify test command in a transient
// scope of its own under the sessions slice with the session defaults, read
// at each launch so a settings save reaches the next run. Without session
// scopes (no user systemd, or resources off) it is nil and the commands run
// plainly.
func runScopeLauncher(sd *cgroup.Systemd, limits func() cgroup.Limits) cigate.Launcher {
	if sd == nil {
		return nil
	}
	return func(unit string, cmd *exec.Cmd) {
		cigate.SystemdLauncher(cgroup.SessionsSlice, limits().Properties())(unit, cmd)
	}
}

// landedChildFinisher terminates a child once the tracker marks its item done,
// unless coordinator.keep_landed_children is set.
// childCareConfig is coordinator.child_care with its defaults applied.
func childCareConfig(cfg *config.Config) coordinator.CareConfig {
	var cc config.ChildCareConfig
	if cfg != nil {
		cc = cfg.Coordinator.ChildCare
	}
	v := cc.Resolve()
	return coordinator.CareConfig{
		Auto:          v.Auto,
		BlockedAfter:  v.BlockedAfter,
		StalledAfter:  v.StalledAfter,
		SilentAfter:   v.SilentAfter,
		FinishedAfter: v.FinishedAfter,
	}
}

func landedChildFinisher(cfg *config.Config, srv *server.Server) func(context.Context, domain.Session) error {
	if cfg != nil && cfg.Coordinator.KeepLandedChildren {
		return nil
	}
	return func(ctx context.Context, child domain.Session) error {
		return srv.TerminateLanded(ctx, child.ID)
	}
}
