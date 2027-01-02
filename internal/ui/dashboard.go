package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/list"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/bouwerp/aiman/internal/coordinator"
	"github.com/bouwerp/aiman/internal/debuglog"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/agent"
	"github.com/bouwerp/aiman/internal/infra/ai"
	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/git"
	"github.com/bouwerp/aiman/internal/infra/jira"
	"github.com/bouwerp/aiman/internal/infra/mutagen"
	"github.com/bouwerp/aiman/internal/infra/remotesvc"
	"github.com/bouwerp/aiman/internal/infra/ssh"
	"github.com/bouwerp/aiman/internal/pane"
	"github.com/bouwerp/aiman/internal/shellx"
	"github.com/bouwerp/aiman/internal/usecase"
	"github.com/charmbracelet/x/ansi"
	"github.com/google/uuid"
)

var (
	docStyle     = lipgloss.NewStyle().Margin(1, 2)
	statusStyle  = lipgloss.NewStyle().PaddingLeft(2).Italic(true).Foreground(lipgloss.Color("#7D7D7D"))
	successStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#00FF00"))
	failStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("#FF0000"))
	titleStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("62")).Bold(true).Underline(true)
	activeStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("205")).Bold(true)
)

// copyStringToSystemClipboard writes text to the OS clipboard when a native helper exists.
func copyStringToSystemClipboard(s string) error {
	switch runtime.GOOS {
	case "darwin":
		cmd := exec.Command("pbcopy")
		cmd.Stdin = strings.NewReader(s)
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("pbcopy: %w", err)
		}
		return nil
	case "linux":
		if path, err := exec.LookPath("wl-copy"); err == nil {
			cmd := exec.Command(path)
			cmd.Stdin = strings.NewReader(s)
			return cmd.Run()
		}
		if path, err := exec.LookPath("xclip"); err == nil {
			cmd := exec.Command(path, "-selection", "clipboard")
			cmd.Stdin = strings.NewReader(s)
			return cmd.Run()
		}
		return fmt.Errorf("install wl-copy or xclip for clipboard support on Linux")
	default:
		return fmt.Errorf("clipboard copy not implemented on %s", runtime.GOOS)
	}
}

// normalizeMultiline trims trailing spaces per line and leading/trailing blank lines.
func normalizeMultiline(s string) string {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// yankSessionOutputToClipboard copies visible or full preview buffer to the OS clipboard.
// Mouse selection in alternate-screen TUIs often does not reach the system clipboard; use y / Y instead.
func (m *Model) yankSessionOutputToClipboard(fullBuffer bool) bool {
	if _, ok := m.selectedSessionItem(); !ok {
		return false
	}
	var raw string
	if fullBuffer {
		raw = m.paneOutput
	} else {
		raw = m.viewport.View()
	}
	text := normalizeMultiline(ansi.Strip(raw))
	if text == "" {
		m.lastError = "Nothing to copy from this session view yet."
		m.state = viewStateVSCodeError
		return true
	}
	if err := copyStringToSystemClipboard(text); err != nil {
		m.lastError = fmt.Sprintf("Could not copy to clipboard: %v", err)
		m.state = viewStateVSCodeError
		return true
	}
	m.log("Copied session output to clipboard (%d chars)", len(text))
	return true
}

type viewState int

const (
	viewStateMain viewState = iota
	viewStateMenu
	viewStateRemotes
	viewStateSetup
	viewStateGitSetup
	viewStateGeneralSettings
	viewStateAISettings
	viewStateSnapshotBrowser
	viewStateScheduledPrompts
	viewStateArchiveSession // sentinel: archive selected session from menu
	viewStatePicker
	viewStateVSCodeError
	viewStateIssuePicker
	viewStateBranchInput
	viewStateRepoPicker
	viewStateDirPicker
	viewStateAgentPicker
	viewStateSummary
	viewStateLoading
	viewStateTerminateConfirm
	viewStateFinishedGuessConfirm
	viewStateWorktreeExists
	viewStateBranchPicker
	viewStatePRPicker
	viewStateModePicker
	viewStateRestartAgentPicker
	viewStateRestartConfirm
	viewStateSnapshotPreview
	viewStateArchivePreview
	viewStateArchiveProgress
	viewStateChangeDirPicker
	viewStateChangeDirConfirm
	viewStateProvisioningRemotePicker
	viewStateProvisioningProgress
	viewStateAuthRemotePicker
	viewStateAuthWizard
	viewStateTunnelManager
	viewStateTunnelAdd
	viewStateSecretsSetup    // manage global secrets
	viewStateAWSCredentials  // manage AWS credential status and renewal
	viewStateError           // generic error dialog (press any key to dismiss)
	viewStateRunTargetPicker // pick which configured remote a new session runs on
	viewStateQuitConfirm     // confirm before exiting
	viewStateAutonomousTriggerPicker
	viewStateAutonomousLabelsInput
	viewStateAutonomousReuseWorkspacePicker
	viewStateAutonomousConcurrencyInput
	viewStateTriggerDetails
	viewStateRenameSession
	viewStateAgentAPI // install/monitor/restart aiman serve on remotes
	viewStateRenameGroup
	viewStateAssignGroup
	viewStateNewGroup
	viewStateAgentDefaults
	viewStateAgentPreferred
	viewStateContextStats
	viewStateUsage
	viewStateReviveRemotePicker // pick which remote to scan for abandoned worktrees
	viewStateReviveList         // list of abandoned worktrees found, with candidate agent(s)
	viewStateReviveAgentPick    // short pick-list when a worktree has 2+ agent candidates
	viewStateLocalModels        // "Local models on <host>": host-owned local endpoints
	viewStateAgentUpdates       // "Agents on <host>": versions and updates of agent CLIs
	viewStateOverview           // the newest overview of one host's sessions
	viewStateSelfUpdate         // update this laptop's aiman and restart
	viewStateGatewayPair        // pairing QR for the phone gateway on a remote
	viewStateFeed               // the Feed page (F): events, topics, daily, sources
	viewStateFeedSettings       // Admin Menu → Feed
	viewStateArtifactDefaults   // Admin Menu → Artifacts: default sharing of new artifacts per remote
	viewStateShare              // `>` on a session: send a secret or file, list the inbox
	viewStateMemory             // "Notes on <host>": note counts, search and forget through serve
	viewStateResources          // "Resources on <host>": session memory limits through serve
)

type mainTab int

const (
	tabSessions mainTab = iota
	tabDaemons
)

type menuItem struct {
	title, desc string
	action      viewState
}

func (i menuItem) Title() string       { return i.title }
func (i menuItem) Description() string { return i.desc }
func (i menuItem) FilterValue() string { return i.title }

type daemonItem struct {
	daemon domain.Daemon
}

func daemonKindLabel(kind string) string {
	switch kind {
	case string(remotesvc.KindServe):
		return "agent API"
	case string(remotesvc.KindGateway):
		return "phone gateway"
	case string(remotesvc.KindFeed):
		return "event feed"
	case "":
		return "trigger"
	default:
		return kind
	}
}

func (i daemonItem) Title() string {
	return daemonKindLabel(i.daemon.Kind) + "  ·  " + i.daemon.RemoteHost
}

func (i daemonItem) Description() string {
	extra := string(i.daemon.Status)
	if i.daemon.Version != "" && i.daemon.Version != "missing" {
		extra += "  " + i.daemon.Version
	}
	if i.daemon.Kind == string(remotesvc.KindServe) {
		if i.daemon.SocketOK {
			extra += "  socket"
		} else if i.daemon.Status == domain.DaemonStatusRunning {
			extra += "  no-socket"
		}
		if i.daemon.Status != domain.DaemonStatusRunning {
			switch i.daemon.Driver {
			case "systemd", "nohup":
				extra += "  press s to restart"
			default:
				extra += "  press i to install"
			}
		}
	}
	if i.daemon.Driver != "" && i.daemon.Driver != "none" {
		extra += "  " + i.daemon.Driver
	}
	return extra
}

func (i daemonItem) FilterValue() string {
	return i.daemon.RemoteHost + " " + i.daemon.Kind + " " + daemonKindLabel(i.daemon.Kind)
}

type item struct {
	session     domain.Session
	needsInput  bool
	activity    string
	remoteName  string // short name of the remote for display
	syncStale   bool   // mutagen sync is missing/unhealthy/pointing at wrong host
	header      bool   // group header row, not a session
	pinned      bool   // on a header: the Pinned section, not a group
	groupN      int    // session count, set on headers
	treeLast    bool   // last among siblings; draws └─ instead of ├─
	treeDepth   int    // 0 for a group root, 1+ under a parent session
	hasChildren bool
	childN      int  // descendants under this session, at every depth
	collapsed   bool // header or parent session: children are hidden
	todoDone    int
	todoTotal   int
	hasTodos    bool
	escalated   bool                // CI failure that needs the user; the row glyph treats it like waiting
	care        coordinator.Verdict // child-care verdict; childCareBadge draws it
}

func (i item) Title() string {
	return i.plainTitle()
}

func (i item) Description() string {
	if i.header {
		return ""
	}
	agentLabel := i.session.AgentName
	if i.session.AgentModel != "" {
		agentLabel = fmt.Sprintf("%s (%s)", agentLabel, i.session.AgentModel)
	}
	agentPart := ""
	if agentLabel != "" {
		agentPart = " | Agent: " + agentLabel
	}
	if i.session.Branch != "" {
		agentPart = " | Branch: " + i.session.Branch + agentPart
	}
	// A legacy tmux row cannot be attached, revived or stopped by aiman, so it
	// says so and names the way out.
	if i.session.IsLegacyTmux() {
		agentPart = legacyTmuxBadge + agentPart
	}
	repo := i.session.RepoName
	if i.session.HasMembers() {
		// A workspace lists its members; a plain session with attached
		// repositories its own first, then each member.
		repo = strings.Join(i.session.Repos(), ", ")
	}
	createdPart := ""
	if !i.session.CreatedAt.IsZero() {
		createdPart = " | Created: " + i.session.CreatedAt.Format("2006-01-02 15:04")
	}
	if i.activity == "creating" {
		return fmt.Sprintf("Repo: %s | Host: %s%s | State: creating in background…%s", repo, i.session.RemoteHost, agentPart, createdPart)
	}
	if i.activity == "create-failed" {
		return fmt.Sprintf("Repo: %s | Host: %s%s | State: creation failed%s", repo, i.session.RemoteHost, agentPart, createdPart)
	}
	if i.activity == "terminating" {
		return fmt.Sprintf("Repo: %s | Host: %s%s | State: terminating in background…%s", repo, i.session.RemoteHost, agentPart, createdPart)
	}
	if i.needsInput {
		return fmt.Sprintf("Repo: %s | Host: %s%s | State: input%s", repo, i.session.RemoteHost, agentPart, createdPart)
	}
	if i.activity == "stale" {
		return fmt.Sprintf("Repo: %s | Host: %s%s | State: thinking (no progress >5m — may be stuck)%s", repo, i.session.RemoteHost, agentPart, createdPart)
	}
	if i.activity == "exited" {
		return fmt.Sprintf("Repo: %s | Host: %s%s | State: agent exited — press s to resume%s", repo, i.session.RemoteHost, agentPart, createdPart)
	}
	if i.session.Mode == domain.SessionModeAutonomous && i.session.Status == domain.SessionStatusInactive {
		return fmt.Sprintf("Trigger Rule: %s | Repo: %s | Host: %s | Poll: %ds%s", i.session.TriggerSource, repo, i.session.RemoteHost, i.session.AutonomousConfig.PollFrequencySecs, createdPart)
	}
	if i.activity != "" {
		return fmt.Sprintf("Repo: %s | Host: %s%s | State: %s%s", repo, i.session.RemoteHost, agentPart, i.activity, createdPart)
	}
	return fmt.Sprintf("Repo: %s | Host: %s%s%s", repo, i.session.RemoteHost, agentPart, createdPart)
}

func (i item) FilterValue() string {
	return i.session.Name + " " + i.session.Group + " " + i.session.IssueKey + " " + i.session.TerminalName + " " + i.session.RepoName + " " + workspaceRepoLabel(i.session) + " " + i.remoteName
}

type tunnelItem struct {
	tunnel  domain.Tunnel
	running bool
}

func (i tunnelItem) Title() string {
	state := failStyle.Render("stopped")
	if i.running {
		state = successStyle.Render("running")
	}
	return fmt.Sprintf("localhost:%d -> remote:%d  (%s)", i.tunnel.LocalPort, i.tunnel.RemotePort, state)
}

func (i tunnelItem) Description() string {
	return "SSH local forward"
}

func (i tunnelItem) FilterValue() string {
	return fmt.Sprintf("%d %d", i.tunnel.LocalPort, i.tunnel.RemotePort)
}

type Model struct {
	version          string
	cfg              *config.Config
	db               domain.SessionRepository
	Program          *tea.Program
	state            viewState
	list             list.Model
	daemonList       list.Model
	daemons          map[string]domain.Daemon       // Keyed by domain.DaemonKey(host, kind)
	agentAPICursor   int                            // selected remote on the Agent API settings page
	agentAPIProbing  map[string]bool                // host → probe SSH call in flight
	localModels      *localModelsView               // "Local models on <host>" page state
	share            *shareView                     // share menu of the selected session
	artifactDefaults *artifactDefaultsView          // "Artifact sharing on <host>" page state
	memPage          *memoryPageView                // "Notes on <host>" page state
	resPage          *resourcesPageView             // "Resources on <host>" page state
	agentUpdates     *agentUpdatesView              // "Agents on <host>" page state
	overview         *overviewView                  // Overview page state
	overviewStatus   map[string]*overviewHostStatus // host → newest overview run, for the header banner
	feed             map[string]*feedHostState      // host → feed status
	feedIntel        map[string]*feedSessionIntel   // session id → panel insights and intel count
	feedCursor       int                            // selected insight in the panel
	feedPage         *feedPageView                  // Feed page state
	feedSettings     *feedSettingsView              // Feed settings page state
	gatewayPair      *gatewayPairView               // phone pairing page state
	currentTab       mainTab
	menu             list.Model
	remotes          RemotesModel
	setup            SetupModel
	gitSetup         GitSetupModel
	generalSetup     GeneralSetupModel
	agentDefaults    AgentDefaultsModel
	agentPreferred   AgentPreferredModel
	// agentModelLister lists agent models on a remote for the preferred
	// agents page; nil uses SSH through the shared model cache.
	agentModelLister     func(config.Remote) modelLister
	contextStats         ContextStatsModel
	usageView            UsageViewModel
	aiSetup              AISetupModel
	secretsSetup         SecretsSetupModel
	awsCredentials       AWSCredentialsModel
	snapshotBrowser      SnapshotBrowserModel
	scheduledPrompts     ScheduledPromptsModel
	revive               ReviveWorktreeModel
	revivePickCandidates []string // set when a revive-list selection has 2+ agent candidates, for viewStateReviveAgentPick
	picker               RepoPickerModel
	issuePicker          IssuePickerModel
	branchInput          BranchInputModel
	genericInput         TextInputModel
	branchPicker         BranchPickerModel
	prPicker             PRPickerModel
	reviewMode           bool // new-session wizard is reviewing a PR
	dirPicker            DirPickerModel
	// dirPickerFromSummary marks the directory picker as opened from the
	// new-session summary, so a pick or esc returns there. It holds until
	// the user leaves the summary (create or esc).
	dirPickerFromSummary bool
	agentPicker          AgentPickerModel
	summary              SummaryModel
	doctorResults        []usecase.CheckResult
	width, height        int
	viewport             viewport.Model
	paneOutput           string
	// previewCols is the widest line in the current preview. Remote sessions are
	// routinely wider than the panel, so this drives the pan hint.
	previewCols int
	// previewFollowing keeps the preview on the latest row. A deliberate
	// scroll up clears it so later captures stay put. List keys and a
	// height change do not: the viewport's pager shares k/up/b/u with the
	// dashboard, and shrinking the window leaves the offset short of the
	// tail, so the next capture sticks on the old rows.
	previewFollowing bool
	// Live session-activity streams, one per remote hosting a PTY session, and
	// the latest each has said (see session_events.go).
	streams   map[string]*sessionStream
	eventSeen map[string]sessionEventState
	// To-do lists fetched from serve. todos holds list snapshots and steer
	// status. todoSummaries holds progress for every session.
	// todoUnsupported is keyed by the resolved remote host, not a blank
	// session host. todoPendingRev is a todo_changed rev skipped because a
	// get for that session was already in flight. promptSent is when a steer
	// note was sent, compared with Steer.LastDeliveredAt.
	todoClient    todoClient
	todos         map[string]todoSnapshot
	todoSummaries map[string]todoSummary
	todoInFlight  map[string]bool
	// hostBudget caps this TUI's calls per remote (usecase.HostBudget).
	hostBudget *usecase.HostBudget
	// summaryInFlight guards todo.summary per session, or per host for a
	// whole-host sweep ("host:<host>").
	summaryInFlight map[string]bool
	// pendingFetch holds event fetches that found no slot.
	pendingFetch map[pendingKey]bool
	// transcripts is the transcript preview state per session ID
	// (transcript_pane.go); transcriptGen numbers its fetches, and
	// transcriptFocused is set while ctrl+g has focused the transcript.
	transcripts       map[string]*transcriptPane
	transcriptGen     int
	transcriptFocused bool
	// transcriptZoom is `z`: the transcript takes the whole screen.
	transcriptZoom bool
	// zoom is the full screen's composer, dialog keys and focus.
	zoom zoomState
	// gitInFlight guards git status per session (previewKey).
	gitInFlight     map[string]bool
	todoPendingRev  map[string]int64
	todoUnsupported map[string]bool
	promptSent      map[string]time.Time
	// PR watch state from ci.get and ci.watch. ciUnsupported is keyed by the
	// resolved remote host, like todoUnsupported.
	ciClient ciClient
	// handoverDial reaches serve for the forget handover at teardown.
	handoverDial  func(config.Remote) usecase.TerminalExecutor
	ciStatus      map[string]usecase.CIStatus
	ciInFlight    map[string]bool
	ciToggling    map[string]bool // a ci.watch is pending; w waits for it
	ciUnsupported map[string]bool
	// focus selects who receives keys on the sessions tab: the list, the
	// reply line, or the to-do list.
	focus       a1Focus
	promptInput textinput.Model
	showKeys    bool
	// promptFor is the session the reply field belongs to. enter sends to
	// this id, not to whichever row is selected at that moment.
	promptFor string
	// promptBuf holds unsent reply text for sessions other than promptFor.
	promptBuf map[string]string
	// promptDraft is the text of a reply still waiting on steer.send.
	// While a session has an entry the prompt line says sending….
	promptDraft map[string]string
	// focusedSessionID is the session whose to-do list has the keys.
	// todoCursor indexes that cached list. todoEdit is set while a row is
	// being added or renamed. An empty edit id means add.
	focusedSessionID string
	todoCursor       int
	// todoExpanded is per session and survives list refreshes; leaving
	// focus keeps it, so the list stays as the user left it. detailRoom is
	// the rows fitSessionColumn offers the detail block; todoRowBudget is
	// what is left for the list after the header lines. Both are 0 outside
	// a layout pass, which means the collapsed cap.
	todoExpanded  map[string]bool
	detailRoom    int
	todoRowBudget int
	todoEdit      *todoEditState
	todoInput     textinput.Model
	// Auto-fitting the previewed session to the panel (see preview_fit.go).
	fitApplied    map[string]string    // session ID -> size known to be in place
	fitBackoff    map[string]time.Time // session ID -> do not retry before
	fitPending    *previewFit
	fitArmed      bool
	fitGen        int
	activeSession string
	lastError     string
	loadingMsg    string
	sessionCfg    domain.SessionConfig
	loadingNext   viewState
	initialLoad   bool
	// discoveryPending is true between the dashboard opening on database
	// contents and the first remote scan landing, so the list can be shown
	// immediately while making clear it is not yet confirmed against the remote.
	discoveryPending       bool
	terminatePrecheckError string
	// terminateKeepChildren is the confirm dialog's opt-out from tearing down
	// the session's descendants. Reset each time the dialog opens, so the
	// default is always that children go with their parent.
	terminateKeepChildren bool

	// childCare is each child's verdict from serve (session_created and
	// session_activity); finishedGuessConfirm is what X would terminate.
	childCare            map[string]coordinator.ChildVerdict
	finishedGuessConfirm []domain.Session

	consoleOpen         bool
	consoleLog          []string
	consoleViewport     viewport.Model
	gitStatus           domain.GitStatus
	lastGitStatusUpdate time.Time
	// metaExtras is per-session cost, token, cache, and review state.
	// usage.get fills the cost fields.
	metaExtras        map[string]detailMetaExtras
	usageFetchedAt    map[string]time.Time // when usage.get for that session was last started
	usageInFlight     map[string]bool      // true until that call returns
	restartingSession *domain.Session
	// legacyStoppedID is the legacy tmux session the user confirmed as stopped
	// on its host; the next restart of that session may move it to pty.
	legacyStoppedID    string
	changingDirSession *domain.Session
	renamingSessionID  string
	flowManager        *usecase.FlowManager
	firstLoad          map[string]bool
	busySince          map[string]time.Time // when each session entered "busy" state
	selectedRemote     config.Remote        // remote chosen for the current new-session wizard
	runTargetSelected  int                  // 1-based index into cfg.Remotes while the run-target picker is open; 0 = none
	remoteFilter       string               // "" = all remotes, otherwise a Remote.Host to filter by
	allSessions        []domain.Session     // unfiltered master session list
	filteredSessions   []item               // remote-filtered sessions, including ones a collapsed group hides
	collapsedGroups    map[string]bool      // groupCollapseKey → hidden children
	collapsedSessions  map[string]bool      // parent session ID → hidden children
	// selectedMisses counts consecutive scans that left out the selected
	// session (selectedMissID). See keepSelectedThroughMiss.
	selectedMissID string
	selectedMisses int
	// lastScanIDs is the set of session ids the previous discovery returned.
	lastScanIDs            map[string]bool
	assigningSessionID     string
	assignChoices          []assignChoice
	assignCursor           int
	renamingGroup          string
	renamingGroupHost      string
	mouseEnabled           bool
	provisionSteps         []domain.ProvisionStep
	provisioningIdx        int
	provisioningError      string
	provisioningStatus     string
	provisioningStatusMsg  string // current detailed status message
	provisionSpinner       spinner.Model
	authSteps              []authWizardStep
	authStepIdx            int
	authStepStatus         map[int]string
	authStepDetails        map[int]string
	authStatusMsg          string
	authChecking           bool
	tunnelList             list.Model
	tunnelSession          *domain.Session
	tunnelInput            textinput.Model
	tunnelError            string
	intelligence           domain.IntelligenceProvider
	snapshotManager        *usecase.SnapshotManager
	aiLoading              bool
	aiError                string
	triggerDetailsVP       viewport.Model
	triggerDetailsLoading  bool
	triggerDetails         string
	triggerDetailsError    string
	snapshotToast          string
	snapshotToastError     bool
	priorSnapshotCandidate *domain.SessionSnapshot
	archivePreview         *archivePreviewData
	archivePreviewVP       viewport.Model
	archiveSteps           []archiveStep
	archiveStepIdx         int
	creatingSessions       map[string]*creatingSession    // background session creations, keyed by placeholder session ID
	terminatingSessions    map[string]*terminatingSession // background session terminations, keyed by session ID
	syncHealth             map[string]syncHealth          // mutagen sync health per session ID
	paneCache              map[string]usecase.PaneCache   // last applied preview per session ID
	previewBusy            bool                           // a preview poll is already on the wire
	// serveUpdateAt records when each remote's agent API was last auto-updated,
	// so a failing update is not retried on every probe (see serve_autoupdate.go).
	serveUpdateAt map[string]time.Time
	// githubLatest is the latest GitHub release tag, hint the release newer
	// than this TUI (nil when none), hintToasted the tags already toasted.
	githubLatest string
	hint         *ReleaseHint
	// res is each host's session resource usage (resources.go).
	res         resourcesState
	hintToasted map[string]bool
	// selfUpdate is the update page; restartAfterQuit asks main to exec the
	// new binary once the program has quit.
	selfUpdate       *selfUpdatePage
	restartAfterQuit bool
	// syncReconciled marks sessions this run has already tried to build a local
	// sync for, so a failure is not retried in a loop (see create_remote.go).
	syncReconciled    map[string]bool
	worktreeExistsID  string              // placeholder ID of the background creation that hit WORKTREE_EXISTS
	snapshotToastSeq  int                 // increments per toast; stale clear timers are ignored
	awsCredExpiry     []awsCredExpiryItem // delegated AWS credential expiry per (host, profile), polled periodically
	awsCredRefreshing bool                // a shift+R refresh-all is in flight
}

// showToast displays a transient message in the toast bar and returns a
// command that clears it after the given delay. Each call invalidates the
// clear timers of earlier toasts.
func (m *Model) showToast(text string, isError bool, delay time.Duration) tea.Cmd {
	m.snapshotToast = text
	m.snapshotToastError = isError
	m.snapshotToastSeq++
	seq := m.snapshotToastSeq
	return tea.Tick(delay, func(time.Time) tea.Msg {
		return snapshotToastMsg{seq: seq}
	})
}

// archivePreviewData holds the pre-computed data shown in the archive confirmation popup.
type archivePreviewData struct {
	session        domain.Session
	summary        *domain.SessionSummary
	rawPane        string // full raw pane capture (for inspection/dump)
	rawPaneLen     int    // chars captured from the pane (before cleaning)
	cleanedPaneLen int    // chars after pane.Clean() (before truncation)
	compressedSize int    // bytes of gzip-compressed cleaned pane
	cleanedPane    string // full cleaned pane text (for head/tail preview)
	promptHead     string // first N chars sent to the model (SESSION START)
	promptTail     string // last M chars sent to the model (SESSION RECENT ACTIVITY)
	snapshot       *domain.SessionSnapshot
}

// archiveStep represents one step in the archive progress view.
type archiveStep struct {
	label string
	done  bool
	err   bool
}

// SetProgramMsg is sent once at startup to inject the *tea.Program reference
// into the model so background goroutines can call p.Send() for intermediate
// status updates.
type SetProgramMsg struct{ Program *tea.Program }

// archiveStepMsg is sent from loadArchivePreviewCmd to advance the step indicator.
type archiveStepMsg struct{ idx int }

// archiveStepErrMsg signals that a step failed.
type archiveStepErrMsg struct {
	idx int
	err error
}

func remoteNameForHost(cfg *config.Config, host string) string {
	for _, r := range cfg.Remotes {
		if r.Host == host {
			if r.Name != "" {
				return r.Name
			}
			return r.Host
		}
	}
	return host
}

func (m *Model) makeItem(s domain.Session) item {
	it := item{
		session:    s,
		remoteName: remoteNameForHost(m.cfg, s.RemoteHost),
	}
	if sum, ok := m.todoSummaries[s.ID]; ok {
		it.todoDone, it.todoTotal, it.hasTodos = todoProgressFields(sum)
	}
	st, ok := m.ciStatus[s.ID]
	it.escalated = ciNeedsUser(st, ok)
	it.care = m.childCare[s.ID].Verdict
	if cs, ok := m.creatingSessions[s.ID]; ok {
		if cs.failed {
			it.activity = "create-failed"
		} else {
			it.activity = "creating"
		}
		return it
	}
	if m.isTerminatingSession(s.ID) {
		it.activity = "terminating"
		return it
	}
	if h, ok := m.syncHealth[s.ID]; ok && h.stale {
		it.syncStale = true
	}
	return it
}

// skipSessionPolling reports whether background SSH polling (pane, git
// status, input hints) should be skipped for a session — true for creation
// placeholders and sessions being terminated.
func (m *Model) skipSessionPolling(id string) bool {
	return m.isCreatingPlaceholder(id) || m.isTerminatingSession(id)
}

// isCreatingPlaceholder reports whether the session is a background-creation
// placeholder (no terminal or remote state exists for it yet).
func (m *Model) isCreatingPlaceholder(id string) bool {
	_, ok := m.creatingSessions[id]
	return ok
}

// removeCreatingPlaceholder drops a placeholder from the tracking map and the
// session list.
func (m *Model) removeCreatingPlaceholder(id string) {
	if cs, ok := m.creatingSessions[id]; ok && cs.cancel != nil {
		cs.cancel()
	}
	delete(m.creatingSessions, id)
	for i, s := range m.allSessions {
		if s.ID == id {
			m.allSessions = append(m.allSessions[:i], m.allSessions[i+1:]...)
			break
		}
	}
	m.applyRemoteFilter()
}

// cancelBackgroundOperation aborts an in-flight create or restart tracked in
// creatingSessions. Ephemeral create placeholders are removed from the list;
// restarts of real sessions keep the row and restore it to ACTIVE so the user
// can try again.
func (m *Model) cancelBackgroundOperation(id string) {
	cs, ok := m.creatingSessions[id]
	if !ok {
		return
	}
	if cs.cancel != nil {
		cs.cancel()
	}
	restart := cs.restart || !domain.IsEphemeralSessionID(id)
	delete(m.creatingSessions, id)
	if !restart {
		for i, s := range m.allSessions {
			if s.ID == id {
				m.allSessions = append(m.allSessions[:i], m.allSessions[i+1:]...)
				break
			}
		}
		m.applyRemoteFilter()
		return
	}
	for i, s := range m.allSessions {
		if s.ID != id {
			continue
		}
		if s.Status == domain.SessionStatusProvisioning || s.Status == domain.SessionStatusError {
			m.allSessions[i].Status = domain.SessionStatusActive
		}
		break
	}
	m.applyRemoteFilter()
}

func (m *Model) applyRemoteFilter() {
	selectedID := ""
	selectedHeaderKey := ""
	if it, ok := m.list.SelectedItem().(item); ok {
		if it.header {
			selectedHeaderKey = it.headerKey()
		} else {
			selectedID = it.session.ID
		}
	}
	// Sort sessions: most recently created first. Using CreatedAt only keeps
	// the list order stable as sessions are used (UpdatedAt would cause them to jump).
	sort.Slice(m.allSessions, func(i, j int) bool {
		return m.allSessions[i].CreatedAt.After(m.allSessions[j].CreatedAt)
	})
	prior := m.rowChromeByID()
	var flat []item
	var daemonItems []list.Item
	for _, s := range m.allSessions {
		if s.Role.Hidden() {
			continue
		}
		if m.remoteFilter == "" || s.RemoteHost == m.remoteFilter {
			it := m.makeItem(s)
			if prev, ok := prior[s.ID]; ok {
				it = keepRowChrome(it, prev)
			}
			flat = append(flat, it)
		}
	}
	rows := make([]item, len(flat))
	copy(rows, flat)
	m.filteredSessions = rows
	filtered := groupedSessionItems(flat, m.collapsedGroups, m.collapsedSessions)

	selHost, selKind := "", ""
	if d, ok := m.selectedDaemon(); ok {
		selHost, selKind = d.RemoteHost, d.Kind
	}
	// Rebuild daemon list: serve + trigger per remote.
	for _, r := range m.cfg.Remotes {
		if m.remoteFilter != "" && r.Host != m.remoteFilter {
			continue
		}
		for _, kind := range []string{string(remotesvc.KindServe), string(remotesvc.KindTrigger), string(remotesvc.KindGateway), string(remotesvc.KindFeed)} {
			d, exists := m.daemons[domain.DaemonKey(r.Host, kind)]
			if !exists {
				d = domain.Daemon{RemoteHost: r.Host, Kind: kind, Status: domain.DaemonStatusStopped}
			}
			if d.Kind == "" {
				d.Kind = kind
			}
			daemonItems = append(daemonItems, daemonItem{daemon: d})
		}
	}

	m.list.SetItems(filtered)
	switch {
	case selectedID != "":
		found := selectSessionByID(&m.list, filtered, selectedID)
		if !found && m.revealSession(flat, selectedID) {
			filtered = groupedSessionItems(flat, m.collapsedGroups, m.collapsedSessions)
			m.list.SetItems(filtered)
			found = selectSessionByID(&m.list, filtered, selectedID)
		}
		if !found {
			m.selectFirstSessionRow()
		}
	case selectedHeaderKey != "":
		found := false
		for i, it := range filtered {
			if si, ok := it.(item); ok && si.header && si.headerKey() == selectedHeaderKey {
				m.list.Select(i)
				found = true
				break
			}
		}
		if !found {
			m.selectFirstSessionRow()
		}
	default:
		m.selectFirstSessionRow()
	}
	m.daemonList.SetItems(daemonItems)
	if selHost != "" {
		for i, it := range daemonItems {
			di, ok := it.(daemonItem)
			if !ok {
				continue
			}
			if di.daemon.RemoteHost == selHost && di.daemon.Kind == selKind {
				m.daemonList.Select(i)
				break
			}
		}
	}

	if m.remoteFilter == "" {
		m.list.Title = "Aiman Dashboard - Active Sessions"
		m.daemonList.Title = "Aiman Dashboard - Agent API and daemons"
	} else {
		m.list.Title = "Sessions [" + remoteNameForHost(m.cfg, m.remoteFilter) + "]"
		m.daemonList.Title = "Agent API [" + remoteNameForHost(m.cfg, m.remoteFilter) + "]"
	}

	// Until the first scan lands the list is whatever the database last recorded,
	// which may name sessions that no longer exist. Say so rather than presenting
	// stale rows as current.
	if m.discoveryPending {
		m.list.Title += " · scanning remotes…"
	}
	m.exitFocusIfSessionGone()
}

func NewModel(cfg *config.Config, doctorResults []usecase.CheckResult, initialSessions []domain.Session, db domain.SessionRepository, flowManager *usecase.FlowManager, intelligence domain.IntelligenceProvider, snapshotManager *usecase.SnapshotManager, initialLogs ...string) *Model {
	items := make([]list.Item, len(initialSessions))
	for i, s := range initialSessions {
		items[i] = item{session: s, remoteName: remoteNameForHost(cfg, s.RemoteHost)}
	}

	del := newSessionListDelegate()
	del.ShowDescription = false
	del.SetSpacing(0)
	l := list.New(items, del, 0, 0)
	l.SetShowTitle(false)
	l.SetShowStatusBar(false)
	l.SetShowHelp(false)
	l.Title = "Aiman Dashboard - Active Sessions"
	l.AdditionalFullHelpKeys = func() []key.Binding {
		return []key.Binding{
			key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "new session")),
			key.NewBinding(key.WithKeys("N"), key.WithHelp("N", "quick session")),
			key.NewBinding(key.WithKeys("e"), key.WithHelp("e", "rename session or group")),
			key.NewBinding(key.WithKeys("g"), key.WithHelp("g", "assign session group")),
			key.NewBinding(key.WithKeys("*"), key.WithHelp("*", "pin / unpin session")),
			key.NewBinding(key.WithKeys(">"), key.WithHelp(">", "share a secret or file")),
			key.NewBinding(key.WithKeys("enter", " ", "space"), key.WithHelp("enter", "collapse/expand group")),
			key.NewBinding(key.WithKeys("ctrl+r", "s"), key.WithHelp("s", "resume / restart (auto agent)")),
			key.NewBinding(key.WithKeys("S"), key.WithHelp("S", "switch agent")),
			key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "change directory scope")),
			key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "manage tunnels")),
			key.NewBinding(key.WithKeys("m"), key.WithHelp("m", "admin menu")),
			key.NewBinding(key.WithKeys("ctrl+s", "a"), key.WithHelp("a", "attach full terminal")),
			key.NewBinding(key.WithKeys("ctrl+o"), key.WithHelp("ctrl+o", "transcript / terminal preview")),
			key.NewBinding(key.WithKeys("z"), key.WithHelp("z", "transcript full screen (type and answer there)")),
			key.NewBinding(key.WithKeys("ctrl+p"), key.WithHelp("ctrl+p", "reply to session")),
			key.NewBinding(key.WithKeys("ctrl+t"), key.WithHelp("ctrl+t", "edit to-dos")),
			key.NewBinding(key.WithKeys("v"), key.WithHelp("v", "open vscode")),
			key.NewBinding(key.WithKeys("V"), key.WithHelp("V", "verify with a different agent")),
			key.NewBinding(key.WithKeys("p"), key.WithHelp("p", "copy local path")),
			key.NewBinding(key.WithKeys("y"), key.WithHelp("y", "copy session output (visible)")),
			key.NewBinding(key.WithKeys("Y"), key.WithHelp("Y", "copy session output (full preview)")),
			key.NewBinding(key.WithKeys("G", "end"), key.WithHelp("G/end", "jump preview to latest")),
			key.NewBinding(key.WithKeys("ctrl+o"), key.WithHelp("ctrl+o", "preview: transcript / terminal")),
			key.NewBinding(key.WithKeys("ctrl+g"), key.WithHelp("ctrl+g", "focus transcript (j/k, enter expand)")),
			key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "refresh status")),
			key.NewBinding(key.WithKeys("i"), key.WithHelp("i", "AI insight")),
			key.NewBinding(key.WithKeys("ctrl+a"), key.WithHelp("ctrl+a", "archive session")),
			key.NewBinding(key.WithKeys("ctrl+y"), key.WithHelp("ctrl+y", "create mutagen sync")),
			key.NewBinding(key.WithKeys("ctrl+k"), key.WithHelp("ctrl+k", "terminate session")),
			key.NewBinding(key.WithKeys("f"), key.WithHelp("f", "filter by remote")),
			key.NewBinding(key.WithKeys("d"), key.WithHelp("d", "view trigger details (autonomous)")),
			key.NewBinding(key.WithKeys("w"), key.WithHelp("w", "watch PR (CI + reviews)")),
			key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "sessions / agent API")),
			key.NewBinding(key.WithKeys("`"), key.WithHelp("`", "toggle debug console")),
			key.NewBinding(key.WithKeys("$"), key.WithHelp("$", "usage and cost")),
			key.NewBinding(key.WithKeys("O"), key.WithHelp("O", "overview of the host's sessions")),
			key.NewBinding(key.WithKeys("X"), key.WithHelp("X", "terminate children guessed finished")),
			key.NewBinding(key.WithKeys("ctrl+e"), key.WithHelp("ctrl+e", "feed actions")),
			key.NewBinding(key.WithKeys("F"), key.WithHelp("F", "feed page")),
			key.NewBinding(key.WithKeys("U"), key.WithHelp("U", "update aiman (when a release is shown)")),
		}
	}

	dl := list.New(nil, list.NewDefaultDelegate(), 0, 0)
	dl.Title = "Aiman Dashboard - Agent API and daemons"
	dl.AdditionalFullHelpKeys = func() []key.Binding {
		return []key.Binding{
			key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "refresh status")),
			key.NewBinding(key.WithKeys("ctrl+r", "s"), key.WithHelp("s", "start/restart service")),
			key.NewBinding(key.WithKeys("i"), key.WithHelp("i", "install/enable agent API")),
			key.NewBinding(key.WithKeys("u"), key.WithHelp("u", "update binary and restart")),
			key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "reload config (restart)")),
			key.NewBinding(key.WithKeys("ctrl+k"), key.WithHelp("ctrl+k", "stop service")),
			key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "sessions / agent API")),
			key.NewBinding(key.WithKeys("`"), key.WithHelp("`", "toggle debug console")),
		}
	}

	menuItems := []list.Item{
		menuItem{title: "Manage Remote Servers", desc: "Add, edit, or remove remote dev servers", action: viewStateRemotes},
		menuItem{title: "Agent API", desc: "Install, monitor, restart, and update aiman serve on remotes", action: viewStateAgentAPI},
		menuItem{title: "Feed", desc: "Event feed: interval, caps, agent, Slack and GitHub sources", action: viewStateFeedSettings},
		menuItem{title: "Artifacts", desc: "Default sharing of new artifacts on each remote", action: viewStateArtifactDefaults},
		menuItem{title: "Provision Remote Server", desc: "100% setup: install gh, agents, node, and skills", action: viewStateProvisioningRemotePicker},
		menuItem{title: "Auth Setup Wizard", desc: "Guided auth checks and instructions per remote tool", action: viewStateAuthRemotePicker},
		menuItem{title: "JIRA Configuration", desc: "Update URL, Email, and Token", action: viewStateSetup},
		menuItem{title: "Git Configuration", desc: "Configure repositories and organizations", action: viewStateGitSetup},
		menuItem{title: "General Settings", desc: "Experimental and general features", action: viewStateGeneralSettings},
		menuItem{title: "Agent defaults", desc: "Default model and thinking effort per agent", action: viewStateAgentDefaults},
		menuItem{title: "Model tiers", desc: "Smart and worker agents and models, in order", action: viewStateAgentPreferred},
		menuItem{title: "Shared context", desc: "Store size, lookups, and pack usage on remotes", action: viewStateContextStats},
		menuItem{title: "Notes", desc: "Shared notes: counts by tier, search and forget on a remote", action: viewStateMemory},
		menuItem{title: "AI Settings", desc: "Enable local AI and configure Ollama model/host", action: viewStateAISettings},
		menuItem{title: "Secrets", desc: "Manage env-var secrets for injection into sessions", action: viewStateSecretsSetup},
		menuItem{title: "AWS Credentials", desc: "View and renew shared AWS credentials", action: viewStateAWSCredentials},
		menuItem{title: "Session Snapshots", desc: "Browse archived session snapshots", action: viewStateSnapshotBrowser},
		menuItem{title: "Scheduled Prompts", desc: "Manage periodic cron-scheduled prompt injections", action: viewStateScheduledPrompts},
		menuItem{title: "Update aiman", desc: "Install the newest release of this laptop's aiman and restart it", action: viewStateSelfUpdate},
		menuItem{title: "Revive Worktree", desc: "Find abandoned worktrees under a remote's repo root and resume the agent that worked there", action: viewStateReviveRemotePicker},
	}
	m := list.New(menuItems, list.NewDefaultDelegate(), 0, 0)
	m.Title = "Administrative Menu"

	vp := viewport.New()
	vp.MouseWheelEnabled = true
	vp.MouseWheelDelta = 10
	vp.Style = lipgloss.NewStyle().
		Border(lipgloss.NormalBorder(), true, false, false, false). // Top border
		PaddingTop(1)

	model := &Model{
		cfg:                 cfg,
		db:                  db,
		flowManager:         flowManager,
		state:               viewStateMain,
		list:                l,
		menu:                m,
		remotes:             NewRemotesModel(cfg),
		setup:               NewSetupModel(cfg),
		gitSetup:            NewGitSetupModel(cfg),
		generalSetup:        NewGeneralSetupModel(cfg),
		aiSetup:             NewAISetupModel(cfg),
		secretsSetup:        NewSecretsSetupModel(db),
		scheduledPrompts:    NewScheduledPromptsModel(db),
		doctorResults:       doctorResults,
		viewport:            vp,
		firstLoad:           make(map[string]bool),
		busySince:           make(map[string]time.Time),
		allSessions:         initialSessions,
		mouseEnabled:        true,
		tunnelList:          list.New(nil, list.NewDefaultDelegate(), 0, 0),
		intelligence:        intelligence,
		snapshotManager:     snapshotManager,
		creatingSessions:    make(map[string]*creatingSession),
		terminatingSessions: make(map[string]*terminatingSession),
		syncHealth:          make(map[string]syncHealth),
		paneCache:           make(map[string]usecase.PaneCache),
		todoClient:          newSSHTodoClient(),
		hostBudget:          usecase.NewHostBudget(time.Now),
		todos:               make(map[string]todoSnapshot),
		metaExtras:          make(map[string]detailMetaExtras),
		usageFetchedAt:      make(map[string]time.Time),
		usageInFlight:       make(map[string]bool),
		todoSummaries:       make(map[string]todoSummary),
		todoInFlight:        make(map[string]bool),
		todoUnsupported:     make(map[string]bool),
		ciClient:            sshCIClient{dial: dialRemoteSSH},
		handoverDial:        dialRemoteSSH,
		ciStatus:            make(map[string]usecase.CIStatus),
		ciInFlight:          make(map[string]bool),
		ciUnsupported:       make(map[string]bool),
		promptSent:          make(map[string]time.Time),
		promptInput:         newReplyInput(),
		daemonList:          dl,
		daemons:             make(map[string]domain.Daemon),
		agentAPIProbing:     make(map[string]bool),
		collapsedGroups:     make(map[string]bool),
		collapsedSessions:   make(map[string]bool),
		currentTab:          tabSessions,
		triggerDetailsVP:    viewport.New(),
	}
	model.tunnelList.Title = "Session Tunnels"
	model.provisionSpinner = spinner.New()
	model.provisionSpinner.Spinner = spinner.Dot
	model.provisionSpinner.Style = lipgloss.NewStyle().Foreground(lipgloss.Color("205"))
	model.consoleLog = append(model.consoleLog, initialLogs...)
	if cfg != nil {
		model.applyRemoteFilter()
	}
	return model
}

type paneTickMsg time.Time

// paneOutputMsg is one capture for the preview. session is the previewKey of
// the session it came from.
type paneOutputMsg struct {
	session string
	output  string
	err     error
}

// inputHintMsg carries a session's activity. id is the aiman session id; the
// terminal name in session is only the fallback, since siblings can share one.
type inputHintMsg struct {
	session    string
	id         string
	needsInput bool
	activity   string
}

func (msg inputHintMsg) key() string {
	if msg.id != "" {
		return msg.id
	}
	return msg.session
}

func hintMatches(msg inputHintMsg, s domain.Session) bool {
	if msg.id != "" {
		return s.ID == msg.id
	}
	return s.TerminalName == msg.session
}

type aiSummaryMsg struct {
	session string
	summary *domain.SessionSummary
	err     error
}

type triggerDetailsMsg struct {
	session string
	details string
	err     error
}

type snapshotSavedMsg struct {
	snapshot *domain.SessionSnapshot
	err      error
}

// snapshotToastMsg clears the transient toast bar. seq guards against an
// older timer wiping a newer toast that replaced it in the meantime.
type snapshotToastMsg struct {
	seq int
}

type snapshotPreviewMsg struct {
	snapshot *domain.SessionSnapshot // nil = no snapshot found
}
type gitStatusMsg struct {
	session string
	status  domain.GitStatus
	err     error
	// members is a workspace session's status per member, keyed by member
	// WorktreePath; status is then unset.
	members map[string]domain.GitStatus
}

type gitTickMsg time.Time

type tunnelStatesMsg struct {
	sessionID string
	items     []list.Item
	err       error
}

type tunnelToggleMsg struct {
	sessionID  string
	localPort  int
	remotePort int
	running    bool
	err        error
}

func parseTunnelSpec(spec string) (domain.Tunnel, error) {
	raw := strings.TrimSpace(spec)
	if raw == "" {
		return domain.Tunnel{}, fmt.Errorf("enter tunnel as local:remote (e.g. 5173:5173)")
	}
	parts := strings.Split(raw, ":")
	if len(parts) != 2 {
		return domain.Tunnel{}, fmt.Errorf("invalid tunnel format %q (expected local:remote)", raw)
	}
	localPort, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil || localPort <= 0 || localPort > 65535 {
		return domain.Tunnel{}, fmt.Errorf("invalid local port: %q", parts[0])
	}
	remotePort, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil || remotePort <= 0 || remotePort > 65535 {
		return domain.Tunnel{}, fmt.Errorf("invalid remote port: %q", parts[1])
	}
	return domain.Tunnel{LocalPort: localPort, RemotePort: remotePort}, nil
}

func (m *Model) updateSessionInMemory(updated domain.Session) {
	for i, s := range m.allSessions {
		if s.ID == updated.ID {
			m.allSessions[i] = updated
			break
		}
	}
	items := m.list.Items()
	for i, it := range items {
		sessItem, ok := it.(item)
		if !ok {
			continue
		}
		if sessItem.session.ID == updated.ID {
			sessItem.session = updated
			items[i] = sessItem
			break
		}
	}
	m.list.SetItems(items)
}

func (m *Model) refreshTunnelStatesCmd(s domain.Session) tea.Cmd {
	return func() tea.Msg {
		remote, ok := resolveRemote(m.cfg, s)
		if !ok {
			return tunnelStatesMsg{sessionID: s.ID, err: fmt.Errorf("no remote configured for session")}
		}
		mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		items := make([]list.Item, 0, len(s.Tunnels))
		for _, t := range s.Tunnels {
			items = append(items, tunnelItem{
				tunnel:  t,
				running: mgr.IsTunnelRunning(ctx, t.LocalPort, t.RemotePort),
			})
		}
		return tunnelStatesMsg{sessionID: s.ID, items: items}
	}
}

func (m *Model) toggleTunnelCmd(s domain.Session, t domain.Tunnel, start bool) tea.Cmd {
	return func() tea.Msg {
		remote, ok := resolveRemote(m.cfg, s)
		if !ok {
			return tunnelToggleMsg{sessionID: s.ID, localPort: t.LocalPort, remotePort: t.RemotePort, err: fmt.Errorf("no remote configured for session")}
		}
		mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		var err error
		if start {
			err = mgr.StartTunnel(ctx, t.LocalPort, t.RemotePort)
		} else {
			err = mgr.StopTunnel(ctx, t.LocalPort, t.RemotePort)
		}
		return tunnelToggleMsg{
			sessionID:  s.ID,
			localPort:  t.LocalPort,
			remotePort: t.RemotePort,
			running:    start && err == nil,
			err:        err,
		}
	}
}

func (m *Model) validateTerminationPreconditions(s domain.Session) error {
	// A workspace directory is not a git checkout; serve's session.terminate
	// checks every member worktree before it stops anything.
	if s.WorktreePath == "" || m.viaServe(s) {
		return nil
	}

	remote, ok := resolveRemote(m.cfg, s)
	if !ok {
		// Allow deleting stale sessions whose remote was removed from config.
		return nil
	}
	mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
	ctx := context.Background()

	statusOut, err := mgr.Execute(ctx, "bash -c "+shellx.Quote(fmt.Sprintf("git -C %s status --porcelain --untracked-files=no", shellx.Quote(s.WorktreePath))))
	if err != nil {
		// If git is broken/corrupted (exit 128), allow cleanup to proceed
		// Check if error indicates corrupted repo
		errMsg := err.Error()
		if strings.Contains(errMsg, "exit status 128") ||
			strings.Contains(errMsg, "not a git repository") ||
			strings.Contains(errMsg, "fatal:") {
			// Repository is corrupted, allow cleanup
			return nil
		}
		return fmt.Errorf("failed to verify git status before termination: %w", err)
	}
	if strings.TrimSpace(statusOut) != "" {
		return fmt.Errorf("session has uncommitted changes; commit or stash before terminating")
	}

	aheadOut, err := mgr.Execute(ctx, "bash -c "+shellx.Quote(fmt.Sprintf("if git -C %s rev-parse --abbrev-ref --symbolic-full-name @{upstream} >/dev/null 2>&1; then git -C %s rev-list --count @{upstream}..HEAD; else echo NO_UPSTREAM; fi", shellx.Quote(s.WorktreePath), shellx.Quote(s.WorktreePath))))
	if err != nil {
		// If git is broken/corrupted, allow cleanup to proceed
		errMsg := err.Error()
		if strings.Contains(errMsg, "exit status 128") ||
			strings.Contains(errMsg, "not a git repository") ||
			strings.Contains(errMsg, "fatal:") {
			return nil
		}
		return fmt.Errorf("failed to verify upstream commits before termination: %w", err)
	}
	ahead := strings.TrimSpace(aheadOut)
	if ahead == "NO_UPSTREAM" {
		return fmt.Errorf("branch has no upstream; push and set upstream before terminating")
	}
	aheadCount, convErr := strconv.Atoi(ahead)
	if convErr != nil {
		return fmt.Errorf("failed to parse upstream check output: %s", ahead)
	}
	if aheadCount > 0 {
		return fmt.Errorf("session has %d unpushed commit(s); push before terminating", aheadCount)
	}

	return nil
}

func tickPane() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(t time.Time) tea.Msg {
		return paneTickMsg(t)
	})
}

func tickGit() tea.Cmd {
	return tea.Tick(30*time.Second, func(t time.Time) tea.Msg {
		return gitTickMsg(t)
	})
}

// gitStatusFetch is the remote part of a git status fetch. Tests replace it.
var gitStatusFetch = func(ctx context.Context, cfg *config.Config, s domain.Session) (domain.GitStatus, error) {
	remote, ok := resolveRemote(cfg, s)
	if !ok {
		return domain.GitStatus{}, fmt.Errorf("no remote found")
	}
	mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
	if err := mgr.Connect(ctx); err != nil {
		return domain.GitStatus{}, err
	}

	gitMgr := git.NewManager(&cfg.Git)
	status, err := gitMgr.GetGitStatus(ctx, mgr, s.WorktreePath)
	if err == nil && s.BaseBranch != "" {
		if n, nerr := gitMgr.CommitsAheadOfBase(ctx, mgr, s.WorktreePath, s.BaseBranch); nerr == nil {
			status.AheadOfBase = n
		}
	}
	return status, err
}

// fetchGitStatus reads the session's git status. A selection (foreground)
// waits for a slot; a tick (background) is skipped when none is free. At most
// one fetch per session runs; it returns nil when one does.
func (m *Model) fetchGitStatus(s domain.Session, class fetchClass) tea.Cmd {
	key := previewKey(s)
	if m.gitInFlight[key] {
		return nil
	}
	if s.WorktreePath == "" {
		return func() tea.Msg { return gitStatusMsg{session: key, err: fmt.Errorf("no worktree path")} }
	}
	remote, ok := resolveRemote(m.cfg, s)
	if !ok {
		return func() tea.Msg { return gitStatusMsg{session: key, err: fmt.Errorf("no remote found")} }
	}
	release := noRelease
	if class == fetchBackground {
		rel, ok := m.budgetTry(remote.Host)
		if !ok {
			return nil
		}
		release = rel
	}
	if m.gitInFlight == nil {
		m.gitInFlight = map[string]bool{}
	}
	m.gitInFlight[key] = true
	cfg, budget := m.cfg, m.hostBudget
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if class == fetchForeground {
			rel, err := budgetAcquire(ctx, budget, remote.Host)
			if err != nil {
				return gitStatusMsg{session: key, err: err}
			}
			release = rel
		}
		if s.IsWorkspace() {
			members, err := fetchMemberGitStatus(ctx, cfg, s)
			release(callTimedOut(err))
			return gitStatusMsg{session: key, members: members, err: err}
		}
		status, err := gitStatusFetch(ctx, cfg, s)
		msg := gitStatusMsg{session: key, status: status, err: err}
		if s.HasMembers() {
			// A plain session with attached repositories reads its own
			// checkout as usual plus one status per member.
			members, merr := fetchMemberGitStatus(ctx, cfg, s)
			msg.members = members
			if err == nil {
				err = merr
			}
		}
		release(callTimedOut(err))
		return msg
	}
}

// applyMemberGitStatus keeps a workspace session's member statuses for its
// meta line.
func (m *Model) applyMemberGitStatus(id string, members map[string]domain.GitStatus) {
	if m.metaExtras == nil {
		m.metaExtras = map[string]detailMetaExtras{}
	}
	extras := m.metaExtras[id]
	extras.Members = members
	m.metaExtras[id] = extras
}

// fetchMemberGitStatus reads each member worktree of a workspace session in
// parallel, never the workspace directory itself. A member that fails is left
// out; the error is the first failure, returned only when every member failed.
func fetchMemberGitStatus(ctx context.Context, cfg *config.Config, s domain.Session) (map[string]domain.GitStatus, error) {
	type result struct {
		path   string
		status domain.GitStatus
		err    error
	}
	var members []domain.SessionRepo
	for _, mem := range s.Members {
		if mem.WorktreePath != "" {
			members = append(members, mem)
		}
	}
	if len(members) == 0 {
		return nil, fmt.Errorf("no member worktree paths")
	}
	results := make(chan result, len(members))
	for _, mem := range members {
		one := s
		one.WorktreePath = mem.WorktreePath
		one.WorkingDirectory = mem.WorktreePath
		one.BaseBranch = mem.BaseBranch
		one.Members = nil
		go func() {
			st, err := gitStatusFetch(ctx, cfg, one)
			results <- result{path: one.WorktreePath, status: st, err: err}
		}()
	}
	out := make(map[string]domain.GitStatus, len(members))
	var firstErr error
	for range members {
		r := <-results
		if r.err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", r.path, r.err)
			}
			continue
		}
		out[r.path] = r.status
	}
	if len(out) == 0 {
		return nil, firstErr
	}
	return out, nil
}

// summariseSessionCmd captures the current pane and sends it to the local SLM
// for analysis. Runs in a bubbletea goroutine — never blocks the TUI loop.
func summariseSessionCmd(cfg *config.Config, intel domain.IntelligenceProvider, session domain.Session) tea.Cmd {
	return func() tea.Msg {
		remote, ok := resolveRemote(cfg, session)
		if !ok {
			return aiSummaryMsg{session: session.TerminalName, err: fmt.Errorf("no remote configured")}
		}
		mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
		pane, err := usecase.CaptureSessionPane(context.Background(), mgr, session)
		if err != nil {
			return aiSummaryMsg{session: session.TerminalName, err: fmt.Errorf("capture pane: %w", err)}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		summary, err := intel.SummariseBriefly(ctx, pane)
		return aiSummaryMsg{session: session.TerminalName, summary: summary, err: err}
	}
}

// fetchTriggerDetailsCmd fetches the GitHub issue details using gh
func fetchTriggerDetailsCmd(cfg *config.Config, session domain.Session) tea.Cmd {
	return func() tea.Msg {
		if session.TriggerEventID == "" {
			return triggerDetailsMsg{session: session.TerminalName, err: fmt.Errorf("no trigger event ID")}
		}
		remote, ok := resolveRemote(cfg, session)
		if !ok {
			return triggerDetailsMsg{session: session.TerminalName, err: fmt.Errorf("no remote configured")}
		}
		mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})

		cmd := fmt.Sprintf("gh issue view %s --repo %s", session.TriggerEventID, session.RepoName)
		out, err := mgr.Execute(context.Background(), cmd)
		if err != nil {
			return triggerDetailsMsg{session: session.TerminalName, err: fmt.Errorf("failed to fetch issue: %w\nOutput: %s", err, out)}
		}
		return triggerDetailsMsg{session: session.TerminalName, details: out, err: nil}
	}
}

// archivePreviewReadyMsg carries pre-computed archive preview data to the UI.
type archivePreviewReadyMsg struct {
	data *archivePreviewData
	err  error
}

// archiveStepLabels are the human-readable labels for each archive step shown in the progress view.
var archiveStepLabels = []string{
	"Connecting to remote host",
	"Capturing terminal session",
	"Cleaning & compressing output",
	"Generating AI summary",
	"Ready for review",
}

// loadArchivePreviewCmd captures the pane, cleans it, measures the compressed
// size, and asks the AI for a summary — but does NOT persist anything.
// It sends archiveStepMsg messages as each step completes so the progress
// view can update in real time.
func loadArchivePreviewCmd(cfg *config.Config, snapMgr *usecase.SnapshotManager, session domain.Session) tea.Cmd {
	return tea.Sequence(
		// Step 0 — resolve remote (instant, but we still tick it so the UI starts in the right state)
		func() tea.Msg { return archiveStepMsg{idx: 0} },
		func() tea.Msg {
			if snapMgr == nil {
				return archiveStepErrMsg{idx: 0, err: fmt.Errorf("snapshot manager unavailable")}
			}
			if _, ok := resolveRemote(cfg, session); !ok {
				return archiveStepErrMsg{idx: 0, err: fmt.Errorf("no remote configured for session")}
			}
			return archiveStepMsg{idx: 1} // step 0 done, start step 1
		},
		// Step 1 — capture pane
		func() tea.Msg {
			remote, _ := resolveRemote(cfg, session)
			sshMgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
			rawPane, err := usecase.CaptureSessionPane(context.Background(), sshMgr, session)
			if err != nil {
				return archiveStepErrMsg{idx: 1, err: fmt.Errorf("capture pane: %w", err)}
			}
			return archivePaneCapturedMsg{rawPane: rawPane, rawPaneLen: len(rawPane)}
		},
	)
}

// archivePaneCapturedMsg carries the raw pane forward in the sequence.
// The main Update uses this to fire the next steps.
type archivePaneCapturedMsg struct {
	rawPane    string
	rawPaneLen int // len(rawPane) captured before passing along
}

// loadArchivePreviewContinueCmd runs steps 2–4 (clean/compress + AI summary)
// after the pane has been captured. Called from the Update handler.
func loadArchivePreviewContinueCmd(cfg *config.Config, snapMgr *usecase.SnapshotManager, session domain.Session, rawPane string, rawPaneLen int) tea.Cmd {
	return tea.Sequence(
		func() tea.Msg { return archiveStepMsg{idx: 2} }, // cleaning starts
		func() tea.Msg {
			// Step 2 is fast (CPU-only), so advance to step 3 when done
			return archiveCleanedMsg{rawPane: rawPane, rawPaneLen: rawPaneLen}
		},
		func() tea.Msg { return archiveStepMsg{idx: 3} }, // AI summarise starts
		func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			snap, summary, compressedSize, err := snapMgr.PreviewSnapshot(ctx, &session, rawPane)
			if err != nil {
				return archiveStepErrMsg{idx: 3, err: err}
			}
			cleaned := pane.Clean(rawPane)
			head, tail := promptHeadTail(cleaned)
			return archivePreviewReadyMsg{
				data: &archivePreviewData{
					session:        session,
					summary:        summary,
					rawPane:        rawPane,
					rawPaneLen:     rawPaneLen,
					cleanedPaneLen: len(cleaned),
					compressedSize: compressedSize,
					cleanedPane:    cleaned,
					promptHead:     head,
					promptTail:     tail,
					snapshot:       snap,
				},
			}
		},
	)
}

// archiveCleanedMsg is an internal progress step — not displayed but used to sequence commands.
type archiveCleanedMsg struct {
	rawPane    string
	rawPaneLen int
}

// persistSnapshotCmd saves a pre-built snapshot to the database.
func persistSnapshotCmd(snapMgr *usecase.SnapshotManager, snap *domain.SessionSnapshot, sess domain.Session, cfg *config.Config) tea.Cmd {
	return func() tea.Msg {
		if snapMgr == nil {
			return snapshotSavedMsg{err: fmt.Errorf("snapshot manager unavailable")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := snapMgr.PersistSnapshot(ctx, snap)
		if err != nil {
			return snapshotSavedMsg{err: err}
		}
		putCtx, putCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer putCancel()
		putRemoteSnapshotContext(putCtx, sess, cfg, snap)
		return snapshotSavedMsg{snapshot: snap}
	}
}

func putRemoteSnapshotContext(ctx context.Context, sess domain.Session, cfg *config.Config, snap *domain.SessionSnapshot) {
	if cfg == nil || snap == nil {
		return
	}
	remote, ok := resolveRemote(cfg, sess)
	if !ok {
		return
	}
	mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
	// A failed handover must not fail a snapshot that is already saved.
	_, _ = usecase.WriteHandoverOnRemote(ctx, mgr, sess.ID, "archive")
	_ = usecase.PutSnapshotContext(ctx, mgr, snap, sess.Group)
}

func activityFromHook(st domain.AgentState, ended bool) (string, bool) {
	if ended {
		return "idle", false
	}
	switch st {
	case domain.AgentStateWaitingInput:
		return "", true
	case domain.AgentStateWorking:
		return "busy", false
	case domain.AgentStateWaitingBackground:
		return "bgwait", false
	case domain.AgentStateIdle:
		return "idle", false
	case domain.AgentStateErrored:
		return "stale", false
	default:
		return "", false
	}
}

// detectSessionActivityFrom classifies a fully-populated observation.
func detectSessionActivityFrom(obs pane.Observation) (string, bool) {
	res := pane.Classify(obs)
	return pane.UIActivity(res.State), res.State == domain.AgentStateWaitingInput
}

func firstSyncingDelegation(remote config.Remote) *config.AWSDelegation {
	for _, d := range remote.AllDelegations() {
		if d != nil && d.SyncCredentials {
			return d
		}
	}
	return nil
}

// todoRemoteHost is the host a to-do call actually uses. A blank session
// host still resolves, and that resolved host is the unsupported-flag key.
func todoRemoteHost(cfg *config.Config, s domain.Session) string {
	remote, ok := resolveRemote(cfg, s)
	if !ok {
		return s.RemoteHost
	}
	return remote.Host
}

func resolveRemote(cfg *config.Config, session domain.Session) (config.Remote, bool) {
	if cfg == nil {
		return config.Remote{}, false
	}

	// Prefer the session's own remote host — this is the authoritative source for
	// existing sessions and enables multi-remote support.
	if session.RemoteHost != "" {
		for _, r := range cfg.Remotes {
			if r.Host == session.RemoteHost {
				return r, true
			}
		}
		return config.Remote{}, false
	}

	// Fallback for legacy sessions with empty RemoteHost: try ActiveRemote
	// (for backward compat with existing configs) then first configured remote.
	if cfg.ActiveRemote != "" {
		for _, r := range cfg.Remotes {
			if r.Host == cfg.ActiveRemote {
				return r, true
			}
		}
	}
	if len(cfg.Remotes) > 0 {
		return cfg.Remotes[0], true
	}

	return config.Remote{}, false
}

func (m *Model) searchJira(query string) tea.Cmd {
	return func() tea.Msg {
		ctx := context.Background()
		jiraCfg := jira.Config{
			URL:                     m.cfg.Integrations.Jira.URL,
			Email:                   m.cfg.Integrations.Jira.Email,
			APIToken:                m.cfg.Integrations.Jira.APIToken,
			IssueStatuses:           m.cfg.Integrations.Jira.IssueStatuses,
			AcceptanceCriteriaField: m.cfg.Integrations.Jira.AcceptanceCriteriaField,
		}
		jiraProvider := jira.NewProvider(jiraCfg)
		if home, err := os.UserHomeDir(); err == nil {
			// A file that does not load still gives a provider built from cfg.
			p, perr := jira.ProviderFromHome(home, jiraCfg)
			if perr != nil && debuglog.Enabled() {
				_ = debuglog.Write(fmt.Sprintf("jira auth file: %v\n", perr))
			}
			jiraProvider = p
		}

		issues, err := jiraProvider.SearchIssues(ctx, query)
		return jiraIssuesMsg{issues: issues, err: err}
	}
}

type authWizardStep struct {
	Name        string
	Scope       string // "local" or "remote"
	Instruction string
	CheckCmd    string
}

type authCheckDoneMsg struct {
	idx    int
	ok     bool
	output string
	err    error
}

type provisionConnectMsg struct {
	err error
}

type provisionStepDoneMsg struct {
	idx int
	err error
}

func (m *Model) provisionConnectCmd(remote config.Remote) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
		return provisionConnectMsg{err: mgr.Connect(ctx)}
	}
}

func (m *Model) provisionStepCmd(remote config.Remote, idx int, step domain.ProvisionStep) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()

		mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
		_, err := mgr.Execute(ctx, step.Command)
		return provisionStepDoneMsg{idx: idx, err: err}
	}
}

func defaultAuthWizardSteps() []authWizardStep {
	return []authWizardStep{
		{
			Name:        "GitHub CLI (remote)",
			Scope:       "remote",
			Instruction: "Run `gh auth login` on the remote if this check fails.",
			CheckCmd:    "gh auth status >/dev/null 2>&1",
		},
		{
			Name:        "GitHub Copilot (remote)",
			Scope:       "remote",
			Instruction: "Run `gh copilot login` or `copilot login` on the remote if this check fails.",
			CheckCmd:    "if command -v copilot >/dev/null 2>&1; then copilot --help >/dev/null 2>&1; elif command -v gh >/dev/null 2>&1; then gh copilot -h >/dev/null 2>&1; else false; fi",
		},
		{
			Name:        "Claude Code (remote)",
			Scope:       "remote",
			Instruction: "Run `claude login` on the remote if this check fails.",
			CheckCmd:    "if command -v claude >/dev/null 2>&1; then claude --version >/dev/null 2>&1; else false; fi",
		},
		{
			Name:        "Antigravity CLI (remote)",
			Scope:       "remote",
			Instruction: "Run `agy` on the remote and complete the sign-in flow if this check fails.",
			CheckCmd:    "if command -v agy >/dev/null 2>&1; then agy --help >/dev/null 2>&1; else false; fi",
		},
		{
			Name:        "JIRA token (local config)",
			Scope:       "local",
			Instruction: "Set JIRA URL/email/token in Aiman config if this check fails.",
			CheckCmd:    "test -n \"$HOME\"",
		},
	}
}

func (m *Model) authCheckCmd(remote config.Remote, idx int, step authWizardStep) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		if step.CheckCmd == "" {
			return authCheckDoneMsg{idx: idx, ok: false, err: fmt.Errorf("no automated check command available")}
		}

		if step.Name == "JIRA token (local config)" {
			ok := m.cfg.Integrations.Jira.URL != "" && m.cfg.Integrations.Jira.Email != "" && m.cfg.Integrations.Jira.APIToken != ""
			if ok {
				return authCheckDoneMsg{idx: idx, ok: true, output: "JIRA credentials are present in config."}
			}
			return authCheckDoneMsg{idx: idx, ok: false, err: fmt.Errorf("missing JIRA URL/email/token in config")}
		}

		if step.Scope == "local" {
			// #nosec G204 -- step.CheckCmd is a literal from the authWizardSteps table in
			// this file; nothing user-supplied reaches it.
			cmd := exec.CommandContext(ctx, "bash", "-lc", step.CheckCmd)
			out, err := cmd.CombinedOutput()
			if err != nil {
				return authCheckDoneMsg{idx: idx, ok: false, output: strings.TrimSpace(string(out)), err: err}
			}
			return authCheckDoneMsg{idx: idx, ok: true, output: strings.TrimSpace(string(out))}
		}

		mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
		out, err := mgr.Execute(ctx, step.CheckCmd)
		if err != nil {
			return authCheckDoneMsg{idx: idx, ok: false, output: out, err: err}
		}
		return authCheckDoneMsg{idx: idx, ok: true, output: strings.TrimSpace(out)}
	}
}

type jiraIssuesMsg struct {
	issues []domain.Issue
	err    error
}

func (m *Model) fetchRepos() tea.Cmd {
	return func() tea.Msg {
		ctx := context.Background()
		gitManager := git.NewManager(&m.cfg.Git)
		repos, err := gitManager.ListRepos(ctx)
		return reposMsg{repos: repos, err: err}
	}
}

type reposMsg struct {
	repos []domain.Repo
	err   error
}

type branchesMsg struct {
	branches []string
	status   string
	err      error
}

type workspaceStatusMsg struct {
	path   string
	exists bool
	// missing lists the repo's required tools the remote lacks.
	missing []string
}

func (m *Model) fetchWorkspaceStatus(remote *config.Remote, repoName string) tea.Cmd {
	var requires []string
	if r, ok := config.LookupRepo(m.cfg.Repos, repoName); ok {
		requires = r.Requires
	}
	var agentCmd string
	if m.sessionCfg.Agent != nil {
		agentCmd = m.sessionCfg.Agent.Command
	}
	root := remote.Root
	sshCfg := ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return workspaceStatus(ctx, ssh.NewManager(sshCfg), root, repoName, requires, agentCmd)
	}
}

// workspaceStatus tests whether the main clone exists and, when the repo has
// requires, which of them the remote lacks. The worktree may not exist yet,
// so the .mcp.json check reads the main clone. A failed check reports
// nothing missing: the summary warning is advisory.
func workspaceStatus(ctx context.Context, remote domain.RemoteExecutor, root, repoName string, requires []string, agentCmd string) workspaceStatusMsg {
	mainRepoPath := git.ComputeMainRepoPath(root, repoName)
	_, err := remote.Execute(ctx, fmt.Sprintf("test -d %s", shellx.Quote(mainRepoPath)))
	msg := workspaceStatusMsg{path: mainRepoPath, exists: err == nil}
	if len(requires) > 0 {
		missing, err := usecase.CheckRequires(ctx, remote, mainRepoPath, agentCmd, requires)
		if err == nil {
			msg.missing = missing
		}
	}
	return msg
}

type dirsMsg struct {
	dirs   []string
	status string
	err    error
}

type sessionCreateMsg struct {
	session domain.Session
	err     error
	status  string // optional progress message
	warning string // non-fatal warning to surface after completion
	// placeholderID identifies the background create/restart this message
	// belongs to. When empty on a finished session message, the handler also
	// matches creatingSessions by session.ID so a missing ID cannot leave the
	// progress UI stuck.
	placeholderID string
}

type attachMsg struct {
	cmd *exec.Cmd
	// closeMaster ends the attach command's ssh master once it returns. That
	// master forwards the laptop's agent; nil when there is none to close.
	closeMaster func(context.Context) error
}

type attachDoneMsg struct {
	err error
	// masterClosed delivers closeMaster's result; nil when nothing was closed.
	masterClosed <-chan error
}

func attachFailure(msg attachDoneMsg) string {
	return fmt.Sprintf("Failed to attach to PTY session: %v", msg.err)
}

type terminateStepMsg struct {
	sessionID string
	index     int
	err       error
}

type recreateMutagenMsg struct {
	session domain.Session
	err     error
	// background marks a sync created by reconciliation rather than by the user
	// pressing ctrl+y. A failure there must not throw up an error screen: nobody
	// asked for it, and the session is still usable without the local mirror.
	background bool
}

func (m *Model) waitForSyncWatching(ctx context.Context, engine domain.SyncEngine, name string, timeout time.Duration, status func(string)) error {
	if status == nil {
		status = m.sendStatus
	}
	start := time.Now()
	for time.Since(start) < timeout {
		st, err := engine.GetSyncStatus(ctx, name)
		if err == nil {
			m.log("Sync %q status: %s", name, st)
			status(fmt.Sprintf("Sync: %s", st))
			if strings.HasPrefix(st, "Watching") || strings.Contains(st, "Conflicts") {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return fmt.Errorf("timeout waiting for sync %q to reach Watching status", name)
}

func (m *Model) normalizeLocalSyncedWorktree(ctx context.Context, engine domain.SyncEngine, syncName, localPath string, timeout time.Duration, status func(string)) {
	if err := m.waitForSyncWatching(ctx, engine, syncName, timeout, status); err != nil {
		m.log("Warning: sync did not reach Watching state: %v — local checkout may still be incomplete", err)
		return
	}
	if err := git.DisableSparseCheckoutLocal(ctx, localPath); err != nil {
		m.log("Warning: failed to normalize local synced worktree %s: %v", localPath, err)
	}
}

func (m *Model) recreateMutagenSync(s domain.Session, background bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()

		remote, ok := resolveRemote(m.cfg, s)
		if !ok {
			return recreateMutagenMsg{background: background, session: s, err: fmt.Errorf("no remote configured")}
		}
		remoteSyncDir := s.WorkingDirectory
		if remoteSyncDir == "" {
			remoteSyncDir = s.WorktreePath
		}
		if remoteSyncDir == "" {
			return recreateMutagenMsg{background: background, session: s, err: fmt.Errorf("session has no remote working directory (WorkingDirectory and WorktreePath are both empty)")}
		}

		target := remote.Host
		if remote.User != "" {
			target = fmt.Sprintf("%s@%s", remote.User, remote.Host)
		}

		terminalName := s.TerminalName
		if terminalName == "" {
			terminalName = filepath.Base(s.WorktreePath)
		}

		s.ID = strings.TrimSpace(s.ID)
		if s.ID == "" {
			return recreateMutagenMsg{background: background, session: s, err: fmt.Errorf("session ID is empty (%q), cannot safely create sync path", s.ID)}
		}

		syncName := "aiman-sync-" + s.ID
		tempSyncName := syncName + "-pull"

		m.log("Recreating sync %q", syncName)
		home, _ := os.UserHomeDir()
		localPath := filepath.Join(home, config.DirName, "work", s.ID)

		// Ensure the local directory exists but do NOT wipe it — two-way-safe
		// reconciles remote-only files without deleting remote content, so a
		// clean-slate delete is unnecessary and causes an empty local dir if the
		// sync hasn't completed yet.
		if err := os.MkdirAll(localPath, 0750); err != nil {
			m.log("Warning: failed to create local sync path: %v", err)
		}

		mutagenEngine := mutagen.NewEngineWithIgnores(m.cfg.SyncIgnorePatterns(), m.cfg.SyncIgnoresEnabled())

		m.log("Terminating existing syncs: %s, %s", syncName, tempSyncName)
		m.sendStatus("Terminating existing syncs...")
		terminateCtx, terminateCancel := context.WithTimeout(ctx, 10*time.Second)
		_ = exec.CommandContext(terminateCtx, "mutagen", "sync", "terminate", syncName).Run()
		terminateCancel()
		terminateCtx, terminateCancel = context.WithTimeout(ctx, 10*time.Second)
		_ = exec.CommandContext(terminateCtx, "mutagen", "sync", "terminate", tempSyncName).Run()
		terminateCancel()

		terminateCandidates := []string{
			s.MutagenSyncID,
			s.TerminalName,
			filepath.Base(s.LocalPath),
			terminalName,
		}
		terminated := map[string]bool{syncName: true, tempSyncName: true}
		for _, candidate := range terminateCandidates {
			if candidate == "" || terminated[candidate] {
				continue
			}
			terminated[candidate] = true
			terminateCtx, terminateCancel = context.WithTimeout(ctx, 10*time.Second)
			_, _ = exec.CommandContext(terminateCtx, "mutagen", "sync", "terminate", candidate).CombinedOutput()
			terminateCancel()
		}

		// Name-based termination misses syncs created under older naming
		// schemes or pointing at a previous host — terminate by label too.
		mutagenEngine.TerminateByLabel(ctx, "aiman-id", s.ID)

		// Verify nothing matching this session survived; a leftover sync
		// would collide with (or shadow) the one we are about to create.
		if syncs, listErr := mutagenEngine.ListSyncSessions(ctx); listErr == nil {
			for _, leftover := range syncs {
				if matchSyncSession(s, []domain.SyncSession{leftover}) == nil {
					continue
				}
				m.log("Terminating leftover sync %s (%s)", leftover.Name, leftover.ID)
				mutagenEngine.TerminateSync(ctx, leftover.ID)
			}
			if syncs, listErr = mutagenEngine.ListSyncSessions(ctx); listErr == nil {
				if leftover := matchSyncSession(s, syncs); leftover != nil {
					return recreateMutagenMsg{background: background, session: s, err: fmt.Errorf("stale sync %q could not be terminated; run 'mutagen sync terminate %s' manually", leftover.Name, leftover.ID)}
				}
			}
		}

		remoteSyncPath := fmt.Sprintf("%s:%s", target, remoteSyncDir)
		labels := map[string]string{"aiman-id": s.ID}

		// Start two-way-safe directly — it pulls remote-only files locally
		// without deleting remote content, making the initial one-way-replica
		// pull step unnecessary (and risky if it times out).
		m.log("Starting two-way sync: %s -> %s (session: %s)", remoteSyncPath, localPath, syncName)
		m.sendStatus("Starting new sync...")
		if err := mutagenEngine.StartSync(ctx, syncName, localPath, remoteSyncPath, labels, domain.SyncModeTwoWay); err != nil {
			return recreateMutagenMsg{background: background, session: s, err: fmt.Errorf("failed to start two-way mutagen sync: %w", err)}
		}

		// Wait for the initial sync to settle locally, then clear any sparse
		// state that would leave the mirrored worktree missing directories.
		m.normalizeLocalSyncedWorktree(ctx, mutagenEngine, syncName, localPath, 5*time.Minute, nil)

		s.LocalPath = localPath
		s.WorkingDirectory = remoteSyncDir
		s.MutagenSyncID = syncName
		return recreateMutagenMsg{session: s, background: background}
	}
}

func (m *Model) fetchBranches(repo domain.Repo) tea.Cmd {
	remote := m.selectedRemote
	return func() tea.Msg {
		ctx := context.Background()
		ctx = git.WithProgress(ctx, func(s string) {
			if m.Program != nil {
				m.Program.Send(branchesMsg{status: s})
			}
		})

		if remote.Host == "" {
			return branchesMsg{err: fmt.Errorf("no remote selected")}
		}

		mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
		if err := mgr.Connect(ctx); err != nil {
			return branchesMsg{err: fmt.Errorf("failed to connect to remote: %w", err)}
		}
		defer mgr.Close()

		gitMgr := git.NewManager(&m.cfg.Git)
		branches, err := gitMgr.ListRemoteBranches(ctx, mgr, repo)
		return branchesMsg{branches: branches, err: err}
	}
}

func (m *Model) fetchDirectories(basePath string) tea.Cmd {
	remote := m.selectedRemote
	return func() tea.Msg {
		ctx := context.Background()

		if remote.Host == "" {
			return dirsMsg{err: fmt.Errorf("no remote selected")}
		}

		mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})

		// Scan directories up to depth 3
		dirs, err := mgr.ScanDirectories(ctx, basePath, 3)
		if err != nil {
			return dirsMsg{err: err}
		}

		// Always add root as an option
		dirs = append([]string{"."}, dirs...)

		return dirsMsg{dirs: dirs, err: nil}
	}
}

func (m *Model) fetchRepoDirectories(repo *domain.Repo) tea.Cmd {
	remote := m.selectedRemote
	return func() tea.Msg {
		ctx := context.Background()
		ctx = git.WithProgress(ctx, func(s string) {
			if m.Program != nil {
				m.Program.Send(dirsMsg{status: s})
			}
		})

		if remote.Host == "" {
			return dirsMsg{err: fmt.Errorf("no remote selected")}
		}

		mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
		if err := mgr.Connect(ctx); err != nil {
			return dirsMsg{err: fmt.Errorf("failed to connect to remote: %w", err)}
		}

		var repoPath string
		if repo != nil && repo.Name != "" && repo.Name != "No Repository" {
			gitMgr := git.NewManager(&m.cfg.Git)
			if err := gitMgr.EnsureHealthyRepo(ctx, mgr, *repo); err != nil {
				return dirsMsg{err: fmt.Errorf("repository health check failed: %w", err)}
			}
			repoName := extractRepoName(repo.Name)
			cleanRoot := strings.TrimRight(remote.Root, "/")
			if strings.HasSuffix(cleanRoot, "/"+repoName) || cleanRoot == repoName {
				repoPath = cleanRoot
			} else {
				repoPath = fmt.Sprintf("%s/%s", cleanRoot, repoName)
			}
		} else {
			// No repository, scan from remote root
			repoPath = remote.Root
		}

		return m.fetchDirectories(repoPath)()
	}
}

func (m *Model) sendStatus(msg string) {
	if m.Program != nil {
		m.Program.Send(sessionCreateMsg{status: msg})
	}
}

// sendStatusFor is sendStatus correlated to a background operation, so the
// progress line lands on that operation's placeholder row instead of the
// blocking loading screen.
func (m *Model) sendStatusFor(placeholderID, msg string) {
	if m.Program != nil {
		m.Program.Send(sessionCreateMsg{status: msg, placeholderID: placeholderID})
	}
}

func (m *Model) fetchAgents() tea.Cmd {
	remote := m.selectedRemote
	return func() tea.Msg {
		if remote.Host == "" {
			return agent.ScanAgentsMsg{Err: fmt.Errorf("no remote selected")}
		}

		mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
		scanner := agent.NewScanner(mgr)
		return agent.ScanCmd(scanner)()
	}
}

func (m *Model) creationInputs(placeholderID string) (domain.SessionConfig, config.Remote) {
	if cs, ok := m.creatingSessions[placeholderID]; ok {
		return cs.cfg, cs.remote
	}
	return m.sessionCfg, m.selectedRemote
}

func (m *Model) createSession(placeholderID string) tea.Cmd {
	// Resolve the active remote at dispatch time (before goroutine runs)
	sessionCfg, remote := m.creationInputs(placeholderID)
	if remote.Host != "" {
		sessionCfg.SSHManager = ssh.NewManager(ssh.Config{
			Host: remote.Host,
			User: remote.User,
			Root: remote.Root,
		})
		sessionCfg.RemoteHost = remote.Host
	}

	ctx, cancel := context.WithCancel(context.Background())
	if cs, ok := m.creatingSessions[placeholderID]; ok {
		if cs.cancel != nil {
			cs.cancel()
		}
		cs.cancel = cancel
	}

	return func() tea.Msg {
		defer cancel()
		// Time every phase the flow already reports. Session creation spans SSH,
		// git, the terminal and mutagen, so without this a "it took ages" report leaves
		// nothing to point at; the log now names the phase and its duration.
		phases := newPhaseTimer()
		sendStatus := func(s string) {
			phases.mark(s)
			if m.Program != nil {
				m.Program.Send(sessionCreateMsg{status: s, placeholderID: placeholderID})
			}
		}
		defer func() { phases.finish(m.logPersistent) }()

		ctx = git.WithProgress(ctx, sendStatus)

		if mgr, ok := sessionCfg.SSHManager.(*ssh.Manager); ok {
			sendStatus("Ensuring agent API...")
			if err := m.ensureRemoteServer(ctx, mgr); err != nil {
				m.log("ensure agent API: %v", err)
			}
		}

		if mustCreateRemotely(sessionCfg) {
			return m.createReviewRemotely(ctx, sessionCfg, placeholderID, sendStatus)
		}

		// Hand the whole create to the remote when it can take it: serve builds
		// its own FlowManager over a local executor, and the flow is not tied to
		// the connection that asked for it, so aiman can be closed the moment
		// this returns — or before. The local flow below is the fallback for a
		// remote with no serve running, and for sessions carrying state that only
		// exists on this machine.
		if mgr, ok := sessionCfg.SSHManager.(*ssh.Manager); ok {
			if handoff, why := canCreateRemotely(sessionCfg); !handoff {
				m.log("creating locally: %s", why)
			} else if !usecase.ServeAvailable(ctx, mgr) {
				m.log("creating locally: no agent API on %s", sessionCfg.RemoteHost)
			} else {
				sendStatus("Handing creation to the remote...")
				session, rerr := createSessionRemotely(ctx, mgr, sessionCfg, sessionCfg.RemoteHost)
				if rerr != nil && isPreferredAgentChoice(sessionCfg.Agent) {
					// Only serve can pick from agents.preferred, so its refusal
					// is the answer; a local create has no agent to run.
					m.logPersistent("remote create failed for branch %q: %v", sessionCfg.Branch, rerr)
					return sessionCreateMsg{err: rerr, placeholderID: placeholderID}
				}
				var refused *usecase.RemoteCreateRefused
				switch {
				case rerr != nil && !errors.As(rerr, &refused):
					// No answer from serve: it may still be creating (a large
					// clone takes minutes). A local create now would work in the
					// same clone at the same time.
					m.logPersistent("remote create for branch %q got no answer: %v", sessionCfg.Branch, rerr)
					return sessionCreateMsg{err: rerr, placeholderID: placeholderID}
				case rerr != nil:
					// Fall through to the local flow: a remote that refused the
					// request has created nothing, so retrying locally is safe.
					m.logPersistent("remote create failed for branch %q, falling back to local: %v",
						sessionCfg.Branch, rerr)
				default:
					m.logPersistent("remote created session %s (%s) on %s; sync and credentials reconcile locally",
						session.TerminalName, session.ID, sessionCfg.RemoteHost)
					if m.db != nil {
						session.UpdatedAt = time.Now()
						if serr := m.db.Save(ctx, session); serr != nil {
							m.logPersistent("failed to save remotely-created session %s: %v", session.ID, serr)
						}
					}
					return sessionCreateMsg{session: *session, placeholderID: placeholderID}
				}
			}
		}

		if isPreferredAgentChoice(sessionCfg.Agent) {
			return sessionCreateMsg{err: errPreferredNeedsServe, placeholderID: placeholderID}
		}

		// Use FlowManager to create the session
		sendStatus("Creating session...")
		session, err := m.flowManager.CreateSession(ctx, sessionCfg)
		if err != nil {
			// Persisted, not just shown: by the time anyone asks why a session
			// never appeared, the toast is long gone and aiman may have exited.
			m.logPersistent("CreateSession failed for branch %q: %v", sessionCfg.Branch, err)
			return sessionCreateMsg{err: err, placeholderID: placeholderID}
		}
		m.logPersistent("worktree and terminal ready: terminal=%q id=%s", session.TerminalName, session.ID)

		session.ID = strings.TrimSpace(session.ID)
		if session.ID == "" {
			m.logPersistent("session ID empty after CreateSession for branch %q; not saving", sessionCfg.Branch)
			return sessionCreateMsg{err: fmt.Errorf("session ID is empty (%q), cannot save the session", session.ID), placeholderID: placeholderID}
		}

		// Tag the session with the remote it was created on
		session.RemoteHost = sessionCfg.RemoteHost

		// File sync is opt-in: ctrl+y creates the mutagen session when the
		// operator wants a local mirror.

		// Save to DB — stamp UpdatedAt so new/restarted sessions sort to top.
		// A session that reaches this point but is never saved still exists on the
		// remote, carrying its aiman-id, so discovery adopts it on the next launch.
		if m.db != nil {
			session.UpdatedAt = time.Now()
			if err := m.db.Save(ctx, session); err != nil {
				m.logPersistent("failed to save session %s (%s): %v", session.TerminalName, session.ID, err)
			} else {
				m.logPersistent("saved session %s (%s) sync=%q", session.TerminalName, session.ID, session.MutagenSyncID)
			}
		}

		if mgr, ok := sessionCfg.SSHManager.(*ssh.Manager); ok {
			regCtx, regCancel := context.WithTimeout(ctx, registerTimeout)
			_, err := usecase.RegisterSessionsOnRemote(regCtx, mgr, []domain.Session{*session})
			regCancel()
			if err != nil {
				m.logPersistent("register session %s with serve failed: %v", session.ID, err)
			}
		}

		return sessionCreateMsg{session: *session, placeholderID: placeholderID}
	}
}

// handleBackgroundCreateMsg processes progress/result messages from a
// background session creation, identified by its placeholder ID.
func (m *Model) handleBackgroundCreateMsg(msg sessionCreateMsg) (tea.Model, tea.Cmd) {
	cs, ok := m.creatingSessions[msg.placeholderID]
	if !ok && msg.placeholderID == "" && msg.session.ID != "" && msg.status == "" {
		// Finished messages must clear tracking even when placeholderID is empty.
		cs, ok = m.creatingSessions[msg.session.ID]
		if ok {
			msg.placeholderID = msg.session.ID
		}
	}
	if !ok {
		// Placeholder was dismissed/canceled. If the session finished anyway,
		// still surface it in the list so the user doesn't lose a live session.
		if msg.err == nil && msg.status == "" && msg.session.ID != "" {
			m.allSessions = upsertSessionReplacing(m.allSessions, msg.placeholderID, msg.session)
			m.applyRemoteFilter()
		}
		return m, nil
	}

	if msg.status != "" {
		cs.addStep(msg.status)
		return m, nil
	}

	if msg.err != nil {
		if strings.Contains(msg.err.Error(), "WORKTREE_EXISTS") {
			// Auto-resolve WORKTREE_EXISTS based on active sessions
			// A workspace create cannot attach to an existing worktree, so
			// it always moves to a free suffix.
			isUsed := len(cs.cfg.Workspace) > 0 || m.branchInUse(cs, cs.cfg.Branch, msg.placeholderID)

			if !isUsed {
				// No session is actively using it. Automatically recycle it.
				m.sessionCfg.AttachExisting = true
				cs.cfg.AttachExisting = true
				return m, m.createSession(msg.placeholderID)
			} else {
				// An active session is using it. Create another worktree with a suffix.
				suffix := 1
				for {
					newBranch := fmt.Sprintf("%s-%d", cs.cfg.Branch, suffix)
					if !m.branchInUse(cs, newBranch, msg.placeholderID) {
						m.sessionCfg.BaseBranch = cs.cfg.Branch
						cs.cfg.BaseBranch = cs.cfg.Branch
						m.sessionCfg.Branch = newBranch
						cs.cfg.Branch = newBranch
						m.sessionCfg.AttachExisting = false
						cs.cfg.AttachExisting = false
						// Update the placeholder so the list shows the suffixed name while creating.
						cs.placeholder.Branch = newBranch
						cs.placeholder.TerminalName = domain.TerminalNameFromBranch(newBranch)
						for i, s := range m.allSessions {
							if s.ID == msg.placeholderID {
								m.allSessions[i] = cs.placeholder
								break
							}
						}
						m.applyRemoteFilter()
						return m, m.createSession(msg.placeholderID)
					}
					suffix++
				}
			}
		}
		cs.failed = true
		cs.errMsg = msg.err.Error()
		cs.placeholder.Status = domain.SessionStatusError
		for i, s := range m.allSessions {
			if s.ID == msg.placeholderID {
				m.allSessions[i] = cs.placeholder
				break
			}
		}
		m.applyRemoteFilter()
		return m, nil
	}

	// Success: swap the placeholder for the real session.
	selectedWasPlaceholder := false
	if sel := m.list.SelectedItem(); sel != nil {
		if si, isItem := sel.(item); isItem && si.session.ID == msg.placeholderID {
			selectedWasPlaceholder = true
		}
	}
	live := msg.session
	if cs.placeholder.Name != "" && live.Name == "" {
		live.Name = cs.placeholder.Name
	}
	if cs.placeholder.Group != "" {
		live.Group = cs.placeholder.Group
	}
	delete(m.creatingSessions, msg.placeholderID)
	m.allSessions = upsertSessionReplacing(m.allSessions, msg.placeholderID, live)
	if m.db != nil && live.ID != "" && !domain.IsEphemeralSessionID(live.ID) {
		_ = m.db.Save(context.Background(), &live)
	}
	msg.session = live
	m.applyRemoteFilter()

	var toastCmd tea.Cmd
	if msg.warning != "" {
		toastCmd = m.showToast("⚠️  "+msg.warning, true, 8*time.Second)
	} else {
		toastCmd = m.showToast(fmt.Sprintf("✅ Session %s is ready", msg.session.TerminalName), false, 5*time.Second)
	}

	cmds := []tea.Cmd{toastCmd, checkSyncHealth(m.cfg, append([]domain.Session(nil), m.allSessions...))}
	if selectedWasPlaceholder {
		// Follow the placeholder to the real session (the list was re-sorted).
		items := m.list.Items()
		for i, it := range items {
			if si, isItem := it.(item); isItem && si.session.ID == msg.session.ID {
				m.list.Select(i)
				break
			}
		}
		m.activeSession = previewKey(msg.session)
		m.paneOutput = "Loading..."
		m.setPreviewContent()
		cmds = append(cmds, m.queuePreview(msg.session), m.fetchGitStatus(msg.session, fetchForeground))
	}
	return m, tea.Batch(cmds...)
}

// terminateDeleteTimeout bounds one remote delete during teardown. A worktree
// can hold tens of thousands of files, more than the default SSH limit allows.
const terminateDeleteTimeout = 5 * time.Minute

func (m *Model) runTerminateStepCmd(s domain.Session, forced bool, index int) tea.Cmd {
	return func() tea.Msg {
		return terminateStepMsg{sessionID: s.ID, index: index, err: m.runTerminateStep(index, s, forced)}
	}
}

// runTerminateStep performs one step of session teardown. The steps are ordered so that
// nothing destructive runs before the session has been detached: sync first, then the
// terminal, then the worktree, then local files, credentials, and finally the database row.
//
// A forced termination inserts a "discard local changes" step at index 1 and shifts the
// rest down by one, which is why the index is remapped before dispatch.
func (m *Model) runTerminateStep(index int, s domain.Session, forced bool) error {
	if m.viaServe(s) {
		return m.runWorkspaceTerminateStep(index, s, forced)
	}
	ctx := context.Background()

	if index == 0 {
		return m.terminateSaveContext(ctx, s)
	}
	if index == 1 {
		return m.terminateStopSync(ctx, s)
	}

	effectiveIndex := index - 1
	if forced {
		if index == 2 {
			return m.terminateDiscardChanges(ctx, s)
		}
		effectiveIndex--
	}

	switch effectiveIndex {
	case 1:
		return m.terminateStopTerminal(ctx, s)
	case 2:
		// Stop agent process: stopping the terminal already did this.
		return nil
	case 3:
		return m.terminateRemoveWorktree(ctx, s)
	case 4:
		return m.terminateRemoveLocalFiles(s)
	case 5:
		return m.terminateCleanCredentials(ctx, s)
	case 6:
		return m.terminateDeleteRecord(ctx, s)
	default:
		return nil
	}
}

// terminateSaveContext keeps the session's pane before anything destroys it.
//
// It runs first for the obvious reason: killing the terminal is step two, and
// after that the pane is gone for good. The snapshot skips AI summarisation —
// teardown must not wait on a model — so it preserves the transcript rather
// than an interpretation of it. The archive flow is still the way to get a
// summarised snapshot.
//
// Before the snapshot it asks serve for the forget handover, while the
// worktree still exists; serve's own forget handover comes after the worktree
// is removed and cannot write the file.
//
// Every failure here is a skip, never an error: a session being torn down is
// one the user has already finished with, and refusing to remove it because its
// pane could not be read would be the worse outcome.
func (m *Model) terminateSaveContext(ctx context.Context, s domain.Session) error {
	remote, ok := resolveRemote(m.cfg, s)
	if !ok {
		return skipReason("no context saved (no remote configured)")
	}
	m.writeForgetHandover(ctx, remote, s)
	return m.terminateSnapshotPane(ctx, s)
}

// terminateSnapshotPane saves the session's pane as a snapshot. Every failure
// is a skip, for the reason terminateSaveContext gives.
func (m *Model) terminateSnapshotPane(ctx context.Context, s domain.Session) error {
	remote, ok := resolveRemote(m.cfg, s)
	if !ok {
		return skipReason("no context saved (no remote configured)")
	}
	if m.snapshotManager == nil {
		return skipReason("no context saved (snapshots unavailable)")
	}
	mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
	captureCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	rawPane, err := usecase.CaptureSessionPane(captureCtx, mgr, s)
	if err != nil {
		m.log("Skipping context save for %s: capture pane: %v", s.ID, err)
		return skipReason("no context saved (pane unreadable)")
	}
	snap, err := m.snapshotManager.SavePaneSnapshot(ctx, &s, rawPane)
	if errors.Is(err, usecase.ErrNothingToSnapshot) {
		return skipReason("no context saved (pane was empty)")
	}
	if err != nil {
		m.log("Skipping context save for %s: %v", s.ID, err)
		return skipReason("no context saved (" + err.Error() + ")")
	}
	m.log("Saved context snapshot %s for session %s", snap.ID, s.ID)
	return nil
}

// writeForgetHandover is best effort and capped at 20s: a failure is logged
// and teardown carries on.
func (m *Model) writeForgetHandover(ctx context.Context, remote config.Remote, s domain.Session) {
	if s.ID == "" || domain.IsEphemeralSessionID(s.ID) {
		return
	}
	dial := m.handoverDial
	if dial == nil {
		dial = dialRemoteSSH
	}
	writeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := usecase.WriteHandoverOnRemote(writeCtx, dial(remote), s.ID, "forget"); err != nil {
		m.log("Skipping forget handover for %s: %v", s.ID, err)
	}
}

// terminateStopSync stops the mutagen session for s, trying every name it might have been
// registered under. Not finding one is success: it may already have been cleaned up.
func (m *Model) terminateStopSync(ctx context.Context, s domain.Session) error {
	// Build a list of candidate names to try. The canonical name is
	// "aiman-sync-{session-id}" but older sessions or DB rows may store
	// the mutagen UUID, the terminal name, or nothing at all.
	var candidates []string
	if s.ID != "" {
		candidates = append(candidates, "aiman-sync-"+s.ID)
	}
	if s.MutagenSyncID != "" {
		candidates = append(candidates, s.MutagenSyncID)
	}
	if s.TerminalName != "" {
		candidates = append(candidates, s.TerminalName)
	}
	if s.LocalPath != "" {
		candidates = append(candidates, filepath.Base(s.LocalPath))
	}

	tried := map[string]bool{}
	for _, name := range candidates {
		if name == "" || tried[name] {
			continue
		}
		tried[name] = true
		cmd := exec.CommandContext(ctx, "mutagen", "sync", "terminate", name) // #nosec G204
		if _, err := cmd.CombinedOutput(); err == nil {
			return nil // successfully terminated
		}
	}
	// Also try terminating by label if we have a session ID.
	if s.ID != "" {
		cmd := exec.CommandContext(ctx, "mutagen", "sync", "terminate", "--label-selector", "aiman-id="+s.ID) // #nosec G204
		if _, err := cmd.CombinedOutput(); err == nil {
			return nil
		}
	}
	// Not finding a sync is fine — it may have been cleaned up already.
	return nil
}

// terminateDiscardChanges throws away uncommitted work in the worktree, used only when the
// user has explicitly confirmed a forced termination.
func (m *Model) terminateDiscardChanges(ctx context.Context, s domain.Session) error {
	// Forced discard
	if s.WorktreePath == "" {
		return nil
	}
	remote, ok := resolveRemote(m.cfg, s)
	if !ok {
		return nil
	}
	mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})

	// Safety: never reset/clean the main repository itself.
	gitDirOut, _ := mgr.Execute(ctx, fmt.Sprintf("git -C %s rev-parse --git-dir 2>/dev/null || echo NOT_GIT", shellx.Quote(s.WorktreePath)))
	if strings.TrimSpace(gitDirOut) == ".git" {
		m.log("Skipping forced discard in %s — it is the main git repository", s.WorktreePath)
		return skipReason(fmt.Sprintf("changes in %s left intact (main repository)", s.WorktreePath))
	}

	_, err := mgr.ExecuteWithTimeout(ctx, "bash -c "+shellx.Quote(fmt.Sprintf("git -C %s reset --hard HEAD && git -C %s clean -fd", shellx.Quote(s.WorktreePath), shellx.Quote(s.WorktreePath))), terminateDeleteTimeout)
	return err
}

// terminateStopTerminal stops the session's PTY. A legacy tmux session is the
// user's to stop: the confirm dialog showed the command, and aiman never runs
// tmux.
func (m *Model) terminateStopTerminal(ctx context.Context, s domain.Session) error {
	if s.IsLegacyTmux() {
		return skipReason(legacyTmuxTerminateSkip)
	}
	if s.ID == "" {
		return nil
	}
	remote, ok := resolveRemote(m.cfg, s)
	if !ok {
		return nil
	}
	mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
	err := usecase.TerminateSessionTerminal(ctx, mgr, s)
	return err
}

// terminateRemoveWorktree deletes the session's worktree, refusing to touch the remote root
// or a main repository.
func (m *Model) terminateRemoveWorktree(ctx context.Context, s domain.Session) error {
	if s.WorktreePath == "" || s.RepoName == "" {
		// Ad-hoc sessions have no worktree; skip removal.
		return nil
	}
	// Sessions routinely share a worktree — a child created by an in-pane agent
	// usually works in its parent's tree — so removing it on one session's
	// teardown would pull the directory out from under a live sibling.
	if other, shared := m.worktreeStillInUse(s); shared {
		m.log("Skipping worktree removal for %s: %s is still used by %s", s.ID, s.WorktreePath, other)
		return skipReason(fmt.Sprintf("worktree %s left in place (still used by %s)", s.WorktreePath, other))
	}
	remote, ok := resolveRemote(m.cfg, s)
	if !ok {
		return nil
	}

	// Legacy ad-hoc sessions stored WorktreePath = remote root.
	// Silently skip directory removal — we must never rm -rf the root.
	cleanWorktreeEarly := path.Clean(s.WorktreePath)
	cleanRootEarly := path.Clean(remote.Root)
	if cleanWorktreeEarly == cleanRootEarly || cleanWorktreeEarly == "/" || cleanWorktreeEarly == "." {
		m.log("Skipping worktree removal for legacy ad-hoc session: WorktreePath %q is the remote root", s.WorktreePath)
		return nil
	}

	mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})

	repoName := extractRepoName(s.RepoName)
	mainRepoPath := fmt.Sprintf("%s/%s", remote.Root, repoName)

	// Safety: never delete the main repository itself or the remote root.
	// First apply path.Clean-based checks that work without a remote round-trip
	// and that handle `../` components embedded in stored paths.
	cleanWorktree := path.Clean(s.WorktreePath)
	cleanRoot := path.Clean(remote.Root)
	cleanMain := path.Clean(mainRepoPath)
	switch {
	case cleanWorktree == "/" || cleanWorktree == ".":
		m.log("Skipping worktree removal: %s is a filesystem root or dot path", s.WorktreePath)
		return skipReason(fmt.Sprintf("worktree %s left in place (unsafe path)", s.WorktreePath))
	case cleanWorktree == cleanRoot:
		m.log("Skipping worktree removal: %s equals remote root %s", s.WorktreePath, remote.Root)
		return skipReason(fmt.Sprintf("worktree %s left in place (remote root)", s.WorktreePath))
	case cleanWorktree == cleanMain:
		m.log("Skipping worktree removal: %s equals main repository %s", s.WorktreePath, mainRepoPath)
		return skipReason(fmt.Sprintf("repository %s left in place (main repository)", s.WorktreePath))
	case !strings.HasPrefix(cleanWorktree, cleanRoot+"/"):
		// The cleaned path does not sit strictly inside the configured remote root.
		// This catches mis-stored paths and any remaining `..` traversals.
		m.log("Skipping worktree removal: %s is not strictly inside remote root %s", s.WorktreePath, remote.Root)
		return skipReason(fmt.Sprintf("worktree %s left in place (outside remote root)", s.WorktreePath))
	}

	// Secondary check: resolve both paths on the remote to catch symlinks.
	resolvedWorktree, resolveErr := mgr.Execute(ctx, fmt.Sprintf("readlink -f %s 2>/dev/null || realpath %s 2>/dev/null || echo %s", shellx.Quote(s.WorktreePath), shellx.Quote(s.WorktreePath), shellx.Quote(s.WorktreePath)))
	resolvedMain, resolveMainErr := mgr.Execute(ctx, fmt.Sprintf("readlink -f %s 2>/dev/null || realpath %s 2>/dev/null || echo %s", shellx.Quote(mainRepoPath), shellx.Quote(mainRepoPath), shellx.Quote(mainRepoPath)))

	if resolveErr == nil && resolveMainErr == nil {
		cleanResolvedWT := path.Clean(strings.TrimSpace(resolvedWorktree))
		cleanResolvedMain := path.Clean(strings.TrimSpace(resolvedMain))
		if cleanResolvedWT == cleanResolvedMain || cleanResolvedWT == cleanRoot || cleanResolvedWT == "/" {
			m.log("Skipping worktree removal: %s resolves to unsafe path %s", s.WorktreePath, cleanResolvedWT)
			return skipReason(fmt.Sprintf("worktree %s left in place (resolves to unsafe path)", s.WorktreePath))
		}
	}

	// Definitive safety check: ask git whether this path is the main repository.
	// git rev-parse --git-dir returns ".git" (relative) for main repos and an
	// absolute path containing "/worktrees/" for linked worktrees. This is reliable
	// regardless of how mainRepoPath was computed from config.
	gitDirOut, _ := mgr.Execute(ctx, fmt.Sprintf("git -C %s rev-parse --git-dir 2>/dev/null || echo NOT_GIT", shellx.Quote(s.WorktreePath)))
	gitDir := strings.TrimSpace(gitDirOut)
	if gitDir == ".git" {
		m.log("Skipping worktree removal: git identifies %s as a main repository", s.WorktreePath)
		return skipReason(fmt.Sprintf("repository %s left in place (main repository)", s.WorktreePath))
	}

	// Derive the real main repo path from git metadata — the config-computed path can be
	// wrong when repos live in a subdirectory that isn't reflected in remote.Root.
	// git rev-parse --git-common-dir returns ".git" (relative) for the main worktree and
	// an absolute path like "/path/to/repo/.git" for linked worktrees.
	gitCommonDirOut, _ := mgr.Execute(ctx, fmt.Sprintf("git -C %s rev-parse --git-common-dir 2>/dev/null || echo NOT_GIT", shellx.Quote(s.WorktreePath)))
	gitCommonDir := strings.TrimSpace(gitCommonDirOut)
	if path.IsAbs(gitCommonDir) && strings.HasSuffix(gitCommonDir, "/.git") {
		derived := path.Dir(gitCommonDir)
		m.log("Derived main repo path from git metadata: %s (was: %s)", derived, mainRepoPath)
		mainRepoPath = derived
	}

	m.log("Terminating session: removing worktree %s", s.WorktreePath)

	// Unlock the worktree before removal — a stale lock file prevents git from pruning it.
	_, _ = mgr.Execute(ctx, fmt.Sprintf("git -C %s worktree unlock %s 2>/dev/null || true", shellx.Quote(mainRepoPath), shellx.Quote(s.WorktreePath)))

	// Try to remove via git worktree (needs to run from main repo).
	// git itself refuses to remove the main worktree, providing an extra layer of safety.
	out, err := mgr.ExecuteWithTimeout(ctx, "bash -c "+shellx.Quote(fmt.Sprintf("git -C %s worktree remove --force %s", shellx.Quote(mainRepoPath), shellx.Quote(s.WorktreePath))), terminateDeleteTimeout)
	if err != nil {
		m.log("Warning: git worktree remove failed: %v, output: %s", err, out)
	}

	// Force remove the directory regardless (worktree remove might fail if corrupted).
	// Use the resolved path (with `..` eliminated) rather than the raw stored path.
	rmPath := strings.TrimSpace(resolvedWorktree)
	if resolveErr != nil || rmPath == "" {
		rmPath = cleanWorktree
	}
	out, err = mgr.ExecuteWithTimeout(ctx, fmt.Sprintf("rm -rf %s", shellx.Quote(rmPath)), terminateDeleteTimeout)
	if err != nil {
		m.log("Error: rm -rf worktree failed: %v, output: %s", err, out)
	}

	// Always prune stale metadata from the main repo after deletion. This ensures git's
	// bookkeeping is clean so future `git worktree add` for the same branch succeeds.
	if pruneOut, pruneErr := mgr.Execute(ctx, "bash -c "+shellx.Quote(fmt.Sprintf("git -C %s worktree prune --expire=now 2>&1 || true", shellx.Quote(mainRepoPath)))); pruneErr != nil {
		m.log("Warning: git worktree prune failed: %v, output: %s", pruneErr, pruneOut)
	} else {
		m.log("git worktree prune completed: %s", pruneOut)
	}

	return err
}

func (m *Model) terminateRemoveLocalFiles(s domain.Session) error {
	if s.LocalPath == "" {
		return nil
	}
	return os.RemoveAll(s.LocalPath)
}

func (m *Model) terminateCleanCredentials(ctx context.Context, s domain.Session) error {
	if s.RemoteHost == "" {
		return nil
	}
	remote, ok := resolveRemote(m.cfg, s)
	if !ok {
		return nil
	}
	mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
	// Remove legacy per-session directory (older releases)
	if err := awsdelegation.RemoveSessionCredentialFiles(ctx, mgr, s.ID); err != nil {
		return err
	}
	return nil
}

func (m *Model) terminateDeleteRecord(ctx context.Context, s domain.Session) error {
	if s.ID == "" {
		return nil
	}
	// serve keeps its own database and the dashboard rebuilds its list from
	// serve's live stream, so deleting only the local row let the session
	// reappear on the next poll. The remote is forgotten first: leaving the
	// local row in place is what makes a failure here visible and retryable.
	if remote, ok := resolveRemote(m.cfg, s); ok {
		mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
		if err := usecase.ForgetSessionOnRemote(ctx, mgr, s.ID); err != nil {
			return err
		}
	}
	if m.db != nil {
		return m.db.Delete(ctx, s.ID)
	}
	return nil
}

func extractRepoName(fullName string) string {
	// Extract just the repo name from "org/repo" format
	parts := strings.Split(fullName, "/")
	if len(parts) > 1 {
		return parts[len(parts)-1]
	}
	return fullName
}

func (m *Model) Init() tea.Cmd {
	m.initialLoad = true
	var toast tea.Cmd
	if text := startupNotice(m.cfg, m.allSessions); text != "" {
		toast = m.showToast(text, true, 15*time.Second)
	}
	return tea.Batch(
		toast,
		tickPane(),
		tickGit(),
		tickSyncHealth(),
		checkSyncHealth(m.cfg, append([]domain.Session(nil), m.allSessions...)),
		tickAWSCredExpiry(),
		pollAWSCredExpiryCmd(m.cfg),
		tickAWSCredTable(),
		checkGitHubRelease(),
		m.fetchOverviewStatusAll(),
		m.fetchFeedAll(),
	)
}

func (m *Model) log(format string, args ...interface{}) {
	msg := fmt.Sprintf("[%s] %s", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
	m.consoleLog = append(m.consoleLog, msg)
	// Keep only last 100 messages
	if len(m.consoleLog) > 100 {
		m.consoleLog = m.consoleLog[len(m.consoleLog)-100:]
	}
	if debuglog.Enabled() {
		_ = debuglog.Write(msg + "\n")
	}
}

// logPersistent records a line in the in-app console and in the debug log file.
//
// m.log alone keeps the line in memory, so it dies with the process — which is
// exactly when a post-mortem needs it. Anything worth reading after aiman has
// exited (session-create timings, the reason a create failed) goes through here.
func (m *Model) logPersistent(format string, args ...interface{}) {
	msg := fmt.Sprintf(format, args...)
	m.log("%s", msg)
	_ = appendDebugLog(fmt.Sprintf("[create %s] %s\n", time.Now().Format("15:04:05.000"), msg))
}

func appendDebugLog(line string) error {
	return debuglog.Write(line)
}

// wrapLines wraps each log line to width and joins them with newlines.
func wrapLines(lines []string, width int) string {
	if width <= 0 {
		return strings.Join(lines, "\n")
	}
	var sb strings.Builder
	for i, line := range lines {
		if i > 0 {
			sb.WriteByte('\n')
		}
		for len(line) > width {
			// Try to break at the last space before width
			cut := width
			if idx := strings.LastIndex(line[:width], " "); idx > 0 {
				cut = idx + 1
			}
			sb.WriteString(line[:cut])
			sb.WriteByte('\n')
			line = line[cut:]
		}
		sb.WriteString(line)
	}
	return sb.String()
}

func (m *Model) renderWithConsole(baseView string) string {
	consoleHeight := m.height / 3
	if consoleHeight < 5 {
		consoleHeight = 5
	}
	if consoleHeight > 20 {
		consoleHeight = 20
	}

	// Update viewport content without losing scroll position.
	// If already at the bottom, follow new content; otherwise stay put.
	atBottom := m.consoleViewport.AtBottom()
	yOffset := m.consoleViewport.YOffset()
	m.consoleViewport.SetContent(wrapLines(m.consoleLog, m.consoleViewport.Width()))
	if atBottom {
		m.consoleViewport.GotoBottom()
	} else {
		m.consoleViewport.SetYOffset(yOffset)
	}

	// Build console content
	consoleStyle := lipgloss.NewStyle().
		Border(lipgloss.NormalBorder(), true, false, false, false).
		BorderForeground(lipgloss.Color("240")).
		Padding(0, 1).
		Width(m.width - 4)

	var consoleContent strings.Builder
	consoleContent.WriteString(activeStyle.Render("Debug Console") + " (` to close, ↑↓ to scroll)\n\n")
	consoleContent.WriteString(m.consoleViewport.View())

	consoleBox := consoleStyle.Render(consoleContent.String())

	// Split baseView into lines
	baseLines := strings.Split(baseView, "\n")

	// Truncate base view to make room for console
	maxBaseLines := m.height - consoleHeight - 2
	if len(baseLines) > maxBaseLines {
		baseLines = baseLines[:maxBaseLines]
	}

	return strings.Join(baseLines, "\n") + "\n" + consoleBox
}

func (m *Model) SetSize(width, height int) {
	m.width = width
	m.height = height
	h, v := docStyle.GetFrameSize()

	// sessionChrome is the rows around the panes. The long key list adds one
	// when it wraps, and the panes give that row up.
	m.applySessionChrome()

	m.menu.SetSize(width-h, height-v)
	m.remotes.list.SetSize(width-h-4, height-v-6)
	m.remotes.width = width
	m.remotes.height = height

	// Viewport takes up the bottom part of the main panel
	if m.hasLoadedPane() {
		y := m.viewport.YOffset()
		m.setPreviewContent()
		if m.previewFollowing {
			m.viewport.GotoBottom()
		} else {
			m.viewport.SetYOffset(y)
		}
	}

	if m.issuePicker.list.Title != "" {
		m.issuePicker.SetSize(width, height)
	}

	if m.agentPicker.list.Title != "" {
		m.agentPicker.SetSize(width, height)
	}

	m.summary.SetSize(width, height)

	m.triggerDetailsVP.SetWidth(width - 12)
	m.triggerDetailsVP.SetHeight(height - 12)
}

// applySessionChrome sizes the session list and the preview for the current
// footer. `?` calls this on its own: the other lists are not part of that row.
func (m *Model) applySessionChrome() {
	h, v := docStyle.GetFrameSize()
	mainHeight := m.height - v - m.sessionChrome()
	m.list.SetSize(m.width/3-h, mainHeight)
	m.viewport.SetWidth(m.mainContentWidth())
	// No selected session has no detail to measure. The constant is only
	// that fallback. A selected session gives the preview whatever the
	// column has left after the detail, and the detail is clipped to fit.
	const a1DetailBudget = 16
	height := m.previewHeight(mainHeight, a1DetailBudget)
	if it, ok := m.selectedSessionItem(); ok {
		_, height = m.fitSessionColumn(it, m.mainContentWidth(), m.snapshotToastBlock(), mainHeight)
	}
	m.viewport.SetHeight(height)
	if m.transcriptZoomActive() {
		m.applyZoomChrome()
	}
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	// Global window size handling
	if msg, ok := msg.(tea.WindowSizeMsg); ok {
		m.SetSize(msg.Width, msg.Height)
		if it, ok := m.selectedSessionItem(); ok && !m.skipSessionPolling(it.session.ID) {
			if fit := m.schedulePreviewFit(it.session); fit != nil {
				cmds = append(cmds, fit)
			}
		}

		// Propagate to sub-models
		var subCmd tea.Cmd
		var tm tea.Model

		tm, subCmd = m.remotes.Update(msg)
		m.remotes = tm.(RemotesModel)
		cmds = append(cmds, subCmd)

		tm, subCmd = m.setup.Update(msg)
		m.setup = tm.(SetupModel)
		cmds = append(cmds, subCmd)

		m.gitSetup.SetSize(msg.Width, msg.Height)
	}

	// Global viewState handling (e.g. from tea.Tick)
	if s, ok := msg.(viewState); ok {
		m.state = s
		return m, nil
	}

	// Preview-fit messages are handled globally: the debounce timer can land
	// while the user is in a menu or a wizard, and a dropped tick would leave
	// the timer marked as armed forever, so no session would ever be fitted
	// again.
	switch msg := msg.(type) {
	case previewRefreshMsg:
		// Handled globally: leaving the session list must still clear previewBusy,
		// or the next poll never starts.
		return m, m.applyPreviewRefresh(msg)
	case transcriptPageMsg:
		// Handled globally: a dropped reply would leave its fetch in flight.
		return m, m.applyTranscriptPage(msg)
	case zoomPromptSentMsg:
		return m, m.applyZoomPromptSent(msg)
	case zoomKeysSentMsg:
		return m, m.applyZoomKeysSent(msg)
	case transcriptSubTranscriptMsg, transcriptSubProcessMsg, transcriptSubPollMsg, transcriptItemMsg:
		// Handled globally: a process poll must stop or go on off the page.
		return m, m.applyTranscriptSubMsg(msg)
	case sessionsRegisteredMsg:
		m.applySessionsRegistered(msg)
		return m, nil
	case sessionEventMsg:
		// Handled globally: the stream must keep being consumed whatever screen
		// the user is on, or one unread event stalls it permanently.
		return m, m.applySessionEvent(msg)
	case sessionStreamEndedMsg:
		return m, m.applyStreamEnded(msg)
	case sessionStreamRetryMsg:
		if remote, ok := remoteByHost(m.cfg, msg.host); ok {
			return m, m.startSessionStream(remote)
		}
		return m, nil
	case todoLoadedMsg, promptSentMsg, todoMutatedMsg, usageMsg, usageRollupMsg, usageLimitsMsg,
		ciStatusMsg, verifyStartedMsg:
		// These results are global: a fetch, a reply, a failed to-do
		// write, a usage report or a PR watch answer can finish after the user has left
		// the session list. The rollup is the same path so $ stays
		// filled in after the user leaves that screen.
		return m.applyTrackedSessionMsg(msg)
	case todoSweepMsg:
		return m, m.applyTodoSweep(msg)
	case previewFitTickMsg:
		return m, m.applyPreviewFitTick(msg)
	case previewFitDoneMsg:
		m.applyPreviewFitDone(msg)
		return m, nil
	}

	// Archive progress messages are handled globally so they reach the handler
	// regardless of which sub-state is active during the pipeline.
	switch msg := msg.(type) {
	case attachMasterClosedMsg:
		if msg.err != nil {
			m.log("close attach master: %v", msg.err)
		}
		return m, nil
	case archiveStepMsg:
		if msg.idx < len(m.archiveSteps) {
			if msg.idx > 0 {
				m.archiveSteps[msg.idx-1].done = true
			}
			m.archiveStepIdx = msg.idx
		}
		return m, nil
	case archiveStepErrMsg:
		if msg.idx < len(m.archiveSteps) {
			m.archiveSteps[msg.idx].err = true
		}
		m.state = viewStateMain
		return m, m.showToast("❌ Archive failed: "+msg.err.Error(), true, 8*time.Second)
	case archivePaneCapturedMsg:
		return m.applyArchivePaneCapturedMsg(msg, cmds)
	case archiveCleanedMsg:
		if 2 < len(m.archiveSteps) {
			m.archiveSteps[1].done = true
			m.archiveStepIdx = 3
		}
		return m, nil
	case archivePreviewReadyMsg:
		return m.applyArchivePreviewReadyMsg(msg, cmds)
	case snapshotPreviewMsg:
		return m.applySnapshotPreviewMsg(msg, cmds)
	case snapshotToastMsg:
		// Handled globally so toasts also clear while the user is in another
		// view; only the most recent toast's timer may clear the bar.
		if msg.seq == m.snapshotToastSeq {
			m.snapshotToast = ""
			m.snapshotToastError = false
		}
		return m, nil
	case workspaceStatusMsg:
		if m.loadingNext == viewStateSummary {
			m.summary.SetWorkspaceStatus(msg.path, msg.exists)
			m.summary.SetMissingTools(msg.missing)
			m.state = viewStateSummary
			return m, nil
		}
		return m, nil
	case terminateStepMsg:
		return m.applyTerminateStepMsg(msg, cmds)
	case syncTickMsg:
		tickCmds := []tea.Cmd{tickSyncHealth()}
		if len(m.allSessions) > 0 {
			tickCmds = append(tickCmds, checkSyncHealth(m.cfg, append([]domain.Session(nil), m.allSessions...)))
			// File sync is opt-in (ctrl+y). Do not create mutagen sessions
			// in the background.
		}
		return m, tea.Batch(tickCmds...)
	case awsCredExpiryTickMsg:
		return m, tea.Batch(tickAWSCredExpiry(), pollAWSCredExpiryCmd(m.cfg))
	case awsCredExpiryPollMsg:
		m.awsCredExpiry = msg.items
		return m, nil
	case awsCredTickMsg:
		// One long-lived repaint chain for the expiry countdown, owned here rather than
		// by the credentials page so re-entering that page cannot stack up timers.
		return m, tickAWSCredTable()
	case awsCredLoadedMsg, awsCredCheckResultMsg, awsCredRenewResultMsg,
		awsCredBatchRenewResultMsg, awsCredRemoveResultMsg, awsCredRenameResultMsg,
		awsSSOStartedMsg, awsSSOPollMsg, awsSSOStatusMsg, awsCodeSentMsg, awsSetupMsg,
		awsGrantsLoadedMsg, awsGrantsWrittenMsg, awsGrantsReissuedMsg:
		return m, m.applyAWSCredentialsMsg(msg)
	case awsCredBulkRenewMsg:
		return m.applyAWSCredBulkRenewMsg(msg, cmds)
	case syncHealthMsg:
		return m.applySyncHealthMsg(msg, cmds)
	case sessionCreateMsg:
		return m.applySessionCreateMsg(msg, cmds)
	case daemonProbeMsg, serviceOpMsg, rtkInstallMsg, agentsStatusMsg, agentsUpdateMsg, agentsPollMsg, agentsMoveMsg, localModelsMsg, artifactDefaultsMsg,
		gatewayPairMsg, gatewayPairTickMsg, githubReleaseMsg, githubReleaseDueMsg, resourcesMsg, resourcesTickMsg,
		sessionIdentitySyncMsg, shareListMsg, shareDoneMsg, shareTickMsg, overviewMsg, overviewStartedMsg, overviewStatusMsg,
		feedReadMsg, feedPageMsg, feedIntelMsg, feedSourceOpMsg,
		selfUpdateStageMsg, selfUpdateStepMsg:
		return m.routeRemoteServiceMsg(msg)
	case discoveryResultMsg:
		// Startup and refresh both deliver this after the dashboard is already
		// on the main list. Routing by view state drops the scan, so a create
		// that races the first scan keeps a placeholder plus the live row.
		model, cmd := m.applyDiscoveryResult(msg)
		return model, tea.Batch(cmd, m.resourcesAfterDiscovery())
	}

	if model, cmd, handled := m.updateByState(msg); handled {
		return model, cmd
	}

	return m, tea.Batch(cmds...)
}

// updateByState routes a message to the handler for the screen currently on top. The bool
// reports whether this state claimed the message; when false the caller falls through to
// the batched commands collected earlier in Update.
func (m *Model) dispatchSettingsUpdate(msg tea.Msg) (tea.Model, tea.Cmd, bool) {
	switch m.state {
	case viewStateAgentDefaults:
		model, cmd := m.handleAgentDefaultsUpdate(msg)
		return model, cmd, true
	case viewStateAgentPreferred:
		model, cmd := m.handleAgentPreferredUpdate(msg)
		return model, cmd, true
	case viewStateContextStats:
		model, cmd := m.handleContextStatsUpdate(msg)
		return model, cmd, true
	case viewStateUsage:
		model, cmd := m.handleUsageViewUpdate(msg)
		return model, cmd, true
	case viewStateAISettings:
		model, cmd := m.handleAISetupUpdate(msg)
		return model, cmd, true
	case viewStateReviveRemotePicker:
		model, cmd := m.handleReviveRemotePickerUpdate(msg)
		return model, cmd, true
	case viewStateReviveList:
		model, cmd := m.handleReviveListUpdate(msg)
		return model, cmd, true
	case viewStateReviveAgentPick:
		model, cmd := m.handleReviveAgentPickUpdate(msg)
		return model, cmd, true
	case viewStateGatewayPair:
		m.handleGatewayPairUpdate(msg)
		return m, nil, true
	default:
		return m, nil, false
	}
}

func (m *Model) updateByState(msg tea.Msg) (tea.Model, tea.Cmd, bool) {
	if model, cmd, ok := m.dispatchSettingsUpdate(msg); ok {
		return model, cmd, true
	}
	switch m.state {
	case viewStateMain:
		model, cmd := m.handleMainUpdate(msg)
		return model, cmd, true

	case viewStateMenu:
		model, cmd := m.handleMenuUpdate(msg)
		return model, cmd, true

	case viewStateRemotes:
		model, cmd := m.handleRemotesUpdate(msg)
		return model, cmd, true

	case viewStateSetup:
		model, cmd := m.handleSetupUpdate(msg)
		return model, cmd, true

	case viewStateGitSetup:
		model, cmd := m.handleGitSetupUpdate(msg)
		return model, cmd, true

	case viewStateGeneralSettings:
		model, cmd := m.handleGeneralSetupUpdate(msg)
		return model, cmd, true

	case viewStateSecretsSetup:
		model, cmd := m.handleSecretsSetupUpdate(msg)
		return model, cmd, true

	case viewStateAWSCredentials:
		model, cmd := m.handleAWSCredentialsUpdate(msg)
		return model, cmd, true

	case viewStateAgentAPI:
		model, cmd := m.handleAgentAPIUpdate(msg)
		return model, cmd, true

	case viewStateResources, viewStateMemory, viewStateAgentUpdates, viewStateOverview, viewStateSelfUpdate, viewStateFeed, viewStateFeedSettings, viewStateLocalModels, viewStateArtifactDefaults, viewStateShare:
		model, cmd := m.handleHostPageUpdate(msg)
		return model, cmd, true

	case viewStateSnapshotBrowser:
		model, cmd := m.handleSnapshotBrowserUpdate(msg)
		return model, cmd, true

	case viewStateScheduledPrompts:
		model, cmd := m.handleScheduledPromptsUpdate(msg)
		return model, cmd, true

	case viewStateVSCodeError, viewStateError:
		if _, ok := msg.(tea.KeyPressMsg); ok {
			m.state = viewStateMain
		}
		return m, nil, true

	case viewStateIssuePicker:
		model, cmd := m.handleIssuePickerUpdate(msg)
		return model, cmd, true

	case viewStateBranchInput:
		model, cmd := m.handleBranchInputUpdate(msg)
		return model, cmd, true

	case viewStateRepoPicker:
		model, cmd := m.handleRepoPickerUpdate(msg)
		return model, cmd, true

	case viewStateDirPicker:
		model, cmd := m.handleDirPickerUpdate(msg)
		return model, cmd, true

	case viewStateAgentPicker:
		model, cmd := m.handleAgentPickerUpdate(msg)
		return model, cmd, true

	case viewStateRenameSession:
		model, cmd := m.handleRenameSessionUpdate(msg)
		return model, cmd, true

	case viewStateRenameGroup, viewStateAssignGroup, viewStateNewGroup:
		return m.dispatchGroupEdit(msg)

	case viewStateRestartAgentPicker:
		model, cmd := m.handleRestartAgentPickerUpdate(msg)
		return model, cmd, true

	case viewStateRestartConfirm:
		model, cmd := m.handleRestartConfirmUpdate(msg)
		return model, cmd, true

	case viewStateSnapshotPreview:
		model, cmd := m.handleSnapshotPreviewUpdate(msg)
		return model, cmd, true

	case viewStateArchivePreview:
		model, cmd := m.handleArchivePreviewUpdate(msg)
		return model, cmd, true

	case viewStateArchiveProgress:
		model, cmd := m.handleArchiveProgressUpdate(msg)
		return model, cmd, true

	case viewStateChangeDirPicker:
		model, cmd := m.handleChangeDirPickerUpdate(msg)
		return model, cmd, true

	case viewStateChangeDirConfirm:
		model, cmd := m.handleChangeDirConfirmUpdate(msg)
		return model, cmd, true

	case viewStateSummary:
		model, cmd := m.handleSummaryUpdate(msg)
		return model, cmd, true

	case viewStateTerminateConfirm, viewStateFinishedGuessConfirm:
		model, cmd := m.handleTerminateConfirmsUpdate(msg)
		return model, cmd, true

	case viewStateQuitConfirm:
		model, cmd := m.handleQuitConfirmUpdate(msg)
		return model, cmd, true

	case viewStateWorktreeExists:
		model, cmd := m.handleWorktreeExistsUpdate(msg)
		return model, cmd, true

	case viewStateBranchPicker:
		model, cmd := m.handleBranchPickerUpdate(msg)
		return model, cmd, true

	case viewStatePRPicker:
		model, cmd := m.handlePRPickerUpdate(msg)
		return model, cmd, true

	case viewStateRunTargetPicker:
		model, cmd := m.handleRunTargetPickerUpdate(msg)
		return model, cmd, true

	case viewStateModePicker:
		model, cmd := m.handleModePickerUpdate(msg)
		return model, cmd, true

	case viewStateProvisioningRemotePicker:
		model, cmd := m.handleProvisioningRemotePickerUpdate(msg)
		return model, cmd, true

	case viewStateProvisioningProgress:
		model, cmd := m.handleProvisioningProgressUpdate(msg)
		return model, cmd, true

	case viewStateAuthRemotePicker:
		model, cmd := m.handleAuthRemotePickerUpdate(msg)
		return model, cmd, true

	case viewStateAuthWizard:
		model, cmd := m.handleAuthWizardUpdate(msg)
		return model, cmd, true

	case viewStateTunnelManager:
		model, cmd := m.handleTunnelManagerUpdate(msg)
		return model, cmd, true

	case viewStateTunnelAdd:
		model, cmd := m.handleTunnelAddUpdate(msg)
		return model, cmd, true

	case viewStateAutonomousTriggerPicker:
		model, cmd := m.handleAutonomousTriggerPickerUpdate(msg)
		return model, cmd, true

	case viewStateAutonomousLabelsInput:
		model, cmd := m.handleAutonomousLabelsInputUpdate(msg)
		return model, cmd, true

	case viewStateAutonomousReuseWorkspacePicker:
		model, cmd := m.handleAutonomousReuseWorkspacePickerUpdate(msg)
		return model, cmd, true

	case viewStateAutonomousConcurrencyInput:
		model, cmd := m.handleAutonomousConcurrencyInputUpdate(msg)
		return model, cmd, true

	case viewStateTriggerDetails:
		model, cmd := m.handleTriggerDetailsUpdate(msg)
		return model, cmd, true

	case viewStateLoading:
		model, cmd := m.handleLoadingUpdate(msg)
		return model, cmd, true
	}
	return nil, nil, false
}

func (m *Model) applySessionCreateMsg(msg sessionCreateMsg, cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	// Background create/restart is correlated by placeholder ID. A finished
	// message that omitted the ID still routes here when the session itself
	// is tracked — otherwise the progress UI stays stuck forever.
	if msg.placeholderID != "" {
		return m.handleBackgroundCreateMsg(msg)
	}
	if msg.status == "" && msg.session.ID != "" {
		if _, ok := m.creatingSessions[msg.session.ID]; ok {
			msg.placeholderID = msg.session.ID
			return m.handleBackgroundCreateMsg(msg)
		}
	}
	// Legacy foreground path: keep status/error on the loading screen when
	// nothing is tracked in creatingSessions.
	if msg.status != "" {
		if m.state == viewStateLoading {
			m.loadingMsg = msg.status
		}
		m.provisioningStatusMsg = msg.status
		return m, nil
	}
	if msg.err != nil {
		if strings.Contains(msg.err.Error(), "WORKTREE_EXISTS") {
			m.state = viewStateWorktreeExists
			return m, nil
		}
		m.lastError = fmt.Sprintf("Failed to create/restart session: %v", msg.err)
		m.state = viewStateError
		return m, nil
	}

	items := m.list.Items()
	found := false
	for i, it := range items {
		if sessItem, ok := it.(item); ok && sessItem.session.ID == msg.session.ID {
			sessItem.session = msg.session
			items[i] = sessItem
			m.list.Select(i)
			found = true
			break
		}
	}
	if !found {
		m.allSessions = append(m.allSessions, msg.session)
		items = append(items, m.makeItem(msg.session))
		m.list.Select(len(items) - 1)
	} else {
		for i, s := range m.allSessions {
			if s.ID == msg.session.ID {
				m.allSessions[i] = msg.session
				break
			}
		}
	}
	m.list.SetItems(items)
	m.restartingSession = nil
	// Re-sort and rebuild list so new/restarted session appears at the top.
	m.applyRemoteFilter()

	var warnCmd tea.Cmd
	if msg.warning != "" {
		warnCmd = m.showToast("⚠️  "+msg.warning, true, 8*time.Second)
	}

	m.activeSession = previewKey(msg.session)
	m.paneOutput = "Loading..."
	m.setPreviewContent()
	m.state = m.loadingNext

	return m, tea.Batch(tickPane(), m.queuePreview(msg.session), warnCmd)
}

func (m *Model) applyTerminateStepMsg(msg terminateStepMsg, cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	// Handled globally so a background termination keeps progressing no
	// matter which view the user is in.
	ts, ok := m.terminatingSessions[msg.sessionID]
	if !ok {
		return m, nil
	}
	if cmd, aborted := m.abortWorkspaceTerminate(ts, msg); aborted {
		m.log("Terminate %s — serve refused: %v", ts.session.TerminalName, msg.err)
		return m, cmd
	}
	if msg.err != nil {
		var skip skipReason
		if errors.As(msg.err, &skip) {
			// Safety skip, not a failure — the step declined to act
			// (e.g. refusing to delete a main repository).
			ts.skips = append(ts.skips, string(skip))
			m.log("Terminate %s — step %q skipped: %s", ts.session.TerminalName, ts.steps[min(msg.index, len(ts.steps)-1)], string(skip))
		} else {
			if msg.index < len(ts.errs) {
				ts.errs[msg.index] = msg.err.Error()
			}
			m.log("Terminate %s — step %q failed: %v", ts.session.TerminalName, ts.steps[min(msg.index, len(ts.steps)-1)], msg.err)
		}
	}
	next := msg.index + 1
	if next < len(ts.steps) {
		ts.idx = next
		return m, m.runTerminateStepCmd(ts.session, ts.forced, next)
	}
	// All steps done — drop the session from the list.
	delete(m.terminatingSessions, msg.sessionID)
	var remaining []domain.Session
	for _, s := range m.allSessions {
		same := s.ID == ts.session.ID
		if ts.session.ID == "" {
			same = s.TerminalName == ts.session.TerminalName
		}
		if !same {
			remaining = append(remaining, s)
		}
	}
	m.allSessions = remaining
	m.applyRemoteFilter()
	errCount := 0
	for _, e := range ts.errs {
		if e != "" {
			errCount++
		}
	}
	if errCount > 0 {
		return m, m.showToast(fmt.Sprintf("⚠️  Session %s terminated with %d error(s) — see console (`)", ts.session.TerminalName, errCount), true, 8*time.Second)
	}
	if len(ts.skips) > 0 {
		return m, m.showToast(fmt.Sprintf("🗑  Session %s terminated — %s", ts.session.TerminalName, ts.skips[0]), false, 8*time.Second)
	}
	return m, m.showToast(fmt.Sprintf("🗑  Session %s terminated", ts.session.TerminalName), false, 5*time.Second)
}

func (m *Model) applySyncHealthMsg(msg syncHealthMsg, cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.log("Sync health check failed: %v", msg.err)
		return m, nil
	}
	m.syncHealth = msg.health
	// Refresh stale markers in place; avoid applyRemoteFilter so the list
	// selection and any active filter are not disturbed.
	items := m.list.Items()
	for i, it := range items {
		if si, ok := it.(item); ok {
			h, tracked := m.syncHealth[si.session.ID]
			si.syncStale = tracked && h.stale
			items[i] = si
		}
	}
	m.list.SetItems(items)
	return m, nil
}

func (m *Model) applySnapshotPreviewMsg(msg snapshotPreviewMsg, cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	// Handled globally so it works regardless of which state dispatched loadPriorSnapshotCmd.
	if m.restartingSession == nil {
		return m, nil
	}
	_ = appendDebugLog(fmt.Sprintf("[ui %s] snapshotPreviewMsg: hasSnapshot=%v\n", time.Now().Format("15:04:05.000"), msg.snapshot != nil))
	if msg.snapshot != nil {
		m.priorSnapshotCandidate = msg.snapshot
		m.state = viewStateSnapshotPreview
	} else {
		return m, m.startBackgroundRestart()
	}
	return m, nil
}

func (m *Model) applyArchivePreviewReadyMsg(msg archivePreviewReadyMsg, cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.state = viewStateMain
		return m, m.showToast("❌ Archive failed: "+msg.err.Error(), true, 8*time.Second)
	}
	for i := range m.archiveSteps {
		m.archiveSteps[i].done = true
	}
	m.archivePreview = msg.data
	dialogW := 76
	inner := dialogW - 6
	vpH := max(5, m.height-16) // 16 = border+padding+fixed header+footer lines
	m.archivePreviewVP = viewport.New(viewport.WithWidth(inner), viewport.WithHeight(vpH))
	m.archivePreviewVP.SetContent(buildArchivePreviewBody(msg.data, inner))
	m.state = viewStateArchivePreview
	return m, nil
}

func (m *Model) applyAWSCredBulkRenewMsg(msg awsCredBulkRenewMsg, cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	m.awsCredRefreshing = false
	m.awsCredentials.externalRefresh = false
	if len(msg.failures) > 0 {
		m.log("AWS credential refresh failures: %s", strings.Join(msg.failures, "; "))
		return m, tea.Batch(
			m.showToast(fmt.Sprintf("⚠️  Refreshed %d AWS credential(s), %d failed — see console (`)", msg.renewed, len(msg.failures)), true, 8*time.Second),
			pollAWSCredExpiryCmd(m.cfg),
		)
	}
	toast := fmt.Sprintf("🔑 Refreshed %d AWS credential(s)", msg.renewed)
	if len(msg.notes) > 0 {
		toast = toast + ". " + msg.notes[0]
	}
	return m, tea.Batch(
		m.showToast(toast, false, 8*time.Second),
		pollAWSCredExpiryCmd(m.cfg),
	)
}

func (m *Model) applyArchivePaneCapturedMsg(msg archivePaneCapturedMsg, cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	if 1 < len(m.archiveSteps) {
		m.archiveSteps[0].done = true
		m.archiveStepIdx = 2
	}
	if m.archivePreview != nil {
		sess := m.archivePreview.session
		return m, loadArchivePreviewContinueCmd(m.cfg, m.snapshotManager, sess, msg.rawPane, msg.rawPaneLen)
	}
	return m, nil
}

func (m *Model) viewString() string {
	baseView := m.renderView()

	// Overlay console if open
	if m.consoleOpen {
		return m.renderWithConsole(baseView)
	}

	return baseView
}

func (m *Model) renderSettingsView() (string, bool) {
	switch m.state {
	case viewStateAgentDefaults:
		return m.agentDefaults.viewString(), true
	case viewStateAgentPreferred:
		return m.agentPreferred.viewString(), true
	case viewStateContextStats:
		return m.contextStats.viewString(), true
	case viewStateUsage:
		return m.usageView.viewString(), true
	case viewStateAISettings:
		return m.aiSetup.viewString(), true
	case viewStateReviveRemotePicker:
		return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, m.remotes.list.View()), true
	case viewStateReviveList:
		return docStyle.Render(m.revive.list.View()), true
	case viewStateReviveAgentPick:
		return m.renderReviveAgentPick(), true
	case viewStateGatewayPair:
		return m.renderGatewayPairView(), true
	default:
		return "", false
	}
}

func (m *Model) renderView() string {
	if s, ok := m.renderSettingsView(); ok {
		return s
	}
	switch m.state {
	case viewStateMain:
		return m.renderMainView()

	case viewStateMenu:
		return docStyle.Render(m.menu.View())

	case viewStateRemotes:
		return docStyle.Render(m.remotes.viewString())

	case viewStateSetup:
		return docStyle.Render(m.setup.viewString())

	case viewStateGitSetup:
		return docStyle.Render(m.gitSetup.viewString())

	case viewStateGeneralSettings:
		return m.generalSetup.viewString()

	case viewStateSecretsSetup:
		return m.secretsSetup.viewString()

	case viewStateAWSCredentials:
		return m.awsCredentials.viewString()

	case viewStateAgentAPI:
		return m.renderAgentAPIView()

	case viewStateResources, viewStateMemory, viewStateAgentUpdates, viewStateOverview, viewStateSelfUpdate, viewStateFeed, viewStateFeedSettings, viewStateLocalModels, viewStateArtifactDefaults, viewStateShare:
		return m.renderHostPage()

	case viewStateSnapshotBrowser:
		return docStyle.Render(m.snapshotBrowser.viewString())

	case viewStateScheduledPrompts:
		return docStyle.Render(m.scheduledPrompts.viewString())

	case viewStateVSCodeError:
		return m.renderVSCodeError()
	case viewStateProvisioningRemotePicker:
		return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center,
			m.remotes.list.View())

	case viewStateAuthRemotePicker:
		return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center,
			m.remotes.list.View())

	case viewStateProvisioningProgress:
		return m.renderProvisioningProgress()
	case viewStateAuthWizard:
		return m.renderAuthWizardView()
	case viewStateTunnelManager:
		return m.renderTunnelManagerView()
	case viewStateTunnelAdd:
		return m.renderTunnelAdd()
	case viewStateError:
		return m.renderErrorDialog()
	case viewStateTriggerDetails:
		return m.renderTriggerDetailsView()
	case viewStateAutonomousTriggerPicker:
		var b strings.Builder
		b.WriteString(activeStyle.Render("Select Trigger Source") + "\n\n")
		b.WriteString(activeStyle.Render("[1]") + "  GitHub Issues\n")
		b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Render("[2]") + "  Sentry (Coming Soon)\n")
		b.WriteString("\n" + lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Render("esc: cancel"))
		style := lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			Padding(2, 4).
			Width(62)
		return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, style.Render(b.String()))

	case viewStateAutonomousLabelsInput:
		return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, m.genericInput.viewString())

	case viewStateAutonomousReuseWorkspacePicker:
		var b strings.Builder
		b.WriteString(activeStyle.Render("Workspace Mode") + "\n\n")
		b.WriteString("Would you like to reuse the main repository workspace serially?\n")
		b.WriteString("This preserves node_modules across sessions but limits concurrency to 1.\n\n")
		b.WriteString(activeStyle.Render("[1]") + "  No, use parallel git worktrees (Default)\n")
		b.WriteString(activeStyle.Render("[2]") + "  Yes, reuse workspace sequentially\n")
		b.WriteString("\n" + lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Render("esc: back"))
		style := lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			Padding(2, 4).
			Width(75)
		return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, style.Render(b.String()))

	case viewStateAutonomousConcurrencyInput:
		return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, m.genericInput.viewString())

	case viewStateIssuePicker:
		return docStyle.Render(m.issuePicker.viewString())

	case viewStateBranchInput:
		return m.branchInput.viewString()

	case viewStateRepoPicker:
		return docStyle.Render(m.picker.viewString())

	case viewStateDirPicker:
		return docStyle.Render(m.dirPicker.viewString())

	case viewStateAgentPicker:
		return docStyle.Render(m.agentPicker.viewString())

	case viewStateRenameSession, viewStateRenameGroup, viewStateNewGroup:
		return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, m.genericInput.viewString())

	case viewStateAssignGroup:
		return m.renderAssignGroupView()

	case viewStateBranchPicker:
		return docStyle.Render(m.branchPicker.viewString())

	case viewStatePRPicker:
		return docStyle.Render(m.prPicker.viewString())

	case viewStateRunTargetPicker:
		return m.renderRunTargetPicker()
	case viewStateModePicker:
		return m.renderModePicker()
	case viewStateRestartAgentPicker:
		return docStyle.Render(m.agentPicker.viewString())

	case viewStateRestartConfirm:
		return m.renderRestartConfirm()
	case viewStateSnapshotPreview:
		return m.renderSnapshotPreview()
	case viewStateChangeDirPicker:
		return docStyle.Render(m.dirPicker.viewString())

	case viewStateArchivePreview:
		return m.renderArchivePreview()
	case viewStateArchiveProgress:
		return m.renderArchiveProgress()
	case viewStateChangeDirConfirm:
		return m.renderChangeDirConfirm()
	case viewStateSummary:
		return m.summary.viewString()

	case viewStateTerminateConfirm, viewStateFinishedGuessConfirm:
		return m.renderTerminateConfirms()
	case viewStateQuitConfirm:
		return m.renderQuitConfirm()
	case viewStateWorktreeExists:
		return m.renderWorktreeExists()
	case viewStateLoading:
		return m.renderLoadingView()
	}
	return ""
}

func (m *Model) renderArchivePreview() string {
	p := m.archivePreview
	dialogW := 76
	inner := dialogW - 6
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color("241"))

	var header strings.Builder
	header.WriteString(activeStyle.Render("📦 Archive Session") + "\n\n")
	if p != nil {
		meta := fmt.Sprintf("%s  ·  %s  ·  %s", p.session.TerminalName, p.session.RepoName, p.session.AgentName)
		if p.session.Branch != "" {
			meta += "  ·  " + p.session.Branch
		}
		if p.session.WorktreePath != "" {
			meta += "  ·  " + p.session.WorktreePath
		}
		header.WriteString(muted.Render(meta) + "\n")
	}
	header.WriteString(muted.Render(strings.Repeat("─", inner)) + "\n")

	scrollPct := ""
	if m.archivePreviewVP.TotalLineCount() > m.archivePreviewVP.Height() {
		pct := int(m.archivePreviewVP.ScrollPercent() * 100)
		scrollPct = muted.Render(fmt.Sprintf(" (%d%%)", pct))
	}

	var footer strings.Builder
	footer.WriteString(muted.Render(strings.Repeat("─", inner)) + "\n")
	if p != nil {
		var sizeStr string
		switch {
		case p.compressedSize >= 1024*1024:
			sizeStr = fmt.Sprintf("%.1f MB", float64(p.compressedSize)/1024/1024)
		case p.compressedSize >= 1024:
			sizeStr = fmt.Sprintf("%.1f KB", float64(p.compressedSize)/1024)
		default:
			sizeStr = fmt.Sprintf("%d B", p.compressedSize)
		}
		rawKB := float64(p.rawPaneLen) / 1024
		cleanedKB := float64(p.cleanedPaneLen) / 1024
		footer.WriteString(muted.Render(fmt.Sprintf(
			"%.1f KB raw  →  %.1f KB cleaned  →  %s compressed",
			rawKB, cleanedKB, sizeStr,
		)) + "\n\n")
	}
	footer.WriteString("Save this snapshot to the archive?\n\n")
	footer.WriteString(activeStyle.Render("[enter]") + " Save  " +
		activeStyle.Render("[esc]") + " Cancel" +
		"  " + muted.Render("↑↓/pgup/pgdn: scroll") + scrollPct)

	body := header.String() + m.archivePreviewVP.View() + "\n" + footer.String()
	dialog := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		Padding(1, 3).
		Width(dialogW)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog.Render(body))
}

func (m *Model) renderAuthWizardView() string {
	var b strings.Builder
	title := "Auth Setup Wizard"
	if m.selectedRemote.Host != "" {
		title = fmt.Sprintf("Auth Setup Wizard: %s@%s", m.selectedRemote.User, m.selectedRemote.Host)
	}
	b.WriteString(titleStyle.Render(title) + "\n\n")
	if m.authStatusMsg != "" {
		line := m.authStatusMsg
		if m.authChecking {
			line = fmt.Sprintf("%s %s", m.provisionSpinner.View(), line)
		}
		b.WriteString(statusStyle.Render(line) + "\n\n")
	}

	for i, step := range m.authSteps {
		marker := "○"
		style := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
		switch m.authStepStatus[i] {
		case "ok":
			marker = "✔"
			style = successStyle
		case "manual":
			marker = "◐"
			style = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
		case "fail":
			marker = "✘"
			style = failStyle
		}
		prefix := "  "
		if i == m.authStepIdx {
			prefix = "> "
			style = style.Bold(true)
		}
		scope := strings.ToUpper(step.Scope)
		b.WriteString(style.Render(fmt.Sprintf("%s%s %s (%s)", prefix, marker, step.Name, scope)) + "\n")
	}

	if len(m.authSteps) > 0 && m.authStepIdx >= 0 && m.authStepIdx < len(m.authSteps) {
		step := m.authSteps[m.authStepIdx]
		b.WriteString("\n" + activeStyle.Render("Instruction:") + " " + step.Instruction + "\n")
		if d := strings.TrimSpace(m.authStepDetails[m.authStepIdx]); d != "" {
			b.WriteString(statusStyle.Render("Detail: "+d) + "\n")
		}
	}
	b.WriteString("\n" + statusStyle.Render("Keys: c=check  m=mark done  ↑/↓=select  esc=back") + "\n")

	dialog := lipgloss.NewStyle().
		BorderStyle(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("62")).
		Padding(1, 3).
		Width(90)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog.Render(b.String()))
}

func (m *Model) renderProvisioningProgress() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("Provisioning Remote Server: "+m.selectedRemote.Host) + "\n\n")

	if m.provisioningStatus != "" {
		statusLine := m.provisioningStatus
		if m.provisioningError == "" && m.provisioningIdx < len(m.provisionSteps) {
			statusLine = fmt.Sprintf("%s %s", m.provisionSpinner.View(), statusLine)
		}
		b.WriteString(statusStyle.Render(statusLine) + "\n\n")
	}

	for i, step := range m.provisionSteps {
		status := "○" // Pending
		style := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))

		if m.provisioningIdx >= 0 && i < m.provisioningIdx {
			status = "✔" // Success
			style = successStyle
		} else if m.provisioningIdx >= 0 && i == m.provisioningIdx {
			if m.provisioningError != "" {
				status = "✘" // Error
				style = failStyle
			} else {
				status = "●" // Running
				style = lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Bold(true)
			}
		}

		b.WriteString(style.Render(fmt.Sprintf("%s %s", status, step.Name)) + "\n")
	}

	if m.provisioningError != "" {
		b.WriteString("\n" + failStyle.Render("Error: "+m.provisioningError) + "\n")
		b.WriteString("\nPress esc to return.")
	} else if m.provisioningIdx >= len(m.provisionSteps) {
		b.WriteString("\n" + successStyle.Render("Provisioning Complete!") + "\n")
		b.WriteString("\n" + lipgloss.NewStyle().Foreground(lipgloss.Color("245")).Render("Note: Run 'gh auth login' manually in your first session."))
	}

	dialog := lipgloss.NewStyle().
		BorderStyle(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("62")).
		Padding(1, 4).
		Width(60)

	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog.Render(b.String()))
}

func (m *Model) renderSnapshotPreview() string {
	snap := m.priorSnapshotCandidate
	dialogW := 72
	var b strings.Builder
	b.WriteString(activeStyle.Render("📸 Prior Session Snapshot") + "\n\n")
	if snap != nil {
		b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Render(
			fmt.Sprintf("Captured %s · %s", snap.CreatedAt.Format("2006-01-02 15:04"), snap.AgentName),
		) + "\n\n")
		if snap.Summary != "" {
			b.WriteString(activeStyle.Render("What was done") + "\n")
			wrapped := lipgloss.NewStyle().Width(dialogW - 6).Render(snap.Summary)
			for _, l := range strings.Split(wrapped, "\n") {
				b.WriteString("  " + l + "\n")
			}
			b.WriteString("\n")
		}
		if len(snap.NextSteps) > 0 {
			b.WriteString(activeStyle.Render("Next steps") + "\n")
			for _, s := range snap.NextSteps {
				wrapped := lipgloss.NewStyle().Width(dialogW - 8).Render(s)
				lines := strings.Split(wrapped, "\n")
				b.WriteString("  • " + lines[0] + "\n")
				for _, l := range lines[1:] {
					b.WriteString("    " + l + "\n")
				}
			}
			b.WriteString("\n")
		}
		if snap.InjectedAt != nil {
			b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Render(
				fmt.Sprintf("Previously injected %s", snap.InjectedAt.Format("2006-01-02 15:04")),
			) + "\n\n")
		}
	}
	b.WriteString("Inject this context into the restarted session?\n\n")
	b.WriteString(activeStyle.Render("[y]") + " Yes, inject context  " +
		activeStyle.Render("[n]") + " Restart fresh  " +
		activeStyle.Render("[esc]") + " Cancel")

	dialog2 := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		Padding(1, 3).
		Width(dialogW)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog2.Render(b.String()))
}

func (m *Model) renderArchiveProgress() string {
	dialogW := 60
	var b strings.Builder
	b.WriteString(activeStyle.Render("📦 Archiving Session") + "\n\n")
	if m.archivePreview != nil {
		muted := lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
		b.WriteString(muted.Render(fmt.Sprintf(
			"%s  ·  %s", m.archivePreview.session.TerminalName, m.archivePreview.session.RepoName,
		)) + "\n\n")
	}
	checkStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	errStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	for i, step := range m.archiveSteps {
		var prefix string
		switch {
		case step.err:
			prefix = errStyle.Render("✗")
		case step.done:
			prefix = checkStyle.Render("✓")
		case i == m.archiveStepIdx:
			prefix = m.provisionSpinner.View()
		default:
			prefix = "○"
		}
		label := step.label
		if i == m.archiveStepIdx && !step.done && !step.err {
			label = lipgloss.NewStyle().Bold(true).Render(label)
		} else if step.done {
			label = lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Render(label)
		}
		b.WriteString(fmt.Sprintf("  %s  %s\n", prefix, label))
	}
	b.WriteString("\n" + lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Render("esc to cancel"))

	dialog2 := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		Padding(1, 3).
		Width(dialogW)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog2.Render(b.String()))
}

func (m *Model) renderTerminateConfirm() string {
	if sel := m.list.SelectedItem(); sel != nil {
		s := sel.(item).session
		var b strings.Builder
		b.WriteString(failStyle.Render("Terminate session?") + "\n\n")
		b.WriteString(fmt.Sprintf("Session: %s\n", s.TerminalName))
		b.WriteString(fmt.Sprintf("Host: %s\n", s.RemoteHost))
		b.WriteString(fmt.Sprintf("Repo: %s\n", s.RepoName))
		b.WriteString(fmt.Sprintf("Branch: %s\n\n", s.Branch))
		if m.terminatePrecheckError != "" {
			b.WriteString(failStyle.Render("Blocked: "+m.terminatePrecheckError) + "\n\n")
		}
		if s.IsLegacyTmux() {
			b.WriteString(legacyStopInstructions(s) + "\n\n")
		}
		b.WriteString("This will:\n")
		b.WriteString("  - Save the session's pane\n")
		b.WriteString("  - Stop mutagen sync\n")
		if !s.IsLegacyTmux() {
			b.WriteString("  - Kill the agent's terminal\n")
		}
		b.WriteString("  - Remove git worktree\n")
		b.WriteString("  - Clean up local files\n\n")
		b.WriteString(m.terminateChildrenLines(s))
		b.WriteString(activeStyle.Render("[y]") + " Confirm  " + activeStyle.Render("[f]") + " Force (discard changes)  " + activeStyle.Render("[n]") + " Cancel")

		dialog := lipgloss.NewStyle().
			Border(lipgloss.DoubleBorder()).
			BorderForeground(lipgloss.Color("196")).
			Padding(1, 2).
			Width(60)

		return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog.Render(b.String()))
	}
	return ""
}

func (m *Model) renderModePicker() string {
	var b strings.Builder
	b.WriteString(activeStyle.Render("New Session") + "\n\n")
	if m.selectedRemote.Host != "" {
		remoteLabel := m.selectedRemote.Name
		if remoteLabel == "" {
			remoteLabel = m.selectedRemote.Host
		}
		b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Render("Remote: ") +
			lipgloss.NewStyle().Foreground(lipgloss.Color("33")).Render(remoteLabel) + "\n\n")
	}
	b.WriteString("How would you like to start?\n\n")
	b.WriteString(activeStyle.Render("[1]") + "  From JIRA Issue      — link session to a JIRA ticket\n")
	b.WriteString(activeStyle.Render("[2]") + "  New Branch           — start with a custom branch name\n")
	b.WriteString(activeStyle.Render("[3]") + "  Existing Branch      — check out an existing remote branch\n")
	b.WriteString(activeStyle.Render("[4]") + "  Ad-hoc               — no git repo, no JIRA ticket\n")
	b.WriteString(activeStyle.Render("[5]") + "  Autonomous Trigger   — configure a remote polling rule\n")
	b.WriteString(activeStyle.Render("[6]") + "  Review a PR          — start a review session on an open pull request\n")
	b.WriteString("\n" + lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Render("esc: back"))
	style := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		Padding(2, 4).
		Width(62)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, style.Render(b.String()))
}

func (m *Model) renderRunTargetPicker() string {
	var b strings.Builder
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
	b.WriteString(activeStyle.Render("Where should this session run?") + "\n\n")
	for i, r := range m.cfg.Remotes {
		label := r.Name
		if label == "" {
			label = r.Host
		}
		marker := " "
		if m.runTargetSelected == i+1 {
			marker = "*"
		}
		b.WriteString(fmt.Sprintf(" %s %s  %s (%s@%s)\n",
			marker, activeStyle.Render(fmt.Sprintf("[%d]", i+1)), label, r.User, r.Host))
	}
	if len(m.cfg.Remotes) == 0 {
		b.WriteString(dim.Render("  No remote servers configured \u2014 add one in Admin Menu.") + "\n")
	}
	if m.runTargetSelected > 0 {
		b.WriteString("\n" + dim.Render("  enter: continue   esc: cancel"))
	} else {
		b.WriteString("\n" + dim.Render("  esc: cancel"))
	}

	dialog := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("205")).
		Padding(1, 2).
		Width(60)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog.Render(b.String()))
}

func (m *Model) renderTunnelManagerView() string {
	var b strings.Builder
	title := "Session Tunnels"
	if m.tunnelSession != nil {
		title = fmt.Sprintf("Session Tunnels: %s", m.tunnelSession.TerminalName)
	}
	b.WriteString(titleStyle.Render(title) + "\n\n")
	if m.tunnelError != "" {
		b.WriteString(failStyle.Render(m.tunnelError) + "\n\n")
	}
	if len(m.tunnelList.Items()) == 0 {
		b.WriteString(statusStyle.Render("No tunnels configured for this session yet.") + "\n\n")
	} else {
		b.WriteString(m.tunnelList.View() + "\n")
	}
	b.WriteString(statusStyle.Render("Keys: a=add  enter=toggle start/stop  d=delete  r=refresh  esc=back"))
	dialog := lipgloss.NewStyle().
		BorderStyle(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("62")).
		Padding(1, 2).
		Width(90)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog.Render(b.String()))
}

func (m *Model) renderWorktreeExists() string {
	var b strings.Builder
	b.WriteString(failStyle.Render("Worktree Already Exists") + "\n\n")
	b.WriteString(fmt.Sprintf("A git worktree already exists for branch:\n%s\n\n", m.sessionCfg.Branch))
	b.WriteString("This usually means there's an existing session.\n\n")
	b.WriteString(activeStyle.Render("[u]") + " Use Existing Worktree\n")
	if m.sessionCfg.ExistingBranch {
		b.WriteString(activeStyle.Render("[b]") + " Pick a Different Branch\n")
	} else {
		b.WriteString(activeStyle.Render("[b]") + " Change Branch Name\n")
	}
	b.WriteString(activeStyle.Render("[c]") + " Cancel")

	dialog := lipgloss.NewStyle().
		Border(lipgloss.DoubleBorder()).
		BorderForeground(lipgloss.Color("196")).
		Padding(1, 2).
		Width(60)

	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog.Render(b.String()))
}

// showSessionActionError shows a generic error dialog for session actions
// (attach, copy, open terminal). Do not route these through viewStateVSCodeError:
// that dialog appends VS Code PATH install steps under unrelated failures.
func (m *Model) showSessionActionError(msg string) {
	m.lastError = msg
	m.state = viewStateError
}

func (m *Model) renderVSCodeError() string {
	var b strings.Builder
	b.WriteString(activeStyle.Render("VS Code CLI Error") + "\n\n")
	b.WriteString(m.lastError + "\n\n")
	b.WriteString("To fix this on macOS:\n")
	b.WriteString("1. Open VS Code.\n")
	b.WriteString("2. Press Cmd+Shift+P.\n")
	b.WriteString("3. Type 'shell command' and select:\n")
	b.WriteString("   'Shell Command: Install \"code\" command in PATH'.\n\n")
	b.WriteString("Press any key to return.")

	dialog := lipgloss.NewStyle().
		Border(lipgloss.DoubleBorder()).
		BorderForeground(lipgloss.Color("205")).
		Padding(1, 2).
		Width(60)

	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog.Render(b.String()))
}

func (m *Model) renderChangeDirConfirm() string {
	var b strings.Builder
	b.WriteString(activeStyle.Render("Confirm Scope Change") + "\n\n")
	b.WriteString(fmt.Sprintf("Session: %s\n", m.changingDirSession.TerminalName))
	b.WriteString(fmt.Sprintf("New Scope: %s\n\n", m.sessionCfg.Directory))
	b.WriteString("Changing the scope requires restarting the Mutagen sync and the agent.\n")
	b.WriteString("The agent will be restarted in the new subdirectory.\n\n")
	b.WriteString("Do you want to proceed?\n\n")
	b.WriteString(activeStyle.Render("[y]") + " Yes, Restart  " + activeStyle.Render("[n]") + " Cancel")

	dialog := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		Padding(1, 2).
		Width(60)

	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog.Render(b.String()))
}

func (m *Model) renderTunnelAdd() string {
	var b strings.Builder
	b.WriteString(activeStyle.Render("Add Session Tunnel") + "\n\n")
	b.WriteString("Enter local:remote ports (example: 5173:5173)\n\n")
	b.WriteString(m.tunnelInput.View() + "\n\n")
	if m.tunnelError != "" {
		b.WriteString(failStyle.Render(m.tunnelError) + "\n\n")
	}
	b.WriteString(statusStyle.Render("enter=save  esc=cancel"))
	dialog := lipgloss.NewStyle().
		BorderStyle(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("62")).
		Padding(1, 2).
		Width(72)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog.Render(b.String()))
}

func (m *Model) renderQuitConfirm() string {
	var b strings.Builder
	b.WriteString(activeStyle.Render("Quit aiman?") + "\n\n")
	b.WriteString("Any sessions creating or terminating in the background\n")
	b.WriteString("will continue — only the dashboard closes.\n\n")
	b.WriteString(activeStyle.Render("[y]") + " Quit  " + activeStyle.Render("[n / esc]") + " Cancel")

	dialog := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("241")).
		Padding(1, 2).
		Width(54)

	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog.Render(b.String()))
}

func (m *Model) renderRestartConfirm() string {
	if s := m.restartingSession; s != nil && s.IsLegacyTmux() {
		return m.renderLegacyRestartConfirm(*s)
	}
	var b strings.Builder
	b.WriteString(activeStyle.Render("Confirm Session Restart") + "\n\n")
	b.WriteString(fmt.Sprintf("Session %q is currently active.\n", m.restartingSession.TerminalName))
	if known := m.sessionCfg.Agent; known != nil {
		b.WriteString(fmt.Sprintf("The current agent writes a handoff, then %s resumes in its place.\n\n", known.Name))
	} else {
		b.WriteString("The current agent writes a handoff, then the agent you pick starts and is told to read it. Choose a different agent to switch.\n\n")
	}
	b.WriteString("Do you want to proceed?\n\n")
	b.WriteString(activeStyle.Render("[y]") + " same agent  " + activeStyle.Render("[S]") + " switch agent  " + activeStyle.Render("[n]") + " No")

	dialog := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		Padding(1, 2).
		Width(60)

	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog.Render(b.String()))
}

func (m *Model) renderErrorDialog() string {
	var b strings.Builder
	b.WriteString(failStyle.Render("Error") + "\n\n")
	b.WriteString(m.lastError + "\n\n")
	b.WriteString("Press any key to return.")

	dialog := lipgloss.NewStyle().
		Border(lipgloss.DoubleBorder()).
		BorderForeground(lipgloss.Color("196")).
		Padding(1, 2).
		Width(60)

	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog.Render(b.String()))
}

func (m *Model) renderTriggerDetailsView() string {
	var b strings.Builder
	b.WriteString(activeStyle.Render("Trigger Details") + "\n\n")
	b.WriteString(m.triggerDetailsVP.View() + "\n\n")
	b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Render("esc/q: back • up/down: scroll"))

	style := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		Padding(1, 2).
		Width(m.width - 8).
		Height(m.height - 8)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, style.Render(b.String()))
}

func (m *Model) renderLoadingView() string {
	msg := m.loadingMsg
	if msg == "" {
		msg = "Loading..."
	}
	style := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		Padding(1, 2).
		Width(50)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, style.Render(msg))
}

func (m *Model) handleMainUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case attachMsg:
		return m, execAttach(msg)
	case attachDoneMsg:
		return m.applyAttachDone(msg, cmds)
	case paneTickMsg:
		return m.applyPaneTick(msg, cmds)
	case gitTickMsg:
		cmds = append(cmds, tickGit())
		if m.state == viewStateLoading {
			return m, tea.Batch(cmds...)
		}
		if it, ok := m.selectedSessionItem(); ok {
			s := it.session
			if !m.skipSessionPolling(s.ID) {
				cmds = append(cmds, m.fetchGitStatus(s, fetchBackground))
			}
		}
	case gitStatusMsg:
		delete(m.gitInFlight, msg.session)
		cmds = append(cmds, m.drainPending())
		if msg.members != nil {
			m.applyMemberGitStatus(msg.session, msg.members)
		}
		if msg.session == m.activeSession {
			if msg.err == nil {
				m.gitStatus = msg.status
				m.lastGitStatusUpdate = time.Now()
			} else {
				m.log("Git status error for %s: %v", msg.session, msg.err)
			}
		}
	case paneOutputMsg:
		return m.applyPaneOutput(msg, cmds)
	case inputHintMsg:
		return m.applyInputHint(msg, cmds)
	case classifyProbeMsg:
		m.aiLoading = false
		if msg.err != nil {
			m.aiError = msg.err.Error()
			return m, m.showToast("⚠️  classify: "+msg.err.Error(), true, 8*time.Second)
		}
		m.logPersistent("classify %s: %s", msg.session, msg.summary())
		return m, m.showToast(msg.summary(), false, 12*time.Second)

	case aiSummaryMsg:
		return m.applyAISummary(msg, cmds)
	case triggerDetailsMsg:
		m.triggerDetailsLoading = false
		if msg.err != nil {
			m.triggerDetailsError = msg.err.Error()
			m.triggerDetailsVP.SetContent(failStyle.Render(m.triggerDetailsError))
		} else {
			m.triggerDetailsError = ""
			m.triggerDetails = msg.details
			m.triggerDetailsVP.SetContent(m.triggerDetails)
		}
	case snapshotSavedMsg:
		if msg.err != nil {
			return m, m.showToast(fmt.Sprintf("❌ Snapshot failed: %v", msg.err), true, 3*time.Second)
		}
		return m, m.showToast("📸 Snapshot saved", false, 3*time.Second)
	case snapshotBrowserLoadedMsg:
		var sub tea.Model
		var loadCmd tea.Cmd
		sub, loadCmd = m.snapshotBrowser.Update(msg)
		m.snapshotBrowser = sub.(SnapshotBrowserModel)
		return m, loadCmd
	case archivePreviewReadyMsg:
		// Handled globally in Update() before state dispatch — should not reach here.
		return m, nil
	case archiveStepMsg:
		return m, nil
	case archiveStepErrMsg:
		return m, nil
	case archivePaneCapturedMsg:
		return m, nil
	case archiveCleanedMsg:
		return m, nil
	case SetProgramMsg:
		m.Program = msg.Program
		return m, nil
	case checkResultMsg:
		// A doctor check finished after the dashboard opened. The footer shows
		// these permanently, so it is the natural place for them to land.
		m.applyCheckResult(usecase.CheckResult(msg))
		return m, nil
	case tea.KeyPressMsg:
		m, cmd, handled := m.handleMainKeyMsg(msg)
		if handled {
			return m, cmd
		}
	}

	// Cursor blinks and other non-key messages belong to the reply field
	// while it is focused. Keys are already handled above.
	if m.focus == focusPrompt {
		if _, isKey := msg.(tea.KeyPressMsg); !isKey {
			m.ensurePromptInput()
			var cmd tea.Cmd
			m.promptInput, cmd = m.promptInput.Update(msg)
			cmds = append(cmds, cmd)
		}
	}
	if m.focus == focusTodos && m.todoEdit != nil {
		if _, isKey := msg.(tea.KeyPressMsg); !isKey {
			m.ensureTodoInput()
			var cmd tea.Cmd
			m.todoInput, cmd = m.todoInput.Update(msg)
			cmds = append(cmds, cmd)
		}
	}

	return m.forwardToFocused(msg, cmds)
}

func (m *Model) applyPaneTick(msg paneTickMsg, cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	cmds = append(cmds, tickPane())

	// Don't make SSH calls while we're in a loading/provisioning state —
	// the restart goroutine is already using the same ControlMaster socket
	// and concurrent access causes "Failed to connect to new control master" races.
	if m.state == viewStateLoading {
		return m, tea.Batch(cmds...)
	}

	// On first tick, land on a session row, not a group header.
	if m.initialLoad {
		m.initialLoad = false
		if _, ok := m.selectedSessionItem(); !ok {
			m.selectFirstSessionRow()
		}
		if it, ok := m.selectedSessionItem(); ok {
			s := it.session
			m.activeSession = previewKey(s)
			m.paneOutput = "Loading..."
			m.setPreviewContent()
			var usageCmd tea.Cmd
			if !m.skipSessionPolling(s.ID) {
				usageCmd = m.maybeFetchUsage(s, false)
			}
			cmds = append(cmds, m.queuePreview(s), m.fetchGitStatus(s, fetchForeground), m.fetchTodosCmd(s), m.fetchCIStatusCmd(s), usageCmd, m.transcriptSelected(s))
		}
	} else if m.currentTab == tabSessions {
		if it, ok := m.selectedSessionItem(); ok {
			s := it.session
			if m.activeSession != previewKey(s) {
				m.activeSession = previewKey(s)
			}
			// Skip sessions being created (no terminal yet) or terminated
			// (terminal going away).
			if !m.skipSessionPolling(s.ID) {
				// Git/PR refresh is on a 30s ticker (gitTickMsg) and on session change, not every pane poll.
				cmds = append(cmds, m.queuePreviewTick(s), m.transcriptTick(s))
				// Open or close activity streams as the PTY session set changes.
				if cmd := m.ensureSessionStreams(); cmd != nil {
					cmds = append(cmds, cmd)
				}
				// Keep the previewed session rendering at the panel's size.
				// Driven from the poll rather than from each place the
				// selection or window size changes, so every path is covered.
				if cmd := m.schedulePreviewFit(s); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
		}
	}
	return m.forwardToFocused(msg, cmds)
}

// hasLoadedPane reports whether the preview is showing real captured output, as
// opposed to the placeholder it starts on or nothing at all.
func (m *Model) hasLoadedPane() bool {
	out := strings.TrimSpace(m.paneOutput)
	return out != "" && out != "Loading..."
}

func (m *Model) applyPaneOutput(msg paneOutputMsg, cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	if msg.session == m.activeSession {
		if msg.err != nil {
			// Transient pane-unavailability errors (session restarting, serve
			// starting up) are silently ignored — the next tick will retry.
			errStr := msg.err.Error()
			isTransient := strings.Contains(errStr, "can't find pane") ||
				strings.Contains(errStr, "no server running") ||
				strings.Contains(errStr, "failed to connect to server")
			// Swallowing one only makes sense when there is a previous pane worth
			// holding on screen. With nothing loaded yet the placeholder is all the
			// user ever sees, and a session pointed at the wrong backend fails this
			// way on every tick — so the preview sat at "Loading…" forever with no
			// hint that anything was wrong.
			if (isTransient && m.hasLoadedPane()) || m.transcriptPreviewActive() {
				return m.forwardToFocused(msg, cmds)
			}
			// Non-transient errors are shown in the viewport.
			newOutput := failStyle.Render("Failed to capture pane: " + errStr)
			if newOutput != m.paneOutput {
				m.paneOutput = newOutput
				m.setPreviewContent()
			}
			return m.forwardToFocused(msg, cmds)
		}

		newOutput := msg.output
		// The transcript owns the viewport; the capture is kept for
		// terminal mode, change detection and yank.
		if m.transcriptPreviewActive() {
			if newOutput != "Loading..." {
				m.firstLoad[msg.session] = true
			}
			m.paneOutput = newOutput
			return m.forwardToFocused(msg, cmds)
		}

		// Follow the tail unless the user has scrolled up. AtBottom alone
		// misses a window shrink: the old offset is then short of the new
		// bottom, and restoring it freezes the preview on the old rows.
		follow := m.previewFollowing || m.viewport.AtBottom()
		yOffset := m.viewport.YOffset()
		isFirstLoad := !m.firstLoad[msg.session] && newOutput != "Loading..." && msg.err == nil
		if isFirstLoad {
			follow = true
			m.firstLoad[msg.session] = true
		}

		// Only update viewport content when it actually changed.
		if newOutput != m.paneOutput || isFirstLoad {
			m.paneOutput = newOutput
			m.setPreviewContent()
			if follow {
				m.viewport.GotoBottom()
				m.previewFollowing = true
			} else {
				m.viewport.SetYOffset(yOffset)
				m.previewFollowing = m.viewport.AtBottom()
			}
		}
	}
	return m.forwardToFocused(msg, cmds)
}

func (m *Model) applyInputHint(msg inputHintMsg, cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	// Update list items with input hint when enabled
	if m.cfg.Features.InputPromptDetection {
		// Track how long this session has been continuously "busy".
		// If it exceeds the liveness threshold, flag it as stale so the user
		// knows the agent may be hung rather than actively thinking.
		const livenessThreshold = 5 * time.Minute
		key := msg.key()
		if msg.activity == "busy" {
			if _, tracked := m.busySince[key]; !tracked {
				m.busySince[key] = time.Now()
			} else if time.Since(m.busySince[key]) > livenessThreshold {
				msg.activity = "stale"
			}
		} else {
			// Session is no longer busy — reset the watchdog clock.
			delete(m.busySince, key)
		}

		items := m.list.Items()
		for idx, it := range items {
			if sessItem, ok := it.(item); ok && !sessItem.header {
				if hintMatches(msg, sessItem.session) {
					sessItem.needsInput = msg.needsInput
					sessItem.activity = msg.activity
					items[idx] = sessItem
					break
				}
			}
		}
		m.list.SetItems(items)
	}
	return m.forwardToFocused(msg, cmds)
}

// attachMasterCloseTimeout bounds closing the attach master after a detach.
const attachMasterCloseTimeout = 10 * time.Second

// attachMasterClosedMsg carries the result of closing the attach master.
type attachMasterClosedMsg struct{ err error }

// execAttach runs the attach command and, once it returns, closes its ssh
// master in the background so the laptop's agent is unreachable from the host
// after a detach. The UI never waits on the close.
func execAttach(msg attachMsg) tea.Cmd {
	return tea.ExecProcess(msg.cmd, func(err error) tea.Msg {
		done := attachDoneMsg{err: err}
		if msg.closeMaster != nil {
			ch := make(chan error, 1)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), attachMasterCloseTimeout)
				defer cancel()
				ch <- msg.closeMaster(ctx)
			}()
			done.masterClosed = ch
		}
		return done
	})
}

// waitAttachMasterClosed reports closeMaster's result as a message.
func waitAttachMasterClosed(ch <-chan error) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg { return attachMasterClosedMsg{err: <-ch} }
}

func (m *Model) applyAttachDone(msg attachDoneMsg, cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	closed := waitAttachMasterClosed(msg.masterClosed)
	if msg.err != nil {
		m.lastError = attachFailure(msg)
		m.state = viewStateError
		return m, closed
	}
	cmds = append(cmds, closed)
	m.state = viewStateMain
	if sel := m.list.SelectedItem(); sel != nil {
		s := sel.(item).session
		m.activeSession = previewKey(s)
		m.paneOutput = "Loading..."
		m.setPreviewContent()
		cmds = append(cmds, tickPane(), m.queuePreview(s), m.transcriptSelected(s))
	} else {
		// Keep the poll chain alive: tickPane is self-perpetuating, so dropping
		// it here would leave the preview frozen until the next event.
		cmds = append(cmds, tickPane())
	}
	return m, tea.Batch(cmds...)
}

func (m *Model) applyAISummary(msg aiSummaryMsg, cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	m.aiLoading = false
	if msg.err != nil {
		if errors.Is(msg.err, domain.ErrIntelligenceUnavailable) {
			m.aiError = "AI unavailable — enable in config and ensure Ollama is running (brew install ollama)"
		} else {
			m.aiError = fmt.Sprintf("AI error: %v", msg.err)
		}
		return m, m.showToast("⚠️  "+m.aiError, true, 10*time.Second)
	} else if msg.summary != nil {
		// Reported as a toast rather than held in a panel: the AI section the
		// summary used to live in is gone, and `i` (classify) already answers
		// this way.
		m.aiError = ""
		if text := strings.TrimSpace(msg.summary.Summary); text != "" {
			return m, m.showToast(text, false, 20*time.Second)
		}
	}
	return m.forwardToFocused(msg, cmds)
}

// forwardToFocused hands the message to the component that owns it — the session or
// daemon list, the preview viewport, or the embedded terminal — and issues follow-up
// fetches when the selection changed as a result.
func (m *Model) forwardToFocused(msg tea.Msg, cmds []tea.Cmd) (tea.Model, tea.Cmd) {
	// A reply owns the selection. List keys and clicks must not move it,
	// or the note would leave with no visible target.
	if m.focus == focusPrompt {
		return m.forwardWhileReplying(msg, cmds)
	}
	// Capture list selection changes to trigger immediate fetch
	oldSelID := ""
	oldHeader := false
	if oldSel, ok := m.list.SelectedItem().(item); ok {
		if oldSel.header {
			oldHeader = true
		} else {
			oldSelID = oldSel.session.ID
		}
	}
	oldDaemonKey := ""
	if oldDaemon, ok := m.daemonList.SelectedItem().(daemonItem); ok {
		oldDaemonKey = domain.DaemonKey(oldDaemon.daemon.RemoteHost, oldDaemon.daemon.Kind)
	}

	var cmd tea.Cmd

	// If it's a mouse event, only forward to the component under the cursor
	if mouseMsg, ok := msg.(tea.MouseMsg); ok {
		mo := mouseMsg.Mouse()
		m.log("Mouse X: %d, Y: %d, Button: %v, Width: %d",
			mo.X, mo.Y, mo.Button, m.width)
		if mo.X < (m.width/3 + 4) {
			if m.currentTab == tabSessions {
				m.list, cmd = m.list.Update(msg)
			} else {
				m.daemonList, cmd = m.daemonList.Update(msg)
			}
			cmds = append(cmds, cmd)
		} else {
			m.viewport, cmd = m.viewport.Update(msg)
			cmds = append(cmds, cmd)
			if _, wheel := msg.(tea.MouseWheelMsg); wheel {
				m.previewFollowing = m.viewport.AtBottom()
			}
		}
	} else {
		// Non-mouse messages go to the list. Keys stay there: the viewport
		// pager is not a second handler for the same keystroke.
		if m.currentTab == tabSessions {
			m.list, cmd = m.list.Update(msg)
		} else {
			m.daemonList, cmd = m.daemonList.Update(msg)
		}
		cmds = append(cmds, cmd)

		// Keys never reach the preview viewport: its pager treats k/up/b/u as
		// scrolling and pins the view off the tail. Preview movement is
		// handlePreviewKey.
		if _, isKey := msg.(tea.KeyPressMsg); !isKey {
			m.viewport, cmd = m.viewport.Update(msg)
			cmds = append(cmds, cmd)
		}
	}

	switch m.currentTab {
	case tabSessions:
		newSel := m.list.SelectedItem()
		var selItem item
		newSelID := ""
		newHeader := false
		if typedSel, ok := newSel.(item); ok {
			selItem = typedSel
			newHeader = selItem.header
			if !newHeader {
				newSelID = selItem.session.ID
			}
		}
		if newHeader {
			if !oldHeader {
				m.swapPromptDraft(oldSelID, "")
				m.activeSession = ""
				m.gitStatus = domain.GitStatus{}
				m.lastGitStatusUpdate = time.Time{}
				m.paneOutput = ""
				m.viewport.SetContent("")
			}
		} else if oldSelID != newSelID && newSelID != "" {
			m.swapPromptDraft(oldSelID, newSelID)
			s := selItem.session
			m.activeSession = previewKey(s)
			m.gitStatus = domain.GitStatus{} // Clear old status
			m.lastGitStatusUpdate = time.Time{}
			m.paneOutput = "Loading..."
			m.previewFollowing = true
			m.setPreviewContent()
			// While a session is being created or torn down there is nothing to fetch —
			// the preview panel shows that progress instead.
			if !m.skipSessionPolling(s.ID) {
				usageCmd := m.maybeFetchUsage(s, false)
				cmds = append(cmds, m.queuePreview(s), m.fetchGitStatus(s, fetchForeground), usageCmd, m.feedIntelFetch(s, fetchForeground), m.transcriptSelected(s))
			}
			cmds = append(cmds, m.fetchTodosCmd(s), m.fetchCIStatusCmd(s))
		}
	case tabDaemons:
		newSel := m.daemonList.SelectedItem()
		var selDaemon daemonItem
		newDaemonKey := ""
		if typedSel, ok := newSel.(daemonItem); ok {
			selDaemon = typedSel
			newDaemonKey = domain.DaemonKey(selDaemon.daemon.RemoteHost, selDaemon.daemon.Kind)
		}
		if oldDaemonKey != newDaemonKey && newDaemonKey != "" {
			d := selDaemon.daemon
			kind := remotesvc.Kind(d.Kind)
			if kind == "" {
				kind = remotesvc.KindTrigger
			}
			m.paneOutput = "Loading " + string(kind) + " logs..."
			m.setPreviewContent()
			cmds = append(cmds, m.probeKey(d.RemoteHost, kind))
		}
	}

	return m, tea.Batch(cmds...)
}

func (m *Model) handleMainKeyMsg(msg tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	if m.focus == focusList && m.currentTab == tabSessions {
		if cmd, handled := m.handleTranscriptFocusKey(msg); handled {
			return m, cmd, true
		}
	}
	if m.focus != focusList {
		if model, cmd, handled := m.handleFocusedKey(msg); handled {
			return model, cmd, true
		}
	}
	lst := &m.list
	if m.currentTab == tabDaemons {
		lst = &m.daemonList
	}
	switch lst.FilterState() {
	case list.Filtering:
		// Keys belong to the list filter input, including esc (cancel) and q.
		return m, nil, false
	case list.FilterApplied:
		if msg.String() == "esc" {
			lst.ResetFilter()
			return m, nil, true
		}
	}

	// Background create/restart entries block session actions. ctrl+k cancels
	// an in-flight operation or dismisses a failed placeholder, instead of
	// running terminate. Skip this on the Daemons tab so service keys still
	// work while a session is creating.
	if m.currentTab != tabDaemons {
		if sel := m.list.SelectedItem(); sel != nil {
			if si, ok := sel.(item); ok {
				if cs, creating := m.creatingSessions[si.session.ID]; creating {
					switch msg.String() {
					case "ctrl+k":
						wasRestart := cs.restart
						m.cancelBackgroundOperation(si.session.ID)
						toast := "⏹️  Creation canceled."
						if wasRestart {
							toast = "⏹️  Restart canceled."
						}
						return m, m.showToast(toast, false, 3*time.Second), true
					case "s", "ctrl+r", "c", "t", "v", "V", "p", "i", "ctrl+a", "ctrl+y", "ctrl+s", "a", "w", "y", "Y", "ctrl+p", "ctrl+t":
						waitMsg := "⚠️  This session is still being created — wait for it to finish, or press ctrl+k to cancel."
						if cs.restart {
							waitMsg = "⚠️  This session is still restarting — wait for it to finish, or press ctrl+k to cancel."
						}
						return m, m.showToast(waitMsg, true, 4*time.Second), true
					}
				}
				if m.isTerminatingSession(si.session.ID) {
					switch msg.String() {
					case "s", "ctrl+r", "c", "t", "v", "V", "p", "i", "ctrl+a", "ctrl+y", "ctrl+s", "a", "w", "y", "Y", "ctrl+k", "ctrl+p", "ctrl+t":
						return m, m.showToast("⚠️  This session is being terminated.", true, 4*time.Second), true
					}
				}
			}
		}
	}

	if m.currentTab == tabSessions {
		switch msg.String() {
		case "ctrl+p":
			return m, m.enterPromptFocus(), true
		case "ctrl+t":
			m.enterTodoFocus()
			return m, nil, true
		case "ctrl+e":
			m.enterFeedFocus()
			return m, nil, true
		case "?":
			m.showKeys = !m.showKeys
			if m.width > 0 && m.height > 0 {
				m.applySessionChrome()
			}
			return m, nil, true
		}
	}
	if m.currentTab == tabSessions {
		if cmd, handled := m.handleTranscriptKey(msg); handled {
			return m, cmd, true
		}
	}
	if model, handled := m.handlePreviewKey(msg); handled {
		return model, nil, true
	}
	if model, cmd, handled := m.handleNavigationKey(msg); handled {
		return model, cmd, true
	}
	return m.handleSessionActionKey(msg)
}

// handlePreviewKey handles keys that move around the output panel or the debug console.
func (m *Model) handlePreviewKey(msg tea.KeyMsg) (tea.Model, bool) {
	if msg.String() == "G" || msg.String() == "end" {
		m.viewport.GotoBottom()
		m.previewFollowing = true
		return m, true
	}

	// Scroll the preview panel. Use [ / ] (or shift+arrow as fallback) so that
	// the keybindings are not intercepted by the local terminal emulator.
	// Plain pgup/pgdown also scroll the preview when the console is not open.
	switch msg.String() {
	case "[", "shift+up":
		m.scrollPreview(func() { m.viewport.ScrollUp(3) })
		return m, true
	case "]", "shift+down":
		m.scrollPreview(func() { m.viewport.ScrollDown(3) })
		return m, true
	case "left":
		m.viewport.ScrollLeft(previewPanStep)
		return m, true
	case "right":
		m.viewport.ScrollRight(previewPanStep)
		return m, true
	case "shift+pgup":
		m.scrollPreview(m.viewport.PageUp)
		return m, true
	case "shift+pgdown":
		m.scrollPreview(m.viewport.PageDown)
		return m, true
	case "pgup":
		if !m.consoleOpen {
			m.scrollPreview(m.viewport.PageUp)
			return m, true
		}
	case "pgdown":
		if !m.consoleOpen {
			m.scrollPreview(m.viewport.PageDown)
			return m, true
		}
	}

	if msg.String() == "`" {
		m.consoleOpen = !m.consoleOpen
		m.log("Console toggled: %v", m.consoleOpen)
		if m.consoleOpen {
			// Initialize console viewport
			consoleHeight := m.height / 3
			if consoleHeight < 5 {
				consoleHeight = 5
			}
			if consoleHeight > 20 {
				consoleHeight = 20
			}
			m.consoleViewport = viewport.New(viewport.WithWidth(m.width-6), viewport.WithHeight(consoleHeight-4))
			m.consoleViewport.SetContent(wrapLines(m.consoleLog, m.width-6))
			m.consoleViewport.GotoBottom()
		}
		return m, true
	}
	// Handle console scrolling when open
	if m.consoleOpen {
		switch msg.String() {
		case "up", "k":
			m.consoleViewport.ScrollUp(1)
			return m, true
		case "down", "j":
			m.consoleViewport.ScrollDown(1)
			return m, true
		case "pgup":
			m.consoleViewport.PageUp()
			return m, true
		case "pgdown":
			m.consoleViewport.PageDown()
			return m, true
		}
	}
	return m, false
}

// previewPanStep is how far ←/→ move across a capture wider than the panel.
// It matches the viewport's own default horizontal step.
const previewPanStep = 6

// scrollPreview runs a viewport scroll and then records whether it landed
// on the tail. Landing short of the tail stops later captures from yanking
// the view back down.
func (m *Model) scrollPreview(scroll func()) {
	scroll()
	m.previewFollowing = m.viewport.AtBottom()
}

// handleNavigationKey handles keys that change what the dashboard is showing rather than
// acting on a session: tab switching, mouse reporting, starting a session, filtering,
// the admin menu, and quitting.
func (m *Model) handleNavigationKey(msg tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	if msg.String() == "tab" {
		if m.currentTab == tabSessions {
			m.currentTab = tabDaemons
			if d, ok := m.selectedDaemon(); ok {
				kind := remotesvc.Kind(d.Kind)
				if kind == "" {
					kind = remotesvc.KindTrigger
				}
				m.paneOutput = "Loading " + string(kind) + " logs..."
				m.setPreviewContent()
				return m, m.probeKey(d.RemoteHost, kind), true
			}
		} else {
			m.currentTab = tabSessions
		}
		return m, nil, true
	}
	if msg.String() == "ctrl+m" {
		m.mouseEnabled = !m.mouseEnabled
		m.viewport.MouseWheelEnabled = m.mouseEnabled
		if m.mouseEnabled {
			m.log("Mouse reporting enabled (scrolling active)")
		} else {
			m.log("Mouse reporting disabled (native selection unlocked)")
		}
		return m, nil, true
	}
	if msg.String() == "n" {
		m.beginNewSession()
		return m, nil, true
	}
	if msg.String() == "N" {
		r, ok := m.defaultRemote()
		if !ok {
			m.log("no remote configured")
			return m, nil, true
		}
		m.selectedRemote = r
		m.resetSessionCfg(domain.SessionConfig{AdHoc: true, PromptFree: true, Quick: true})
		m.loadingMsg = "Scanning agents on " + r.Host + "..."
		m.loadingNext = viewStateAgentPicker
		m.state = viewStateLoading
		return m, m.fetchAgents(), true
	}
	if m.currentTab == tabSessions {
		if it, ok := m.list.SelectedItem().(item); ok {
			if it.header && (msg.String() == "enter" || msg.String() == " " || msg.String() == "space") {
				return m.toggleSelectedGroupCollapsed()
			}
			if !it.header && it.hasChildren && (msg.String() == " " || msg.String() == "space") {
				return m.toggleSelectedSessionCollapsed()
			}
		}
	}
	if msg.String() == "e" {
		if it, ok := m.list.SelectedItem().(item); ok && it.header {
			if it.pinned {
				return m, nil, true
			}
			return m.startRenameGroup(it)
		}
		it, ok := m.selectedSessionItem()
		if !ok {
			return m, nil, true
		}
		initial := it.session.Name
		if initial == "" {
			initial = it.session.TerminalName
		}
		m.genericInput = NewTextInputModel("Rename session", "name", initial)
		m.genericInput.textInput.CharLimit = 48
		m.renamingSessionID = it.session.ID
		m.state = viewStateRenameSession
		return m, m.genericInput.Init(), true
	}
	if sessionRowKey(msg.String()) && m.currentTab == tabSessions {
		return m, m.sessionRowAction(msg.String()), true
	}
	if msg.String() == "g" {
		it, ok := m.selectedSessionItem()
		if !ok {
			return m, nil, true
		}
		return m.startAssignGroup(it.session)
	}
	if msg.String() == "f" && len(m.cfg.Remotes) > 1 {
		hosts := []string{""} // "" = all
		for _, r := range m.cfg.Remotes {
			hosts = append(hosts, r.Host)
		}
		idx := 0
		for i, h := range hosts {
			if h == m.remoteFilter {
				idx = i
				break
			}
		}
		m.remoteFilter = hosts[(idx+1)%len(hosts)]
		m.applyRemoteFilter()
		return m, nil, true
	}
	if msg.String() == "m" {
		m.state = viewStateMenu
		return m, nil, true
	}
	if msg.String() == "$" && m.currentTab == tabSessions {
		return m, m.enterUsageView(), true
	}
	if msg.String() == "U" && m.currentTab == tabSessions && m.hint != nil {
		m.enterSelfUpdate(m.hint.Tag)
		return m, nil, true
	}
	if msg.String() == "O" && m.currentTab == tabSessions {
		return m, m.enterOverview(), true
	}
	if msg.String() == "F" && m.currentTab == tabSessions {
		return m, m.enterFeedPage(), true
	}
	if msg.String() == "q" || msg.String() == "esc" {
		m.state = viewStateQuitConfirm
		return m, nil, true
	}
	if msg.String() == "ctrl+c" {
		return m, tea.Quit, true
	}
	return m, nil, false
}

// handleSessionActionKey handles keys that act on the selected session — attaching,
// restarting, terminating, copying output, tunnels, snapshots, and AI insight.
// handleSessionActionKey handles keys that open or copy from the selected session:
// attaching a terminal, opening VS Code, and copying output or the local path.
func (m *Model) handleSessionActionKey(msg tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	switch msg.String() {
	case "ctrl+s", "a", "v", "y", "Y", "p", "w":
		if _, ok := m.selectedSessionItem(); !ok {
			return m, nil, true
		}
	}
	if msg.String() == "w" {
		return m, m.handleWatchKey(), true
	}
	if msg.String() == "ctrl+s" || msg.String() == "a" {
		if sel := m.list.SelectedItem(); sel != nil {
			s := sel.(item).session
			remote, ok := resolveRemote(m.cfg, s)
			if !ok {
				return m, nil, true
			}
			if s.IsLegacyTmux() {
				return m, m.legacyTmuxToast(s), true
			}
			mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
			// Serve revives a dead holder with the agent's native resume
			// flag; an old serve falls back to the laptop revive.
			revived, rerr := reviveForAttach(remote, &s, usecase.ReviveOptions{NoUpdateGuard: !m.cfg.AgentUpdateGuards()})
			if rerr != nil {
				m.showSessionActionError(fmt.Sprintf("Cannot attach: %v (use 's' to restart the session instead)", rerr))
				return m, nil, true
			}
			if revived {
				m.log("revived pty session %s from agent resume", s.ID)
				time.Sleep(2 * time.Second) // give the agent a moment to boot
			}
			c := mgr.AttachPTYSession(s.ID)
			m.loadingMsg = fmt.Sprintf("Connecting to session %s...", s.TerminalName)
			m.loadingNext = viewStateMain
			m.state = viewStateLoading
			return m, tea.Sequence(
				tea.Tick(150*time.Millisecond, func(t time.Time) tea.Msg {
					return attachMsg{cmd: c, closeMaster: mgr.CloseAttachMaster}
				}),
			), true
		}
	}
	if msg.String() == "v" {
		if sel := m.list.SelectedItem(); sel != nil {
			s := sel.(item).session
			if s.LocalPath != "" {
				_, err := exec.LookPath("code")
				if err != nil {
					m.lastError = "The VS Code CLI 'code' was not found in your PATH."
					m.state = viewStateVSCodeError
					return m, nil, true
				}
				err = exec.Command("code", s.LocalPath).Start() // #nosec G204
				if err != nil {
					m.lastError = fmt.Sprintf("Failed to start VS Code: %v", err)
					m.state = viewStateVSCodeError
					return m, nil, true
				}
			}
		}
	}
	if msg.String() == "y" {
		if m.yankSessionOutputToClipboard(false) {
			return m, nil, true
		}
	}
	if msg.String() == "Y" {
		if m.yankSessionOutputToClipboard(true) {
			return m, nil, true
		}
	}
	if msg.String() == "p" {
		m.log("p pressed")
		if sel := m.list.SelectedItem(); sel != nil {
			s := sel.(item).session
			m.log("Selected session: %s, LocalPath: %s", s.TerminalName, s.LocalPath)
			if s.LocalPath == "" {
				m.log("ERROR: No local path")
				m.lastError = "No local sync path available for this session"
				m.state = viewStateVSCodeError
				return m, nil, true
			}

			if err := copyStringToSystemClipboard(s.LocalPath); err != nil {
				m.log("ERROR: clipboard: %v", err)
				m.lastError = fmt.Sprintf("Could not copy to clipboard: %v", err)
				m.state = viewStateVSCodeError
				return m, nil, true
			}
			m.log("Copied local path to clipboard: %s", s.LocalPath)

			// Detect current terminal app and open a new window there (Warp: copy only + notification)
			termProgram := os.Getenv("TERM_PROGRAM")
			m.log("Terminal program: %s", termProgram)
			var script string

			switch termProgram {
			case "iTerm.app":
				// iTerm2
				cmd := fmt.Sprintf("cd %s && clear", shellx.Quote(s.LocalPath))
				script = fmt.Sprintf(`tell application "iTerm"
	create window with default profile
	tell current session of current window
		write text %q
	end tell
end tell`, cmd)
			case "WarpTerminal":
				// Path is already on clipboard; optional desktop notification
				script = `display notification "Local path copied to clipboard" with title "Aiman"`
			case "Apple_Terminal":
				// Terminal.app
				cmd := fmt.Sprintf("cd %s && clear", shellx.Quote(s.LocalPath))
				script = fmt.Sprintf(`tell application "Terminal"
	do script %q
	activate
end tell`, cmd)
			default:
				// Copy only (e.g. Cursor/VS Code integrated terminal, SSH, tmux) — do not spawn Terminal.app
				script = ""
			}

			if runtime.GOOS == "darwin" && script != "" {
				m.log("Executing AppleScript for %s...", termProgram)
				m.log("Script: %s", script)
				cmd := exec.Command("osascript", "-e", script)
				output, err := cmd.CombinedOutput()
				if err != nil {
					m.log("ERROR: osascript failed: %v", err)
					m.log("Output: %s", string(output))
					m.lastError = fmt.Sprintf("Failed to open terminal: %v\nOutput: %s", err, string(output))
					m.state = viewStateVSCodeError
					return m, nil, true
				}
				if len(output) > 0 {
					m.log("osascript output: %s", string(output))
				}
				m.log("AppleScript completed successfully")
			}
		} else {
			m.log("ERROR: No session selected")
		}
		return m, nil, true
	}
	return m.handleSessionManageKey(msg)
}

// handleSessionManageKey handles keys that change a session's state: restarting, changing
// directory scope, tunnels, status refresh, snapshots, archiving, termination, and trigger
// details.
// handleIntelligenceKey serves the two on-demand AI actions.
//
//	i  classify the session: deterministic rules and the model, side by side
//	I  summarise the session, which "i" used to do
//
// Split out of handleSessionManageKey to keep that function under the
// complexity gate; it is already the largest key handler in the dashboard.
func (m *Model) handleIntelligenceKey(msg tea.KeyMsg) (tea.Cmd, bool) {
	if m.currentTab == tabDaemons {
		return nil, false
	}
	key := msg.String()
	if key != "i" && key != "I" {
		return nil, false
	}
	sel := m.list.SelectedItem()
	if sel == nil {
		return nil, false
	}
	if m.aiLoading {
		return nil, true
	}
	s := sel.(item).session
	m.aiLoading = true
	m.aiError = ""
	if key == "I" {
		return summariseSessionCmd(m.cfg, m.intelligence, s), true
	}
	// Classify rather than summarise: the rules and the model both answer, so
	// their disagreements are visible. That is the evidence for whether the
	// model tier is worth running automatically.
	return classifySessionCmd(m.cfg, m.intelligence, s, m.sinceLastOutput(s.ID)), true
}

// prepareRestartTarget sets m.restartingSession, m.selectedRemote, and the
// base m.sessionCfg for a restart-style resume of s. Shared by the "s"/"S"
// key handler and the revive-worktree flow — both eventually call
// restartSession(), which reads exactly this state. Callers still need to
// set m.sessionCfg.Agent themselves once the agent is known or chosen.
func (m *Model) prepareRestartTarget(s domain.Session) {
	if remote, ok := resolveRemote(m.cfg, s); ok {
		m.selectedRemote = remote
	}
	m.restartingSession = &s
	m.legacyStoppedID = ""
	m.sessionCfg = domain.SessionConfig{
		IssueKey:   s.IssueKey,
		Branch:     s.Branch,
		Repo:       domain.Repo{Name: s.RepoName, URL: ""},
		RemoteHost: s.RemoteHost,
		Directory:  "",
		PromptFree: true,
	}
	if m.selectedRemote.Host != "" {
		m.sessionCfg.RemoteHost = m.selectedRemote.Host
	}
}

// startBackgroundRestart runs a restart/revive of m.restartingSession in the
// background, mirroring background session creation: the session's row shows
// progress in the preview panel while the dashboard stays fully usable, and
// the row swaps to the finished session when the restart lands. Callers must
// have set m.restartingSession, m.sessionCfg (including .Agent), and
// m.selectedRemote — prepareRestartTarget plus an agent choice does all three.
func (m *Model) startBackgroundRestart() tea.Cmd {
	s := m.restartingSession
	if s == nil {
		return nil
	}
	if _, ok := m.creatingSessions[s.ID]; ok {
		return m.showToast("⚠️  This session is already being restarted.", true, 3*time.Second)
	}

	placeholder := *s
	placeholder.Status = domain.SessionStatusProvisioning
	if m.sessionCfg.Agent != nil {
		placeholder.AgentName = m.sessionCfg.Agent.Name
	}
	m.creatingSessions[s.ID] = &creatingSession{
		placeholder: placeholder,
		cfg:         m.sessionCfg,
		remote:      m.selectedRemote,
		restart:     true,
	}

	// A restart replaces an existing row; a revive adds a new one.
	replaced := false
	for i := range m.allSessions {
		if m.allSessions[i].ID == s.ID {
			m.allSessions[i] = placeholder
			replaced = true
			break
		}
	}
	if !replaced {
		m.allSessions = append(m.allSessions, placeholder)
	}
	m.applyRemoteFilter()

	// Select the row so its progress steps show in the preview panel; the
	// user can navigate away at any time.
	items := m.list.Items()
	for i, it := range items {
		if si, ok := it.(item); ok && si.session.ID == s.ID {
			m.list.Select(i)
			break
		}
	}
	m.state = viewStateMain
	return m.restartSession(s.ID)
}

// startAgentPickerRestart shows the manual agent-picker restart flow: used
// when the session's agent identity can't be resolved automatically (no
// known AgentName, and no vendor hint from a hook sidecar), or the user
// explicitly asked to switch agents with "S". Callers must have already set
// m.restartingSession and m.sessionCfg.
func (m *Model) startAgentPickerRestart() (tea.Model, tea.Cmd) {
	m.loadingMsg = "Scanning available agents..."
	m.loadingNext = viewStateRestartAgentPicker
	m.state = viewStateLoading
	return m, m.fetchAgents()
}

// restartSelectedSession starts the restart flow for s. forceSwitch ("S")
// always shows the agent picker.
func (m *Model) restartSelectedSession(selectedSess domain.Session, forceSwitch bool) (tea.Model, tea.Cmd) {
	m.prepareRestartTarget(selectedSess)

	m.log("Preparing to restart session %q (ID: %s)", selectedSess.TerminalName, selectedSess.ID)
	_ = appendDebugLog(fmt.Sprintf("[ui %s] restart triggered: session=%s status=%s\n", time.Now().Format("15:04:05.000"), selectedSess.TerminalName, selectedSess.Status))

	// "S" always means "switch agent": show the picker even when the
	// agent is already known. "s"/"ctrl+r" resolve the last-known agent
	// (from the DB, or inferred from a hook sidecar during discovery)
	// and skip the picker entirely: that is the whole point of
	// reviving a session without re-asking every time.
	var knownAgent *domain.Agent
	if !forceSwitch {
		if resolved, ok := agent.FindKnown(selectedSess.AgentName); ok {
			knownAgent = &resolved
		}
	}
	m.sessionCfg.Agent = knownAgent

	// A live session's pane is about to be replaced either way, so still
	// confirm before touching it; a legacy row confirms that the user stopped
	// its tmux session. Whether that leads to an auto-resume or the picker is
	// decided by handleRestartConfirmUpdate.
	if selectedSess.IsLegacyTmux() || selectedSess.Status == domain.SessionStatusActive || selectedSess.Status == domain.SessionStatusSyncing {
		m.state = viewStateRestartConfirm
		return m, nil
	}

	if knownAgent != nil {
		return m, m.startBackgroundRestart()
	}

	return m.startAgentPickerRestart()
}

func (m *Model) handleSessionManageKey(msg tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	if m.currentTab == tabDaemons {
		switch msg.String() {
		case "ctrl+r", "s":
			return m.runSelectedServiceOp("restart", "Restarting")
		case "ctrl+k":
			return m.runSelectedServiceOp("stop", "Stopping")
		case "i":
			return m.runSelectedServiceOp("install", "Installing")
		case "u":
			return m.runSelectedServiceOp("update", "Updating")
		case "c":
			return m.runSelectedServiceOp("reload", "Reloading")
		case "r":
			if d, ok := m.selectedDaemon(); ok {
				kind := remotesvc.Kind(d.Kind)
				if kind == "" {
					kind = remotesvc.KindTrigger
				}
				m.paneOutput = "Refreshing..."
				m.setPreviewContent()
				return m, m.probeKey(d.RemoteHost, kind), true
			}
			return m, nil, true
		}
	}
	if msg.String() == "V" && m.currentTab == tabSessions {
		return m.startVerify()
	}
	if msg.String() == "ctrl+r" || msg.String() == "s" || msg.String() == "S" {
		if sel := m.list.SelectedItem(); sel != nil {
			model, cmd := m.restartSelectedSession(sel.(item).session, msg.String() == "S")
			return model, cmd, true
		}
	}

	if msg.String() == "c" {
		if sel := m.list.SelectedItem(); sel != nil {
			s := sel.(item).session
			if s.ReviewPR != "" || s.FixPR != "" {
				return m, m.showToast(reviewChangeDirRefusal, true, 5*time.Second), true
			}
			if remote, ok := resolveRemote(m.cfg, s); ok {
				m.selectedRemote = remote
				m.sessionCfg.RemoteHost = remote.Host
			}
			m.changingDirSession = &s
			m.loadingMsg = "Scanning directories..."
			m.loadingNext = viewStateChangeDirPicker
			m.state = viewStateLoading
			// Fetch directories from the session's worktree root
			return m, m.fetchDirectories(s.WorktreePath), true
		}
	}
	if msg.String() == "t" {
		if sel := m.list.SelectedItem(); sel != nil {
			s := sel.(item).session
			m.tunnelSession = &s
			m.tunnelError = ""
			m.tunnelList = list.New(nil, list.NewDefaultDelegate(), 76, 12)
			m.tunnelList.Title = "Tunnels"
			m.tunnelList.SetShowStatusBar(false)
			m.tunnelList.SetFilteringEnabled(false)
			m.state = viewStateTunnelManager
			return m, m.refreshTunnelStatesCmd(s), true
		}
	}
	if msg.String() == "T" {
		if sel := m.list.SelectedItem(); sel != nil {
			s := sel.(item).session
			if s.Mode == domain.SessionModeAutonomous {
				s.Mode = domain.SessionModeInteractive
				m.loadingMsg = "Taking over autonomous session..."
				m.loadingNext = viewStateMain
				m.state = viewStateLoading
				return m, m.recreateMutagenSync(s, false), true
			} else {
				return m, m.showToast("⚠️  Only autonomous sessions can be taken over.", true, 3*time.Second), true
			}
		}
	}
	if msg.String() == "r" {

		// Refresh sessions from all remotes
		m.log("Refreshing sessions...")
		if len(m.cfg.Remotes) > 0 {
			remotes := m.cfg.Remotes // capture for closure
			m.loadingMsg = "Refreshing sessions..."
			m.loadingNext = viewStateMain
			m.state = viewStateLoading
			return m, func() tea.Msg {
				ctx := context.Background()
				var allSessions []domain.Session
				scannedHosts := make(map[string]bool)
				reachableHosts := make(map[string]bool)
				for _, r := range config.UniqueRemotes(remotes) {
					mgr := ssh.NewManager(ssh.Config{Host: r.Host, User: r.User, Root: r.Root})
					if err := mgr.Connect(ctx); err != nil {
						continue
					}
					reachableHosts[r.Host] = true
					sessions, ok := usecase.DiscoverHostSessions(ctx, mgr, mutagen.NewEngine(), r.Host)
					if !ok {
						// See runDiscovery's identical guard (startup.go): a failed
						// scan must not mark this host as scanned, or every DB
						// session for it gets treated as confirmed-dead and
						// disappears from the list until the next successful scan.
						continue
					}
					allSessions = append(allSessions, sessions...)
					scannedHosts[r.Host] = true
				}
				return discoveryResultMsg{
					sessions:       allSessions,
					scannedHosts:   scannedHosts,
					reachableHosts: reachableHosts,
				}
			}, true
		}
		return m, nil, true
	}
	// shift+R refreshes every delegated AWS credential, whatever its remaining lifetime,
	// so the expiry banner is actionable without leaving the dashboard.
	if msg.String() == "R" {
		if m.awsCredRefreshing {
			return m, m.showToast("🔑 AWS credential refresh already running…", false, 3*time.Second), true
		}
		targets := syncedDelegations(m.cfg)
		if len(targets) == 0 {
			return m, m.showToast("No remotes have aws_delegation.sync_credentials enabled.", true, 5*time.Second), true
		}
		m.awsCredRefreshing = true
		m.awsCredentials.externalRefresh = true
		m.log("Refreshing %d delegated AWS credential(s)...", len(targets))
		return m, tea.Batch(
			m.showToast(fmt.Sprintf("🔑 Refreshing %d AWS credential(s)…", len(targets)), false, 5*time.Second),
			renewAllDelegatedCredentialsCmd(m.cfg),
		), true
	}
	if msg.String() == "ctrl+y" {
		if sel := m.list.SelectedItem(); sel != nil {
			m.loadingMsg = "Creating mutagen sync..."
			m.loadingNext = viewStateMain
			m.state = viewStateLoading
			return m, m.recreateMutagenSync(sel.(item).session, false), true
		}
	}
	if cmd, handled := m.handleIntelligenceKey(msg); handled {
		return m, cmd, true
	}
	if msg.String() == "ctrl+a" {
		if sel := m.list.SelectedItem(); sel != nil {
			s := sel.(item).session
			m.archiveSteps = initArchiveSteps()
			m.archiveStepIdx = 0
			m.archivePreview = &archivePreviewData{session: s} // stash session early
			m.state = viewStateArchiveProgress
			return m, tea.Batch(loadArchivePreviewCmd(m.cfg, m.snapshotManager, s), m.provisionSpinner.Tick), true
		}
	}
	if msg.String() == "X" && m.currentTab == tabSessions {
		m.openFinishedGuessConfirm()
		return m, nil, true
	}
	if msg.String() == "ctrl+k" {
		if sel := m.list.SelectedItem(); sel != nil {
			m.terminatePrecheckError = ""
			m.terminateKeepChildren = false
			m.state = viewStateTerminateConfirm
			return m, nil, true
		}
	}
	if msg.String() == "d" {
		if m.currentTab == tabSessions {
			if sel := m.list.SelectedItem(); sel != nil {
				s := sel.(item).session
				if s.Mode == domain.SessionModeAutonomous && s.TriggerSource == "github" && s.TriggerEventID != "" {
					m.triggerDetailsLoading = true
					m.triggerDetailsError = ""
					m.triggerDetails = "Fetching trigger details...\n\nRunning `gh issue view " + s.TriggerEventID + "`..."
					m.triggerDetailsVP.SetContent(m.triggerDetails)
					m.state = viewStateTriggerDetails
					return m, fetchTriggerDetailsCmd(m.cfg, s), true
				} else {
					return m, m.showToast("⚠️  No remote trigger details available for this session.", true, 3*time.Second), true
				}
			}
		}
	}
	return m, nil, false
}

func (m *Model) handleMenuUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	if msg, ok := msg.(tea.KeyPressMsg); ok {
		if msg.String() == "enter" {
			if i, ok := m.menu.SelectedItem().(menuItem); ok {
				if i.action == viewStateMemory {
					return m, m.enterMemoryPage()
				}
				if i.action == viewStateRemotes {
					m.remotes = NewRemotesModel(m.cfg)
					m.remotes.width = m.width
					m.remotes.height = m.height
					h, v := docStyle.GetFrameSize()
					m.remotes.list.SetSize(m.width-h-4, m.height-v-6)
					m.state = i.action
					return m, nil
				}
				if i.action == viewStateProvisioningRemotePicker {
					m.remotes = NewRemotesModel(m.cfg)
					m.remotes.width = m.width
					m.remotes.height = m.height
					h, v := docStyle.GetFrameSize()
					m.remotes.list.SetSize(m.width-h-4, m.height-v-6)
					m.state = i.action
					return m, nil
				}
				if i.action == viewStateAuthRemotePicker {
					m.remotes = NewRemotesModel(m.cfg)
					m.remotes.width = m.width
					m.remotes.height = m.height
					h, v := docStyle.GetFrameSize()
					m.remotes.list.SetSize(m.width-h-4, m.height-v-6)
					m.state = i.action
					return m, nil
				}
				if i.action == viewStateReviveRemotePicker {
					remotes := config.UniqueRemotes(m.cfg.Remotes)
					if len(remotes) == 1 {
						return m.startAbandonedWorktreeScan(remotes[0])
					}
					m.remotes = NewRemotesModel(m.cfg)
					m.remotes.width = m.width
					m.remotes.height = m.height
					h, v := docStyle.GetFrameSize()
					m.remotes.list.SetSize(m.width-h-4, m.height-v-6)
					m.state = i.action
					return m, nil
				}
				if i.action == viewStateGitSetup {
					m.gitSetup = NewGitSetupModel(m.cfg)
					m.gitSetup.SetSize(m.width, m.height)
					m.state = i.action
					return m, m.gitSetup.Init()
				}
				if i.action == viewStateGeneralSettings {
					m.generalSetup = NewGeneralSetupModel(m.cfg)
					m.state = i.action
					return m, m.generalSetup.Init()
				}
				if i.action == viewStateAgentDefaults {
					m.agentDefaults = NewAgentDefaultsModel(m.cfg)
					m.state = i.action
					return m, m.agentDefaults.Init()
				}
				if i.action == viewStateAgentPreferred {
					m.agentPreferred = m.newAgentPreferredModel()
					m.state = i.action
					return m, m.agentPreferred.Init()
				}
				if i.action == viewStateContextStats {
					return m, m.enterContextStats()
				}
				if i.action == viewStateAISettings {
					m.aiSetup = NewAISetupModel(m.cfg)
					m.state = i.action
					return m, m.aiSetup.Init()
				}
				if i.action == viewStateSecretsSetup {
					m.secretsSetup = NewSecretsSetupModel(m.db)
					m.state = i.action
					return m, m.secretsSetup.Init()
				}
				if i.action == viewStateAWSCredentials {
					return m, m.enterAWSCredentials()
				}
				if i.action == viewStateFeedSettings {
					return m, m.enterFeedSettings()
				}
				if i.action == viewStateArtifactDefaults {
					return m, m.enterArtifactDefaults()
				}
				if i.action == viewStateSelfUpdate {
					tag := ""
					if m.hint != nil {
						tag = m.hint.Tag
					}
					m.enterSelfUpdate(tag)
					return m, nil
				}
				if i.action == viewStateAgentAPI {
					return m, m.enterAgentAPI()
				}
				if i.action == viewStateSnapshotBrowser {
					m.snapshotBrowser = NewSnapshotBrowserModel(m.width, m.height, m.snapshotManager)
					m.state = i.action
					return m, loadAllSnapshotsCmd(m.snapshotManager)
				}
				if i.action == viewStateScheduledPrompts {
					m.scheduledPrompts = NewScheduledPromptsModel(m.db)
					m.scheduledPrompts.allSessions = m.allSessions
					m.state = i.action
					return m, m.scheduledPrompts.Init()
				}
				if i.action == viewStateArchiveSession {
					// Go through the progress view, same as ctrl+a.
					if sel := m.list.SelectedItem(); sel != nil {
						s := sel.(item).session
						m.archiveSteps = initArchiveSteps()
						m.archiveStepIdx = 0
						m.archivePreview = &archivePreviewData{session: s}
						m.state = viewStateArchiveProgress
						return m, tea.Batch(loadArchivePreviewCmd(m.cfg, m.snapshotManager, s), m.provisionSpinner.Tick)
					}
					return m, nil
				}
				m.state = i.action
				return m, nil
			}
		}
		if msg.String() == "esc" {
			if m.menu.FilterState() != list.Filtering {
				m.state = viewStateMain
				return m, nil
			}
		}
	}
	var cmds []tea.Cmd
	m.menu, cmd = m.menu.Update(msg)
	cmds = append(cmds, cmd)
	return m, tea.Batch(cmds...)
}

func (m *Model) handleProvisioningRemotePickerUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "esc":
			m.state = viewStateMenu
			return m, nil
		case "enter", " ":
			if i, ok := m.remotes.list.SelectedItem().(remoteItem); ok && i.isConfig {
				m.selectedRemote = config.Remote{
					Name: i.name,
					Host: i.host,
					User: i.user,
					Root: i.root,
				}
				steps, err := usecase.NewProvisioner(nil).GetStepsWithLocalSSHKey()
				if err != nil {
					m.lastError = fmt.Sprintf("Failed to prepare provisioning steps: %v", err)
					m.state = viewStateError
					return m, nil
				}
				m.provisionSteps = steps
				m.provisioningIdx = -1
				m.provisioningError = ""
				m.provisioningStatus = fmt.Sprintf("Connecting to %s@%s...", i.user, i.host)
				m.state = viewStateProvisioningProgress
				return m, tea.Batch(m.provisionConnectCmd(m.selectedRemote), m.provisionSpinner.Tick)
			}
		}
	}
	var cmd tea.Cmd
	m.remotes.list, cmd = m.remotes.list.Update(msg)
	return m, cmd
}

func (m *Model) handleProvisioningProgressUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if msg.String() == "esc" && (m.provisioningError != "" || m.provisioningIdx >= len(m.provisionSteps)) {
			m.state = viewStateMenu
			return m, nil
		}
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.provisionSpinner, cmd = m.provisionSpinner.Update(msg)
		if m.provisioningError == "" && m.provisioningIdx < len(m.provisionSteps) {
			return m, cmd
		}
		return m, nil
	case provisionConnectMsg:
		if msg.err != nil {
			m.provisioningError = msg.err.Error()
			m.provisioningStatus = "Connection failed."
			return m, nil
		}
		if len(m.provisionSteps) == 0 {
			m.provisioningIdx = 0
			m.provisioningStatus = "No provisioning steps configured."
			return m, nil
		}
		m.provisioningIdx = 0
		m.provisioningStatus = fmt.Sprintf("Running: %s", m.provisionSteps[0].Name)
		return m, m.provisionStepCmd(m.selectedRemote, 0, m.provisionSteps[0])
	case provisionStepDoneMsg:
		if msg.err != nil {
			m.provisioningError = msg.err.Error()
			if msg.idx >= 0 && msg.idx < len(m.provisionSteps) {
				m.provisioningStatus = fmt.Sprintf("Failed: %s", m.provisionSteps[msg.idx].Name)
			}
			return m, nil
		}
		next := msg.idx + 1
		m.provisioningIdx = next
		if next < len(m.provisionSteps) {
			m.provisioningStatus = fmt.Sprintf("Running: %s", m.provisionSteps[next].Name)
			return m, m.provisionStepCmd(m.selectedRemote, next, m.provisionSteps[next])
		}
		m.provisioningStatus = "Provisioning complete."
		return m, nil
	}
	return m, nil
}

func (m *Model) handleAuthRemotePickerUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "esc":
			m.state = viewStateMenu
			return m, nil
		case "enter", " ":
			if i, ok := m.remotes.list.SelectedItem().(remoteItem); ok && i.isConfig {
				m.selectedRemote = config.Remote{
					Name: i.name,
					Host: i.host,
					User: i.user,
					Root: i.root,
				}
				m.authSteps = defaultAuthWizardSteps()
				m.authStepIdx = 0
				m.authStepStatus = map[int]string{}
				m.authStepDetails = map[int]string{}
				m.authStatusMsg = "Select a step and press 'c' to run checks."
				m.authChecking = false
				m.state = viewStateAuthWizard
				return m, nil
			}
		}
	}
	var cmd tea.Cmd
	m.remotes.list, cmd = m.remotes.list.Update(msg)
	return m, cmd
}

func (m *Model) handleAuthWizardUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.provisionSpinner, cmd = m.provisionSpinner.Update(msg)
		if m.authChecking {
			return m, cmd
		}
		return m, nil
	case authCheckDoneMsg:
		m.authChecking = false
		if msg.ok {
			m.authStepStatus[msg.idx] = "ok"
			if strings.TrimSpace(msg.output) == "" {
				m.authStepDetails[msg.idx] = "Check passed."
			} else {
				m.authStepDetails[msg.idx] = strings.TrimSpace(msg.output)
			}
			m.authStatusMsg = fmt.Sprintf("Passed: %s", m.authSteps[msg.idx].Name)
		} else {
			m.authStepStatus[msg.idx] = "fail"
			detail := strings.TrimSpace(msg.output)
			if msg.err != nil {
				if detail != "" {
					detail = fmt.Sprintf("%s (%v)", detail, msg.err)
				} else {
					detail = msg.err.Error()
				}
			}
			if detail == "" {
				detail = "Check failed."
			}
			m.authStepDetails[msg.idx] = detail
			m.authStatusMsg = fmt.Sprintf("Failed: %s", m.authSteps[msg.idx].Name)
		}
		return m, nil
	case tea.KeyPressMsg:
		switch msg.String() {
		case "esc":
			m.state = viewStateMenu
			return m, nil
		case "up", "k":
			if m.authStepIdx > 0 {
				m.authStepIdx--
			}
			return m, nil
		case "down", "j":
			if m.authStepIdx < len(m.authSteps)-1 {
				m.authStepIdx++
			}
			return m, nil
		case "m":
			m.authStepStatus[m.authStepIdx] = "manual"
			m.authStepDetails[m.authStepIdx] = "Marked done manually."
			m.authStatusMsg = fmt.Sprintf("Marked done: %s", m.authSteps[m.authStepIdx].Name)
			return m, nil
		case "c":
			if len(m.authSteps) == 0 || m.authStepIdx < 0 || m.authStepIdx >= len(m.authSteps) {
				return m, nil
			}
			m.authChecking = true
			m.authStatusMsg = fmt.Sprintf("Checking: %s...", m.authSteps[m.authStepIdx].Name)
			return m, tea.Batch(
				m.authCheckCmd(m.selectedRemote, m.authStepIdx, m.authSteps[m.authStepIdx]),
				m.provisionSpinner.Tick,
			)
		}
	}
	return m, nil
}

func (m *Model) handleTunnelManagerUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tunnelStatesMsg:
		if m.tunnelSession == nil || msg.sessionID != m.tunnelSession.ID {
			return m, nil
		}
		if msg.err != nil {
			m.tunnelError = msg.err.Error()
			return m, nil
		}
		m.tunnelList.SetItems(msg.items)
		return m, nil
	case tunnelToggleMsg:
		if m.tunnelSession == nil || msg.sessionID != m.tunnelSession.ID {
			return m, nil
		}
		if msg.err != nil {
			m.tunnelError = msg.err.Error()
		} else {
			m.tunnelError = ""
		}
		return m, m.refreshTunnelStatesCmd(*m.tunnelSession)
	case tea.KeyPressMsg:
		switch msg.String() {
		case "esc":
			m.state = viewStateMain
			m.tunnelSession = nil
			m.tunnelError = ""
			return m, nil
		case "r":
			if m.tunnelSession != nil {
				return m, m.refreshTunnelStatesCmd(*m.tunnelSession)
			}
			return m, nil
		case "a":
			m.tunnelError = ""
			in := textinput.New()
			in.Placeholder = "5173:5173"
			in.Focus()
			in.CharLimit = 24
			in.SetWidth(30)
			m.tunnelInput = in
			m.state = viewStateTunnelAdd
			return m, nil
		case "d":
			if m.tunnelSession == nil {
				return m, nil
			}
			it, ok := m.tunnelList.SelectedItem().(tunnelItem)
			if !ok {
				return m, nil
			}
			session := *m.tunnelSession
			filtered := make([]domain.Tunnel, 0, len(session.Tunnels))
			for _, t := range session.Tunnels {
				if t.LocalPort == it.tunnel.LocalPort && t.RemotePort == it.tunnel.RemotePort {
					continue
				}
				filtered = append(filtered, t)
			}
			session.Tunnels = filtered
			if m.db != nil {
				if err := m.db.Save(context.Background(), &session); err != nil {
					m.tunnelError = fmt.Sprintf("failed to save tunnel removal: %v", err)
					return m, nil
				}
			}
			if remote, ok := resolveRemote(m.cfg, session); ok {
				mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
				_ = mgr.StopTunnel(context.Background(), it.tunnel.LocalPort, it.tunnel.RemotePort)
			}
			m.tunnelSession = &session
			m.updateSessionInMemory(session)
			m.tunnelError = ""
			return m, m.refreshTunnelStatesCmd(session)
		case "enter":
			if m.tunnelSession == nil {
				return m, nil
			}
			it, ok := m.tunnelList.SelectedItem().(tunnelItem)
			if !ok {
				return m, nil
			}
			return m, m.toggleTunnelCmd(*m.tunnelSession, it.tunnel, !it.running)
		}
	}

	var cmd tea.Cmd
	m.tunnelList, cmd = m.tunnelList.Update(msg)
	return m, cmd
}

func (m *Model) handleTunnelAddUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "esc":
			m.state = viewStateTunnelManager
			return m, nil
		case "enter":
			if m.tunnelSession == nil {
				m.state = viewStateMain
				return m, nil
			}
			tunnel, err := parseTunnelSpec(m.tunnelInput.Value())
			if err != nil {
				m.tunnelError = err.Error()
				return m, nil
			}
			session := *m.tunnelSession
			for _, t := range session.Tunnels {
				if t.LocalPort == tunnel.LocalPort && t.RemotePort == tunnel.RemotePort {
					m.tunnelError = "that tunnel already exists on this session"
					return m, nil
				}
			}
			session.Tunnels = append(session.Tunnels, tunnel)
			if m.db != nil {
				if err := m.db.Save(context.Background(), &session); err != nil {
					m.tunnelError = fmt.Sprintf("failed to save tunnel: %v", err)
					return m, nil
				}
			}
			m.tunnelSession = &session
			m.updateSessionInMemory(session)
			m.tunnelError = ""
			m.state = viewStateTunnelManager
			return m, m.refreshTunnelStatesCmd(session)
		}
	}
	var cmd tea.Cmd
	m.tunnelInput, cmd = m.tunnelInput.Update(msg)
	return m, cmd
}

func (m *Model) handleRemotesUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		if m.remotes.IsAtTopLevel() {
			m.state = viewStateMenu
			return m, nil
		}
	}

	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.remotes.Update(msg)
	m.remotes = subModel.(RemotesModel)

	if m.remotes.done {
		m.allSessions = m.remotes.DiscoveredSessions
		m.applyRemoteFilter()
		m.remotes.done = false
		m.state = viewStateMain
		return m, nil
	}
	return m, cmd
}

func (m *Model) handleSetupUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		m.state = viewStateMenu
		return m, nil
	}
	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.setup.Update(msg)
	m.setup = subModel.(SetupModel)
	if m.setup.saved {
		m.setup.saved = false
		m.state = viewStateMenu
	}
	return m, cmd
}

func (m *Model) handleGitSetupUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		m.state = viewStateMenu
		return m, nil
	}
	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.gitSetup.Update(msg)
	m.gitSetup = subModel.(GitSetupModel)
	if m.gitSetup.saved {
		m.gitSetup.saved = false
		m.state = viewStateMenu
	}
	return m, cmd
}

func (m *Model) handleGeneralSetupUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		m.state = viewStateMenu
		return m, nil
	}
	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.generalSetup.Update(msg)
	m.generalSetup = subModel.(GeneralSetupModel)
	if m.generalSetup.saved {
		m.generalSetup.saved = false
		m.state = viewStateMenu
	}
	return m, cmd
}

// newAgentPreferredModel opens the preferred agents page on the default
// remote, which is where agent models are listed.
func (m *Model) newAgentPreferredModel() AgentPreferredModel {
	remote, _ := m.defaultRemote()
	lister := remoteModelLister
	if m.agentModelLister != nil {
		lister = m.agentModelLister
	}
	host := remote.Name
	if host == "" {
		host = remote.Host
	}
	return NewAgentPreferredModel(m.cfg, host, lister(remote))
}

func (m *Model) handleAgentPreferredUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" && !m.agentPreferred.inFlow() {
		m.state = viewStateMenu
		return m, nil
	}
	subModel, cmd := m.agentPreferred.Update(msg)
	m.agentPreferred = subModel.(AgentPreferredModel)
	if m.agentPreferred.saved {
		m.agentPreferred.saved = false
		m.state = viewStateMenu
	}
	return m, cmd
}

func (m *Model) handleAgentDefaultsUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		m.state = viewStateMenu
		return m, nil
	}
	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.agentDefaults.Update(msg)
	m.agentDefaults = subModel.(AgentDefaultsModel)
	if m.agentDefaults.saved {
		m.agentDefaults.saved = false
		m.state = viewStateMenu
	}
	return m, cmd
}

func (m *Model) handleAISetupUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		m.state = viewStateMenu
		return m, nil
	}
	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.aiSetup.Update(msg)
	m.aiSetup = subModel.(AISetupModel)
	if m.aiSetup.saved {
		m.aiSetup.saved = false
		m.state = viewStateMenu
	}
	return m, cmd
}

func (m *Model) handleSecretsSetupUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		if m.secretsSetup.mode != secretsModeList {
			// Let the sub-model handle esc (cancel add/delete).
		} else {
			m.state = viewStateMenu
			return m, nil
		}
	}
	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.secretsSetup.Update(msg)
	m.secretsSetup = subModel.(SecretsSetupModel)
	return m, cmd
}

func (m *Model) handleScheduledPromptsUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if keyMsg, ok := msg.(tea.KeyPressMsg); ok {
		if m.scheduledPrompts.mode == spModeList && keyMsg.String() == "esc" {
			m.state = viewStateMenu
			return m, nil
		}
	}

	var cmd tea.Cmd
	m.scheduledPrompts.allSessions = m.allSessions
	newModel, cmd := m.scheduledPrompts.Update(msg)
	m.scheduledPrompts = newModel.(ScheduledPromptsModel)
	return m, cmd
}

// applyAWSCredentialsMsg routes one credential or sign-in result to the
// credentials model and toasts the end of work started there when the page is
// closed.
func (m *Model) applyAWSCredentialsMsg(msg tea.Msg) tea.Cmd {
	// Credential work runs as bubbletea commands, which keep running after the user
	// leaves the credentials page. Route the results to that model whatever the
	// current view, so a refresh started there always finishes (and is verified)
	// instead of being dropped by the view-state dispatch in Update.
	wasRefreshing := m.awsCredentials.Refreshing()
	wasSigningIn := m.awsCredentials.SSOPolling()
	cmd := m.routeAWSCredentialsMsg(msg)
	if wasSigningIn && !m.awsCredentials.SSOPolling() && m.state != viewStateAWSCredentials {
		note := m.awsCredentials.lastSSONote()
		return tea.Batch(cmd, m.showToast("🔑 "+note, strings.HasPrefix(note, "✗"), 8*time.Second))
	}
	// The page shows its own result when it is open. When it is not, announce the
	// end of a refresh wave — otherwise work the user started vanishes silently.
	if wasRefreshing && !m.awsCredentials.Refreshing() && m.state != viewStateAWSCredentials {
		toast := "🔑 AWS credential refresh finished"
		isErr := false
		if failures := m.awsCredentials.refreshFailures; failures > 0 {
			toast = fmt.Sprintf("⚠️  AWS credential refresh finished with %d failure(s) — see Menu → AWS Credentials", failures)
			isErr = true
		}
		return tea.Batch(cmd, m.showToast(toast, isErr, 8*time.Second), pollAWSCredExpiryCmd(m.cfg))
	}
	return cmd
}

// routeAWSCredentialsMsg feeds a message to the credentials model regardless of which
// view is on screen, so in-flight renewals and checks complete in the background.
func (m *Model) routeAWSCredentialsMsg(msg tea.Msg) tea.Cmd {
	subModel, cmd := m.awsCredentials.Update(msg)
	m.awsCredentials = subModel.(AWSCredentialsModel)
	return cmd
}

// enterAWSCredentials opens the credentials manager. A model with work in flight is kept
// as-is — rebuilding it would drop the renewals and checks already running — while a
// settled one is rebuilt so the page opens with fresh state.
func (m *Model) enterAWSCredentials() tea.Cmd {
	m.state = viewStateAWSCredentials
	if m.awsCredentials.Busy() {
		m.awsCredentials.cfg = m.cfg
		m.awsCredentials.width = m.width
		m.awsCredentials.height = m.height
		m.awsCredentials.externalRefresh = m.awsCredRefreshing
		m.awsCredentials.refreshLocalNames()
		added := m.awsCredentials.mergeNewDelegations()
		if len(added) == 0 {
			return nil
		}
		return m.awsCredentials.checkEntriesCmd(added)
	}
	m.awsCredentials = NewAWSCredentialsModel(m.cfg, m.doctorResults)
	m.awsCredentials.width = m.width
	m.awsCredentials.height = m.height
	m.awsCredentials.externalRefresh = m.awsCredRefreshing
	return m.awsCredentials.Init()
}

func (m *Model) handleAWSCredentialsUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	// While a sign-in polls, esc stops it and stays on the page; on the grants
	// page esc goes back to the table.
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" && !m.awsCredentials.SSOPolling() && !m.awsCredentials.GrantsOpen() {
		m.state = viewStateMenu
		return m, nil
	}
	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.awsCredentials.Update(msg)
	m.awsCredentials = subModel.(AWSCredentialsModel)
	return m, cmd
}

// beginNewSession starts the n-key wizard. One configured remote is already
// the target, so the host picker is skipped. Zero remotes still open it so a
// fresh install has somewhere to add one.
func (m *Model) beginNewSession() {
	m.sessionCfg = domain.SessionConfig{}
	m.selectedRemote = config.Remote{}
	m.runTargetSelected = 0
	if m.cfg != nil && len(m.cfg.Remotes) == 1 {
		r := m.cfg.Remotes[0]
		m.selectedRemote = r
		m.sessionCfg.RemoteHost = r.Host
		m.state = viewStateModePicker
		return
	}
	m.state = viewStateRunTargetPicker
}

// handleRunTargetPickerUpdate handles the first screen of the new-session flow: which
// configured remote server the work should run on.
func (m *Model) handleRunTargetPickerUpdate(msg tea.Msg) (tea.Model, tea.Cmd) { //nolint:unparam // Cmd stays nil by design: selection is pure state, no commands to fire
	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "esc":
			m.runTargetSelected = 0
			m.state = viewStateMain
			return m, nil
		case "enter":
			if m.runTargetSelected >= 1 && m.runTargetSelected <= len(m.cfg.Remotes) {
				r := m.cfg.Remotes[m.runTargetSelected-1]
				m.selectedRemote = r
				m.sessionCfg.RemoteHost = r.Host
				m.runTargetSelected = 0
				m.state = viewStateModePicker
			}
		default:
			idx := 0
			if n, err := strconv.Atoi(km.String()); err == nil {
				idx = n
			}
			if idx >= 1 && idx <= len(m.cfg.Remotes) {
				m.runTargetSelected = idx
			}
		}
	}
	return m, nil
}

// resetSessionCfg starts a fresh session config for the mode picker's branches while
// keeping the host chosen on the run-target screen before it.
func (m *Model) resetSessionCfg(cfg domain.SessionConfig) {
	cfg.RemoteHost = m.selectedRemote.Host
	m.sessionCfg = cfg
	m.reviewMode = false
}

// handleModePickerUpdate handles the second screen of the new-session flow: what kind of
// work to start on the chosen remote.
func (m *Model) handleModePickerUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "esc":
			if m.cfg != nil && len(m.cfg.Remotes) == 1 {
				m.state = viewStateMain
				return m, nil
			}
			m.state = viewStateRunTargetPicker
			return m, nil
		case "1":
			m.resetSessionCfg(domain.SessionConfig{})
			m.issuePicker = NewIssuePickerModel(nil)
			m.issuePicker.loading = true
			m.issuePicker.SetSize(m.width, m.height)
			m.state = viewStateIssuePicker
			return m, m.searchJira("")
		case "2":
			m.resetSessionCfg(domain.SessionConfig{})
			m.state = viewStateBranchInput
			m.branchInput = NewBranchInputModel("")
			return m, nil
		case "3":
			m.resetSessionCfg(domain.SessionConfig{ExistingBranch: true})
			m.loadingMsg = "Loading repositories..."
			m.loadingNext = viewStateRepoPicker
			m.state = viewStateLoading
			m.picker = NewRepoPickerModel(nil, &m.cfg.Git)
			return m, m.fetchRepos()
		case "4":
			m.resetSessionCfg(domain.SessionConfig{AdHoc: true, PromptFree: true})
			m.state = viewStateBranchInput
			m.branchInput = NewAdHocLabelInputModel("")
			return m, nil
		case "5":
			m.resetSessionCfg(domain.SessionConfig{
				Mode: domain.SessionModeAutonomous,
				AutonomousConfig: &domain.AutonomousConfig{
					PollFrequencySecs: 300,
				},
			})
			m.state = viewStateAutonomousTriggerPicker
			return m, nil
		case "6":
			m.resetSessionCfg(domain.SessionConfig{})
			m.reviewMode = true
			m.loadingMsg = "Loading repositories..."
			m.loadingNext = viewStateRepoPicker
			m.state = viewStateLoading
			m.picker = NewRepoPickerModel(nil, &m.cfg.Git)
			return m, m.fetchRepos()
		}
	}
	return m, nil
}

func (m *Model) handleAutonomousTriggerPickerUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "esc":
			m.state = viewStateModePicker
			return m, nil
		case "1":
			m.sessionCfg.TriggerSource = "github"
			m.sessionCfg.AutonomousConfig.TriggerType = "github"
			m.genericInput = NewTextInputModel("Filter Criteria", "e.g. bug,aiman-auto", "aiman-auto")
			m.state = viewStateAutonomousLabelsInput
			return m, m.genericInput.Init()
		}
	}
	return m, nil
}

func (m *Model) handleAutonomousLabelsInputUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		m.state = viewStateAutonomousTriggerPicker
		return m, nil
	}

	var cmd tea.Cmd
	m.genericInput, cmd = m.genericInput.Update(msg)

	if m.genericInput.Confirmed {
		m.sessionCfg.AutonomousConfig.FilterLabels = m.genericInput.Value()
		m.state = viewStateAutonomousReuseWorkspacePicker
		return m, nil
	}
	return m, cmd
}

func (m *Model) handleAutonomousReuseWorkspacePickerUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "esc":
			m.genericInput = NewTextInputModel("Filter Criteria", "e.g. bug,aiman-auto", m.sessionCfg.AutonomousConfig.FilterLabels)
			m.state = viewStateAutonomousLabelsInput
			return m, m.genericInput.Init()
		case "1":
			m.sessionCfg.AutonomousConfig.ReuseWorkspace = false
			m.genericInput = NewTextInputModel("Max Concurrency", "e.g. 5", "5")
			m.state = viewStateAutonomousConcurrencyInput
			return m, m.genericInput.Init()
		case "2":
			m.sessionCfg.AutonomousConfig.ReuseWorkspace = true
			m.sessionCfg.AutonomousConfig.MaxConcurrency = 1
			m.loadingMsg = "Loading repositories..."
			m.loadingNext = viewStateRepoPicker
			m.state = viewStateLoading
			m.picker = NewRepoPickerModel(nil, &m.cfg.Git)
			return m, m.fetchRepos()
		}
	}
	return m, nil
}

func (m *Model) handleAutonomousConcurrencyInputUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		m.state = viewStateAutonomousReuseWorkspacePicker
		return m, nil
	}

	var cmd tea.Cmd
	m.genericInput, cmd = m.genericInput.Update(msg)

	if m.genericInput.Confirmed {
		val := m.genericInput.Value()

		maxC, err := strconv.Atoi(val)
		if err != nil || maxC < 1 {
			maxC = 1 // fallback
		}
		m.sessionCfg.AutonomousConfig.MaxConcurrency = maxC

		m.loadingMsg = "Loading repositories..."
		m.loadingNext = viewStateRepoPicker
		m.state = viewStateLoading
		m.picker = NewRepoPickerModel(nil, &m.cfg.Git)
		return m, m.fetchRepos()
	}
	return m, cmd
}

func (m *Model) handleIssuePickerUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		if m.issuePicker.list.FilterState() != list.Filtering {
			m.state = viewStateModePicker
			return m, nil
		}
	}
	if msg, ok := msg.(jiraIssuesMsg); ok {
		if msg.err != nil {
			m.lastError = fmt.Sprintf("Failed to fetch JIRA issues: %v", msg.err)
			m.state = viewStateError
			return m, nil
		}
		m.issuePicker = NewIssuePickerModel(msg.issues)
		m.issuePicker.SetSize(m.width, m.height)
		return m, nil
	}
	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.issuePicker.Update(msg)
	m.issuePicker = subModel.(IssuePickerModel)
	if m.issuePicker.selected != nil {
		slug := m.issuePicker.selected.Slug()
		m.sessionCfg.IssueKey = m.issuePicker.selected.Key
		m.sessionCfg.Issue = m.issuePicker.selected
		m.state = viewStateBranchInput
		m.branchInput = NewBranchInputModel(slug)
		return m, nil
	}
	return m, cmd
}

func (m *Model) handleBranchPickerUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		if m.branchPicker.list.FilterState() != list.Filtering {
			m.state = viewStateRepoPicker
			return m, nil
		}
	}
	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.branchPicker.Update(msg)
	m.branchPicker = subModel.(BranchPickerModel)
	if m.branchPicker.selected != "" {
		branch := m.branchPicker.selected
		// Check DB for active sessions with the same branch + repo
		if m.db != nil {
			ctx := context.Background()
			if sessions, err := m.db.List(ctx); err == nil {
				for _, s := range sessions {
					if s.Branch == branch && s.RepoName == m.sessionCfg.Repo.Name &&
						(s.Status == domain.SessionStatusActive || s.Status == domain.SessionStatusSyncing) {
						m.sessionCfg.Branch = branch
						m.state = viewStateWorktreeExists
						return m, nil
					}
				}
			}
		}
		m.sessionCfg.Branch = branch
		m.sessionCfg.Directory = ""
		m.loadingMsg = "Scanning available agents..."
		m.loadingNext = viewStateAgentPicker
		m.state = viewStateLoading
		return m, m.fetchAgents()
	}
	return m, cmd
}

func (m *Model) handleBranchInputUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		if m.sessionCfg.IssueKey != "" {
			m.state = viewStateIssuePicker
		} else {
			m.state = viewStateModePicker
		}
		return m, nil
	}
	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.branchInput.Update(msg)
	m.branchInput = subModel.(BranchInputModel)
	if m.branchInput.Confirmed {
		m.sessionCfg.Name = m.branchInput.Name()
		m.sessionCfg.Branch = m.branchInput.BranchName()
		if m.sessionCfg.AdHoc {
			// Skip repo picker entirely — go straight to agent selection.
			m.loadingMsg = "Scanning available agents..."
			m.loadingNext = viewStateAgentPicker
			m.state = viewStateLoading
			return m, m.fetchAgents()
		}
		m.loadingMsg = "Loading repositories..."
		m.loadingNext = viewStateRepoPicker
		m.state = viewStateLoading
		m.picker = NewRepoPickerModel(nil, &m.cfg.Git)
		return m, m.fetchRepos()
	}
	return m, cmd
}

func (m *Model) handleRepoPickerUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		if m.picker.list.FilterState() != list.Filtering {
			if m.sessionCfg.ExistingBranch || m.reviewMode {
				m.state = viewStateModePicker
			} else {
				m.state = viewStateBranchInput
			}
			return m, nil
		}
	}
	if msg, ok := msg.(reposMsg); ok {
		if msg.err != nil {
			m.lastError = fmt.Sprintf("Failed to fetch repos: %v", msg.err)
			m.state = viewStateError
			return m, nil
		}
		m.picker = NewRepoPickerModel(msg.repos, &m.cfg.Git)
		m.picker.Single = m.singleRepoPick()
		h, v := docStyle.GetFrameSize()
		m.picker.list.SetSize(m.width-h, m.height-v)
		return m, nil
	}
	m.picker.Single = m.picker.Single || m.singleRepoPick()
	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.picker.Update(msg)
	m.picker = subModel.(RepoPickerModel)
	if ws := m.picker.Workspace(); len(ws) > 0 {
		return m.startWorkspacePick(ws)
	}
	if m.picker.Skip {
		if m.reviewMode {
			m.picker.Skip = false
			return m, cmd
		}
		m.sessionCfg.Repo = domain.Repo{Name: "No Repository", URL: ""}
		m.sessionCfg.Workspace = nil
		m.sessionCfg.Directory = ""
		m.loadingMsg = "Scanning available agents..."
		m.loadingNext = viewStateAgentPicker
		m.state = viewStateLoading
		return m, m.fetchAgents()
	}
	if m.picker.selected != nil {
		// Repo selected, now fetch directories (or branches for existing branch mode)
		m.sessionCfg.Repo = *m.picker.selected
		m.sessionCfg.Workspace = nil

		if m.reviewMode {
			m.loadingMsg = "Loading pull requests..."
			m.loadingNext = viewStatePRPicker
			m.state = viewStateLoading
			return m, m.fetchPRs(m.sessionCfg.Repo.Name)
		}

		if m.sessionCfg.ExistingBranch {
			m.loadingMsg = "Loading remote branches..."
			m.loadingNext = viewStateBranchPicker
			m.state = viewStateLoading
			return m, m.fetchBranches(*m.picker.selected)
		}

		if m.sessionCfg.Mode == domain.SessionModeAutonomous {
			m.sessionCfg.AutonomousConfig.GitHubRepo = m.sessionCfg.Repo.Name
			// Skip directories for autonomous triggers, go straight to agent
			m.loadingMsg = "Scanning available agents..."
			m.loadingNext = viewStateAgentPicker
			m.state = viewStateLoading
			return m, m.fetchAgents()
		}

		if m.sessionCfg.Repo.IsNew {
			// It's a new repo, skip directory scan
			m.sessionCfg.Directory = "."
			m.loadingMsg = "Scanning available agents..."
			m.loadingNext = viewStateAgentPicker
			m.state = viewStateLoading
			return m, m.fetchAgents()
		}

		// The working directory is the repo root unless the user picks one
		// on the summary.
		m.sessionCfg.Directory = ""
		m.loadingMsg = "Scanning available agents..."
		m.loadingNext = viewStateAgentPicker
		m.state = viewStateLoading
		return m, m.fetchAgents()
	}
	return m, cmd
}

// branchInUse reports a live session on the create's host working on branch
// in any repository the create names: its repo, or each workspace member.
// A session counts through every repository it has (Repos: its own and each
// member).
func (m *Model) branchInUse(cs *creatingSession, branch, placeholderID string) bool {
	repos := []string{cs.cfg.Repo.Name}
	if len(cs.cfg.Workspace) > 0 {
		repos = repos[:0]
		for _, r := range cs.cfg.Workspace {
			repos = append(repos, r.Repo)
		}
	}
	for _, s := range m.allSessions {
		if s.ID == placeholderID || s.Branch != branch || s.RemoteHost != cs.remote.Host ||
			s.Status == domain.SessionStatusCleanup || s.Status == domain.SessionStatusError {
			continue
		}
		for _, want := range repos {
			for _, have := range s.Repos() {
				if strings.EqualFold(want, have) {
					return true
				}
			}
		}
	}
	return false
}

// singleRepoPick reports a create that takes one repository: an existing
// branch, a PR review, an autonomous trigger or a quick session. Only a new
// branch may span several repositories.
func (m *Model) singleRepoPick() bool {
	return m.sessionCfg.ExistingBranch || m.reviewMode || m.sessionCfg.ReviewPR != "" ||
		m.sessionCfg.Mode == domain.SessionModeAutonomous || m.sessionCfg.Quick
}

// startWorkspacePick records a multi-repo pick (mark order, default bases)
// and goes to the agent picker; a workspace has no directory step.
func (m *Model) startWorkspacePick(repos []domain.Repo) (tea.Model, tea.Cmd) {
	ws := make([]domain.RepoSpec, len(repos))
	for i, r := range repos {
		ws[i] = domain.RepoSpec{Repo: r.Name}
	}
	m.sessionCfg.Workspace = ws
	m.sessionCfg.Repo = domain.Repo{}
	m.sessionCfg.Directory = ""
	m.loadingMsg = "Scanning available agents..."
	m.loadingNext = viewStateAgentPicker
	m.state = viewStateLoading
	return m, m.fetchAgents()
}

// handleDirPickerUpdate drives the new-session directory picker. The summary
// opens it (dirPickerFromSummary): a pick goes back onto the summary and esc
// returns there unchanged.
func (m *Model) handleDirPickerUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		if m.dirPicker.list.FilterState() != list.Filtering && !m.dirPicker.createMode {
			if m.dirPickerFromSummary {
				m.state = viewStateSummary
				return m, nil
			}
			m.state = viewStateRepoPicker
			return m, nil
		}
	}
	if msg, ok := msg.(dirsMsg); ok {
		if msg.err != nil {
			m.lastError = fmt.Sprintf("Failed to fetch directories: %v", msg.err)
			m.state = viewStateError
			return m, nil
		}
		m.dirPicker = NewDirPickerModel(msg.dirs, m.sessionCfg.Repo)
		h, v := docStyle.GetFrameSize()
		m.dirPicker.SetSize(m.width-h, m.height-v)
		return m, nil
	}
	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.dirPicker.Update(msg)
	m.dirPicker = subModel.(DirPickerModel)
	if m.dirPicker.selected != "" {
		m.sessionCfg.Directory = m.dirPicker.selected
		if m.dirPickerFromSummary {
			m.summary.SetDirectory(m.dirPicker.selected)
			m.state = viewStateSummary
			return m, nil
		}
		m.loadingMsg = "Scanning available agents..."
		m.loadingNext = viewStateAgentPicker
		m.state = viewStateLoading
		return m, m.fetchAgents()
	}
	return m, cmd
}

func (m *Model) handleChangeDirPickerUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		if m.dirPicker.list.FilterState() != list.Filtering {
			m.state = viewStateMain
			m.changingDirSession = nil
			return m, nil
		}
	}

	if msg, ok := msg.(dirsMsg); ok {
		if msg.err != nil {
			m.lastError = fmt.Sprintf("Failed to fetch directories: %v", msg.err)
			m.state = viewStateError
			return m, nil
		}
		// When changing scope, we use the session's repo name if available
		repo := domain.Repo{Name: m.changingDirSession.RepoName}
		m.dirPicker = NewDirPickerModel(msg.dirs, repo)
		h, v := docStyle.GetFrameSize()
		m.dirPicker.SetSize(m.width-h, m.height-v)
		return m, nil
	}

	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.dirPicker.Update(msg)
	m.dirPicker = subModel.(DirPickerModel)

	if m.dirPicker.selected != "" {
		m.sessionCfg = domain.SessionConfig{
			IssueKey:   m.changingDirSession.IssueKey,
			Branch:     m.changingDirSession.Branch,
			Repo:       domain.Repo{Name: m.changingDirSession.RepoName},
			Directory:  m.dirPicker.selected,
			PromptFree: true,
		}
		m.state = viewStateChangeDirConfirm
		return m, nil
	}

	return m, cmd
}

func (m *Model) handleAgentPickerUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		if !m.agentPicker.inModelFlow() && m.agentPicker.list.FilterState() != list.Filtering {
			if m.sessionCfg.Quick {
				m.state = viewStateMain
				return m, nil
			}
			switch {
			case m.sessionCfg.ReviewPR != "":
				m.state = viewStatePRPicker
			case m.sessionCfg.AdHoc:
				m.state = viewStateBranchInput
			case m.sessionCfg.ExistingBranch:
				m.state = viewStateBranchPicker
			default:
				m.state = viewStateRepoPicker
			}
			return m, nil
		}
	}
	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.agentPicker.Update(msg)
	m.agentPicker = subModel.(AgentPickerModel)
	if m.agentPicker.selected != nil {
		m.sessionCfg.Agent = m.agentPicker.selected
		m.sessionCfg.PromptFree = true
		if m.sessionCfg.Quick {
			return m.startQuickSession()
		}
		if m.sessionCfg.AdHoc {
			m.summary = NewAdHocSummaryModel(m.sessionCfg.Branch)
		} else {
			m.summary = NewSummaryModel(m.sessionCfg.IssueKey, m.sessionCfg.Branch, m.sessionCfg.Repo, m.sessionCfg.Directory)
			if m.sessionCfg.ReviewPR != "" || m.sessionCfg.Mode == domain.SessionModeAutonomous {
				m.summary.DisableDirectory()
			}
			if len(m.sessionCfg.Workspace) > 0 {
				m.summary.SetWorkspaceRepos(m.sessionCfg.Workspace)
			}
		}
		m.summary.SetAgent(m.sessionCfg.Agent)
		m.summary.SetSize(m.width, m.height)
		// Populate AWS override fields when the remote has SyncCredentials enabled.
		// AllDelegations covers both the singular aws_delegation and the plural
		// aws_delegations form, so a remote configured either way gets the section.
		if m.sessionCfg.ReviewPR == "" {
			if d := firstSyncingDelegation(m.selectedRemote); d != nil {
				_, region := m.cfg.ResolveAWSSessionDefaults(m.selectedRemote, d)
				m.summary.SetAWSDefaults(&domain.AWSConfig{
					RoleName:        d.RoleName,
					AccountID:       d.AccountID,
					Region:          region,
					Regions:         d.Regions,
					SessionPolicy:   d.SessionPolicy,
					DurationSeconds: d.DurationSeconds,
				})
			}
		}
		if m.sessionCfg.ReviewPR == "" && m.sessionCfg.Repo.Name != "" && m.sessionCfg.Repo.Name != "No Repository" {
			m.loadingMsg = "Checking workspace..."
			m.loadingNext = viewStateSummary
			m.state = viewStateLoading
			return m, m.fetchWorkspaceStatus(&m.selectedRemote, m.sessionCfg.Repo.Name)
		}
		m.state = viewStateSummary
		return m, nil
	}
	return m, cmd
}

func (m *Model) handleSummaryUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		m.dirPickerFromSummary = false
		m.state = viewStateAgentPicker
		return m, nil
	}
	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.summary.Update(msg)
	m.summary = subModel.(SummaryModel)
	if m.summary.WantsDirectory() {
		m.summary.ClearDirectoryRequest()
		m.dirPickerFromSummary = true
		var repo *domain.Repo
		if m.sessionCfg.Repo.Name != "" && m.sessionCfg.Repo.Name != "No Repository" {
			repo = &m.sessionCfg.Repo
		}
		m.loadingMsg = "Scanning directories..."
		m.loadingNext = viewStateDirPicker
		m.state = viewStateLoading
		return m, m.fetchRepoDirectories(repo)
	}
	if m.summary.IsConfirmed() {
		m.dirPickerFromSummary = false
		// Merge the summary config (including per-session AWS overrides) into sessionCfg.
		summaryCfg := m.summary.GetSessionConfig()
		m.sessionCfg.Agent = summaryCfg.Agent
		m.sessionCfg.PromptFree = summaryCfg.PromptFree
		m.sessionCfg.Directory = summaryCfg.Directory
		m.sessionCfg.AWSConfig = summaryCfg.AWSConfig
		m.sessionCfg.InitialPrompt = summaryCfg.InitialPrompt

		if m.sessionCfg.Mode == domain.SessionModeAutonomous {
			return m, m.createAutonomousRule()
		}

		return m, m.startBackgroundCreate()
	}
	return m, cmd
}

// startBackgroundCreate inserts a "creating" placeholder into the session
// list, returns the user to the dashboard immediately, and kicks off session
// creation in the background. Progress steps stream into the placeholder's
// preview panel; other sessions remain fully usable meanwhile.
func (m *Model) startBackgroundCreate() tea.Cmd {
	placeholder := newCreatingPlaceholder(m.sessionCfg, m.selectedRemote)
	m.creatingSessions[placeholder.ID] = &creatingSession{
		placeholder: placeholder,
		cfg:         m.sessionCfg,
		remote:      m.selectedRemote,
	}
	m.allSessions = append(m.allSessions, placeholder)
	m.applyRemoteFilter()

	// Select the placeholder so its creation steps are visible in the
	// preview panel; the user can navigate away at any time.
	items := m.list.Items()
	for i, it := range items {
		if si, ok := it.(item); ok && si.session.ID == placeholder.ID {
			m.list.Select(i)
			break
		}
	}
	m.activeSession = previewKey(placeholder)
	m.state = viewStateMain
	return m.createSession(placeholder.ID)
}

func (m *Model) ensureRemoteDaemon(ctx context.Context, sshMgr *ssh.Manager) error {
	if _, err := sshMgr.Execute(ctx, "pgrep -f aiman-trigger > /dev/null"); err == nil {
		return nil
	}
	m.loadingMsg = "Installing aiman-trigger service on remote..."
	tag, err := remotesvc.InstallTag(ctx, m.version)
	if err != nil {
		return fmt.Errorf("failed to install aiman-trigger on remote: %w", err)
	}
	script := remotesvc.InstallEnableScript(remotesvc.KindTrigger, tag)
	if _, err := execRemoteScript(sshMgr, ctx, "/tmp/aiman-install-trigger.sh", script); err != nil {
		return fmt.Errorf("failed to install aiman-trigger on remote: %w", err)
	}
	return nil
}

func (m *Model) createAutonomousRule() tea.Cmd {
	return func() tea.Msg {
		agentName := ""
		if m.sessionCfg.Agent != nil {
			agentName = m.sessionCfg.Agent.Name
		}
		session := &domain.Session{
			ID:               uuid.New().String(),
			IssueKey:         m.sessionCfg.IssueKey, // usually empty for rules
			RepoName:         m.sessionCfg.Repo.Name,
			AgentName:        agentName,
			Status:           domain.SessionStatusInactive, // Polling active but agent inactive
			Mode:             domain.SessionModeAutonomous,
			TriggerSource:    "github",
			AutonomousConfig: m.sessionCfg.AutonomousConfig,
			AWSConfig:        m.sessionCfg.AWSConfig,
			RemoteHost:       m.sessionCfg.RemoteHost,
			CreatedAt:        time.Now(),
			UpdatedAt:        time.Now(),
		}

		if err := m.db.Save(context.Background(), session); err != nil {
			return sessionCreateMsg{err: fmt.Errorf("failed to save trigger rule locally: %w", err), placeholderID: ""}
		}

		// Push to remote DB over SSH
		remote := m.selectedRemote
		if remote.Host != "" {
			sshMgr := ssh.NewManager(ssh.Config{
				Host: remote.Host,
				User: remote.User,
				Root: remote.Root,
			})

			acJSON := ""
			if session.AutonomousConfig != nil {
				b, _ := json.Marshal(session.AutonomousConfig)
				acJSON = string(b)
			}
			awsJSON := ""
			if session.AWSConfig != nil {
				b, _ := json.Marshal(session.AWSConfig)
				awsJSON = string(b)
			}

			escapeSQL := func(s string) string {
				return strings.ReplaceAll(s, "'", "''")
			}

			query := fmt.Sprintf(`
INSERT INTO sessions (
	id, repo_name, agent_name, status, mode, trigger_source, remote_host,
	autonomous_config_json, aws_config_json, backend, created_at, updated_at
) VALUES (
	'%s', '%s', '%s', '%s', '%s', '%s', '%s',
	'%s', '%s', '', current_timestamp, current_timestamp
) ON CONFLICT(id) DO UPDATE SET
	repo_name=excluded.repo_name,
	agent_name=excluded.agent_name,
	status=excluded.status,
	mode=excluded.mode,
	trigger_source=excluded.trigger_source,
	remote_host=excluded.remote_host,
	autonomous_config_json=excluded.autonomous_config_json,
	aws_config_json=excluded.aws_config_json,
	updated_at=excluded.updated_at;
`,
				escapeSQL(session.ID), escapeSQL(session.RepoName), escapeSQL(session.AgentName),
				escapeSQL(string(session.Status)), escapeSQL(string(session.Mode)), escapeSQL(session.TriggerSource), escapeSQL(session.RemoteHost),
				escapeSQL(acJSON), escapeSQL(awsJSON),
			)

			tmpPath := fmt.Sprintf("/tmp/aiman-rule-%s.sql", session.ID)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			if err := sshMgr.WriteFile(ctx, tmpPath, []byte(query)); err != nil {
				return sessionCreateMsg{err: fmt.Errorf("failed to push trigger rule to remote: %w", err), placeholderID: ""}
			}

			if _, err := sshMgr.Execute(ctx, fmt.Sprintf("sqlite3 ~/.aiman/aiman.db < %s && rm %s", tmpPath, tmpPath)); err != nil {
				return sessionCreateMsg{err: fmt.Errorf("failed to inject trigger rule on remote: %w", err), placeholderID: ""}
			}

			// Ensure daemon is running
			_ = m.ensureRemoteDaemon(ctx, sshMgr)
		}

		// Use the sessionCreateMsg trick but we pass the actual session so it refreshes the list
		return sessionCreateMsg{session: *session, placeholderID: ""}
	}
}

func (m *Model) handleTerminateConfirmUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "esc", "n":
			m.terminatePrecheckError = ""
			m.state = viewStateMain
			return m, nil
		case "c":
			if sel := m.list.SelectedItem(); sel != nil {
				if len(m.terminationChildren(sel.(item).session)) > 0 {
					m.terminateKeepChildren = !m.terminateKeepChildren
				}
			}
			return m, nil
		case "f":
			if sel := m.list.SelectedItem(); sel != nil {
				s := sel.(item).session
				m.terminatePrecheckError = ""
				return m, m.startTerminationBatch(s, true)
			}
		case "y":
			if sel := m.list.SelectedItem(); sel != nil {
				s := sel.(item).session
				if err := m.validateTerminationPreconditions(s); err != nil {
					m.terminatePrecheckError = err.Error()
					return m, nil
				}
				for _, kid := range m.terminationBatchChildren(s) {
					if err := m.validateTerminationPreconditions(kid); err != nil {
						m.terminatePrecheckError = "child " + sessionDisplayName(kid) + ": " + err.Error()
						return m, nil
					}
				}
				m.terminatePrecheckError = ""
				return m, m.startTerminationBatch(s, false)
			}
		}
	}
	return m, nil
}

func (m *Model) handleQuitConfirmUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "y":
			return m, tea.Quit
		case "n", "esc", "q":
			m.state = viewStateMain
			return m, nil
		}
	}
	return m, nil
}

func (m *Model) handleWorktreeExistsUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "c", "esc":
			// Creation was aborted — drop the background placeholder.
			if m.worktreeExistsID != "" {
				m.removeCreatingPlaceholder(m.worktreeExistsID)
				m.worktreeExistsID = ""
			}
			m.state = viewStateMain
			return m, nil
		case "u":
			// Retry, attaching to the existing worktree. Restore the config
			// captured for this background creation so a concurrently started
			// wizard can't have overwritten it.
			placeholderID := m.worktreeExistsID
			m.worktreeExistsID = ""
			if cs, ok := m.creatingSessions[placeholderID]; ok {
				m.sessionCfg = cs.cfg
				m.selectedRemote = cs.remote
				m.sessionCfg.AttachExisting = true
				cs.cfg.AttachExisting = true
				m.state = viewStateMain
				return m, m.createSession(placeholderID)
			}
			// No tracked placeholder: the branch picker opened this dialog
			// before the agent picker ran, so pick the agent first.
			m.sessionCfg.AttachExisting = true
			if m.sessionCfg.Agent == nil {
				m.sessionCfg.Directory = ""
				m.loadingMsg = "Scanning available agents..."
				m.loadingNext = viewStateAgentPicker
				m.state = viewStateLoading
				return m, m.fetchAgents()
			}
			return m, m.startBackgroundCreate()
		case "b":
			// Back into the wizard — the current background attempt is dead.
			if m.worktreeExistsID != "" {
				m.removeCreatingPlaceholder(m.worktreeExistsID)
				m.worktreeExistsID = ""
			}
			if m.sessionCfg.ExistingBranch {
				// Go back to branch picker and reset selection
				m.branchPicker.selected = ""
				m.state = viewStateBranchPicker
			} else {
				m.state = viewStateBranchInput
				slug := m.sessionCfg.IssueKey
				if m.sessionCfg.Branch != "" {
					slug = m.sessionCfg.Branch
				}
				m.branchInput = NewBranchInputModel(slug)
			}
			return m, nil
		}
	}
	return m, nil
}

func (m *Model) handleTriggerDetailsUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	var cmd tea.Cmd

	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "esc", "q":
			m.state = viewStateMain
			return m, nil
		}
	}

	m.triggerDetailsVP, cmd = m.triggerDetailsVP.Update(msg)
	cmds = append(cmds, cmd)

	return m, tea.Batch(cmds...)
}

func (m *Model) handleLoadingUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case discoveryResultMsg:
		return m.applyDiscoveryResult(msg)
	case attachMsg:
		return m, execAttach(msg)
	case attachDoneMsg:
		return m.applyAttachDone(msg, nil)
	case reposMsg:
		if msg.err != nil {
			m.lastError = fmt.Sprintf("Failed to fetch repos: %v", msg.err)
			m.state = viewStateError
			return m, nil
		}
		m.picker = NewRepoPickerModel(msg.repos, &m.cfg.Git)
		m.picker.Single = m.singleRepoPick()
		h, v := docStyle.GetFrameSize()
		m.picker.list.SetSize(m.width-h, m.height-v)
		m.state = m.loadingNext
		return m, nil
	case branchesMsg:
		if msg.status != "" {
			m.loadingMsg = msg.status
			return m, nil
		}
		if msg.err != nil {
			m.lastError = fmt.Sprintf("Failed to fetch branches: %v", msg.err)
			m.state = viewStateError
			return m, nil
		}
		m.branchPicker = NewBranchPickerModel(msg.branches)
		h, v := docStyle.GetFrameSize()
		m.branchPicker.SetSize(m.width-h, m.height-v)
		m.state = m.loadingNext
		return m, nil
	case prsMsg:
		if msg.err != nil {
			m.lastError = fmt.Sprintf("Failed to fetch pull requests: %v", msg.err)
			m.state = viewStateError
			return m, nil
		}
		m.prPicker = NewPRPickerModel(msg.prs)
		h, v := docStyle.GetFrameSize()
		m.prPicker.SetSize(m.width-h, m.height-v)
		m.state = m.loadingNext
		return m, nil
	case dirsMsg:
		if msg.status != "" {
			m.loadingMsg = msg.status
			return m, nil
		}
		if msg.err != nil {
			m.lastError = fmt.Sprintf("Failed to fetch directories: %v", msg.err)
			m.state = viewStateError
			return m, nil
		}
		m.dirPicker = NewDirPickerModel(msg.dirs, m.sessionCfg.Repo)
		h, v := docStyle.GetFrameSize()
		m.dirPicker.SetSize(m.width-h, m.height-v)
		m.state = m.loadingNext
		return m, nil
	case recreateMutagenMsg:
		return m.applyRecreateMutagen(msg)
	case agent.ScanAgentsMsg:
		return m.applyScanAgents(msg)
	case reviveScanResultMsg:
		return m.applyReviveScanResult(msg)
	}
	return m, nil
}

// applyCheckResult records a doctor result, replacing any earlier result for the
// same check so a re-run from the admin menu updates in place.
func (m *Model) applyCheckResult(res usecase.CheckResult) {
	for i := range m.doctorResults {
		if m.doctorResults[i].Name == res.Name {
			m.doctorResults[i] = res
			return
		}
	}
	m.doctorResults = append(m.doctorResults, res)
}

func (m *Model) applyDiscoveryResult(msg discoveryResultMsg) (tea.Model, tea.Cmd) {
	m.log("Discovered %d sessions", len(msg.sessions))
	m.discoveryPending = false
	ctx := context.Background()

	// Load DB to carry timestamps before saving (discovery must not clobber updated_at)
	dbSessions := make(map[string]domain.Session)
	if m.db != nil {
		if list, err := loadConfiguredSessions(ctx, m.cfg, m.db); err == nil {
			for _, s := range list {
				dbSessions[s.ID] = s
			}
		}
	}
	dbByTerminal := persistedByTerminal(dbSessions)

	// Carry existing timestamps so a scan does not clobber updated_at, and
	// persist only what shouldMergeDiscoveredSession accepts.
	//
	// Saving first and filtering afterwards defeats the filter permanently: it
	// rejects an inactive session unless the database already knows it, so
	// writing every discovered orphan worktree up front means the next scan
	// finds it in the database and accepts it forever. The session list then
	// fills with every worktree on the remote and buries the live sessions.
	for i := range msg.sessions {
		if m.db == nil {
			break
		}
		if existing, ok := lookupPersistedSession(msg.sessions[i], dbSessions, dbByTerminal); ok {
			if !existing.UpdatedAt.IsZero() {
				msg.sessions[i].UpdatedAt = existing.UpdatedAt
			}
			if msg.sessions[i].CreatedAt.IsZero() && !existing.CreatedAt.IsZero() {
				msg.sessions[i].CreatedAt = existing.CreatedAt
			}
			msg.sessions[i] = overlayPersistedSessionFields(msg.sessions[i], existing)
			if existing.ID != "" && !domain.IsEphemeralSessionID(existing.ID) {
				msg.sessions[i].ID = existing.ID
			}
		}
		if domain.IsEphemeralSessionID(msg.sessions[i].ID) {
			continue
		}
		if !shouldMergeDiscoveredSession(msg.sessions[i], dbSessions) {
			continue
		}
		_ = m.db.Save(ctx, &msg.sessions[i])
	}

	// Merge: discovered sessions win for live state; DB fills in sessions
	// from remotes we couldn't reach this scan. Sessions from scanned remotes
	// that weren't discovered are dead — skip them.
	seenID := make(map[string]bool)
	seenTerminal := make(map[string]domain.Session)
	terminalTaken := func(s domain.Session) bool {
		holder, ok := seenTerminal[sessionTerminalKey(s)]
		return ok && sameTerminal(holder, s)
	}
	merged := []domain.Session{}
	for _, s := range msg.sessions {
		if domain.IsEphemeralSessionID(s.ID) {
			continue
		}
		if m.creatingPlaceholderFor(s) != nil {
			// The live terminal is already the in-flight create. Keep the placeholder
			// until create finishes so the list does not grow a twin row.
			continue
		}
		if !shouldMergeDiscoveredSession(s, dbSessions) {
			continue
		}
		if seenID[s.ID] {
			continue
		}
		tk := sessionTerminalKey(s)
		if tk != "" && terminalTaken(s) {
			continue
		}

		if dbSess, ok := lookupPersistedSession(s, dbSessions, dbByTerminal); ok {
			s = overlayPersistedSessionFields(s, dbSess)
			if dbSess.ID != "" && !domain.IsEphemeralSessionID(dbSess.ID) {
				s.ID = dbSess.ID
			}
		}

		merged = append(merged, s)
		seenID[s.ID] = true
		if _, taken := seenTerminal[tk]; tk != "" && !taken {
			seenTerminal[tk] = s
		}
	}
	for id, s := range dbSessions {
		if domain.IsEphemeralSessionID(id) {
			if m.db != nil {
				_ = m.db.Delete(ctx, id)
			}
			continue
		}
		if seenID[id] {
			continue
		}
		tk := sessionTerminalKey(s)
		if tk != "" && terminalTaken(s) {
			continue
		}
		// Skip sessions from remotes that were successfully scanned: they're
		// dead. A legacy tmux row is never discovered, since aiman no longer
		// scans tmux, so it stays listed as inactive (in memory only) until the
		// user stops it and restarts it into pty.
		if s.RemoteHost != "" && msg.scannedHosts[s.RemoteHost] {
			if !s.IsLegacyTmux() {
				// Role-less rows named like a handover child whose terminal
				// is gone are deleted: the role filter cannot hide them.
				if staleHandoverRow(s) && m.db != nil {
					_ = m.db.Delete(ctx, id)
				}
				continue
			}
			s.Status = domain.SessionStatusInactive
		}
		merged = append(merged, s)
		seenID[id] = true
		if _, taken := seenTerminal[tk]; tk != "" && !taken {
			seenTerminal[tk] = s
		}
	}

	// Re-attach background-creation placeholders — they exist only in
	// memory and would otherwise be dropped by the discovery merge.
	for _, cs := range m.creatingSessions {
		if !seenID[cs.placeholder.ID] {
			merged = append(merged, cs.placeholder)
		}
	}

	prevScan := m.lastScanIDs
	m.lastScanIDs = make(map[string]bool, len(msg.sessions))
	for _, s := range msg.sessions {
		m.lastScanIDs[s.ID] = true
	}
	m.allSessions = m.keepSelectedThroughMiss(merged, prevScan)

	var probes []tea.Cmd
	// Daemon probing only needs the SSH connection, not a successful session
	// scan, so it is driven off reachableHosts rather than scannedHosts: a
	// host whose session scan transiently failed this round must still have its
	// serve/trigger/gateway daemons checked (and, via maybeAutoUpdateServe,
	// auto-updated if behind).
	for host := range msg.reachableHosts {
		for _, kind := range []remotesvc.Kind{remotesvc.KindServe, remotesvc.KindTrigger, remotesvc.KindGateway, remotesvc.KindFeed} {
			probes = append(probes, m.probeTick(host, kind))
		}
	}

	m.applyRemoteFilter()
	if m.state == viewStateLoading {
		m.state = viewStateMain
	}
	return m, tea.Batch(probes...)
}

// selectedMissGrace is how many consecutive scans may leave out the selected
// session before its row goes.
const selectedMissGrace = 2

// keepSelectedThroughMiss holds the selected session's row when a scan leaves
// it out. One scan can miss a live session (a slow PTY list, a session between
// restart steps), and dropping the row moves the selection and the preview to
// another session. Only a session the previous scan returned is held, so a
// stored row that was never live still goes at once. A session still missing
// after selectedMissGrace scans is gone, and one being torn down is never held.
func (m *Model) keepSelectedThroughMiss(merged []domain.Session, prevScan map[string]bool) []domain.Session {
	it, ok := m.selectedSessionItem()
	if !ok || it.session.ID == "" {
		m.selectedMissID, m.selectedMisses = "", 0
		return merged
	}
	id := it.session.ID
	for _, s := range merged {
		if s.ID == id {
			m.selectedMissID, m.selectedMisses = "", 0
			return merged
		}
	}
	if m.isTerminatingSession(id) {
		return merged
	}
	if m.selectedMissID != id {
		if !prevScan[id] {
			return merged
		}
		m.selectedMissID, m.selectedMisses = id, 0
	}
	m.selectedMisses++
	if m.selectedMisses > selectedMissGrace {
		m.selectedMissID, m.selectedMisses = "", 0
		return merged
	}
	for _, s := range m.allSessions {
		if s.ID == id {
			return append(merged, s)
		}
	}
	return merged
}

func (m *Model) applyRecreateMutagen(msg recreateMutagenMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		if msg.background {
			// Reconciliation, not a request: report it and move on rather than
			// interrupting whatever the user is doing.
			m.logPersistent("sync reconcile failed for %s: %v", msg.session.ID, msg.err)
			return m, m.showToast("⚠️  file sync could not be created for this session", true, 8*time.Second)
		}
		m.lastError = fmt.Sprintf("Failed to recreate mutagen sync: %v", msg.err)
		m.state = viewStateError
		return m, nil
	}

	// Update the session in the list and the master session slice
	items := m.list.Items()
	for i, it := range items {
		if sessItem, ok := it.(item); ok && sessItem.session.ID == msg.session.ID {
			sessItem.session = msg.session
			sessItem.syncStale = false
			items[i] = sessItem
			break
		}
	}
	m.list.SetItems(items)
	for i, s := range m.allSessions {
		if s.ID == msg.session.ID {
			m.allSessions[i] = msg.session
			break
		}
	}
	// The old health verdict is for the terminated sync — drop it and
	// re-check so the stale marker clears (or reappears) promptly.
	delete(m.syncHealth, msg.session.ID)

	// Persist the updated session (with new sync ID and local path)
	if m.db != nil {
		ctx := context.Background()
		_ = m.db.Save(ctx, &msg.session)
	}

	m.state = viewStateMain
	return m, checkSyncHealth(m.cfg, append([]domain.Session(nil), m.allSessions...))
}

func (m *Model) applyScanAgents(msg agent.ScanAgentsMsg) (tea.Model, tea.Cmd) {
	_ = appendDebugLog(fmt.Sprintf("[ui %s] ScanAgentsMsg: err=%v agents=%d state=%d loadingNext=%d\n", time.Now().Format("15:04:05.000"), msg.Err, len(msg.Agents), m.state, m.loadingNext))
	if msg.Err != nil {
		m.lastError = fmt.Sprintf("Failed to scan agents: %v", msg.Err)
		m.state = viewStateError
		return m, nil
	}
	m.agentPicker = NewAgentPickerModel(msg.Agents)
	m.agentPicker.SetModelSource(m.selectedRemote.Host, remoteModelLister(m.selectedRemote), agentDefaultModels(m.cfg))
	// Only the create wizard scans into viewStateAgentPicker; a restart has
	// its own picker state.
	if m.loadingNext == viewStateAgentPicker {
		m.agentPicker.allowPreferred = true
		m.agentPicker.Preselect(m.cfg.RoleAgent(string(m.sessionCfg.Role)))
	}
	h, v := docStyle.GetFrameSize()
	m.agentPicker.SetSize(m.width-h, m.height-v)
	m.state = m.loadingNext
	return m, nil
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return "…"
	}
	return string(r[:max-1]) + "…"
}

func prReviewForeground(status string) color.Color {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "approved":
		return lipgloss.Color("#00FF00")
	case "changes_requested":
		return lipgloss.Color("#FF0000")
	case "pending":
		return lipgloss.Color("#FFA500")
	default:
		return lipgloss.Color("#7D7D7D")
	}
}

// mainPanelFrame is the left padding inside the main panel's Width.
// There is no border. lipgloss counts padding inside Width, so a line wider
// than Width minus this wraps. The viewport uses the same width.
const mainPanelFrame = 2

// mainPanelWidth is the total width of the main panel, chrome included.
func (m *Model) mainPanelWidth() int {
	h, _ := docStyle.GetFrameSize()
	return m.width - (m.width / 3) - h - 2
}

// mainContentWidth is how much of the main panel is actually available to draw
// in. Both the layout and the viewport size derive from this so they cannot
// drift apart.
func (m *Model) mainContentWidth() int {
	return max(1, m.mainPanelWidth()-mainPanelFrame)
}

func (m *Model) renderMainView() string {
	if m.transcriptZoomActive() {
		return m.renderTranscriptZoom()
	}
	// Split View
	mainWidth := m.mainPanelWidth()

	// Sidebar
	var sidebar string
	if m.currentTab == tabSessions {
		sidebar = m.list.View()
	} else {
		sidebar = m.daemonList.View()
	}

	// Main Panel
	var mainContent string
	switch m.currentTab {
	case tabSessions:
		mainContent = m.renderSessionPanel(mainWidth)
	case tabDaemons:
		mainContent = m.renderDaemonPanel(mainWidth)
	}

	if mainContent == "" {
		if m.currentTab == tabSessions && m.list.SelectedItem() == nil {
			mainContent = "\n\n  No session selected.\n  Press 'm' for Admin Menu."
		}
	}

	mainStyle := lipgloss.NewStyle().
		PaddingLeft(2).
		Width(mainWidth)

	columns := lipgloss.JoinHorizontal(lipgloss.Top, sidebar, mainStyle.Render(mainContent))

	headerW := m.width - 4 // docStyle margins
	if headerW < 1 {
		headerW = 1
	}
	sessions, needs := m.headerSessionCounts()
	header := m.renderHeader(m.a1HostLabel(), sessions, needs, m.discoveryPending, headerW)

	contentWidth := m.width - 4 // docStyle margins
	if contentWidth < 1 {
		contentWidth = 1
	}

	body := header + "\n\n" + columns + "\n"
	if panel := m.renderFeedPanel(contentWidth); panel != "" {
		body += panel + "\n"
	}
	body += m.mainFooter(contentWidth)
	if banner := m.renderAWSCredExpiryBanner(); banner != "" {
		body = banner + "\n" + body
	}
	return docStyle.Render(body)
}

// renderSessionPanel builds the right-hand panel for the currently selected row.
func (m *Model) renderSessionPanel(mainWidth int) string {
	it, ok := m.selectedSessionItem()
	if !ok {
		return ""
	}
	contentW := mainWidth - mainPanelFrame
	if contentW < 1 {
		contentW = 1
	}
	toast := m.snapshotToastBlock()
	s := it.session
	if cs, creating := m.creatingSessions[s.ID]; creating {
		return m.renderCreatingPanel(cs, contentW) + toast
	}
	if ts, terminating := m.terminatingSessions[s.ID]; terminating {
		return m.renderTerminatingPanel(ts, contentW) + toast
	}
	return m.renderDetailAndPreview(it, contentW, toast)
}

func (m *Model) renderDetailAndPreview(it item, contentW int, toast string) string {
	detail, preview := m.fitSessionColumn(it, contentW, toast, m.list.Height())
	m.viewport.SetHeight(preview)
	var b strings.Builder
	if detail != "" {
		b.WriteString(detail)
		b.WriteByte('\n')
	}
	if toast != "" {
		b.WriteString(strings.TrimPrefix(toast, "\n"))
	}
	b.WriteString(m.renderPreviewCaption(contentW))
	if preview > 0 {
		b.WriteByte('\n')
		b.WriteString(m.viewport.View())
	}
	return b.String()
}

func (m *Model) renderPreviewCaption(width int) string {
	if m.transcriptPreviewActive() {
		hint := "  " + statusStyle.Render("[/] scroll · ctrl+o terminal · ctrl+g focus")
		if m.transcriptFocused {
			hint = "  " + statusStyle.Render("j/k move · enter expand · esc back")
		}
		return truncateToWidth(statusStyle.Render("Transcript · z full screen · a attach terminal")+hint, width)
	}
	scrollHint := "  " + statusStyle.Render("[/] scroll · ctrl+o transcript") + m.previewPanHint()
	return truncateToWidth(statusStyle.Render("Preview · a attach full terminal")+scrollHint, width)
}

func (m *Model) snapshotToastBlock() string {
	if m.snapshotToast == "" {
		return ""
	}
	toastStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	if m.snapshotToastError {
		toastStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	}
	return "\n" + toastStyle.Render(m.snapshotToast) + "\n"
}

func sessionRowCount(items []list.Item) int {
	n := 0
	for _, li := range items {
		it, ok := li.(item)
		if ok && !it.header {
			n++
		}
	}
	return n
}

// headerSessionCounts counts remote-filtered sessions, including rows a
// collapsed group is hiding. Group headers are not sessions.
func (m *Model) headerSessionCounts() (sessions, needs int) {
	items := m.sessionsForHeader()
	return sessionRowCount(items), needsYouCount(items)
}

func (m *Model) sessionsForHeader() []list.Item {
	if m.filteredSessions == nil {
		return m.list.Items()
	}
	live := map[string]item{}
	for _, li := range m.list.Items() {
		it, ok := li.(item)
		if ok && !it.header && it.session.ID != "" {
			live[it.session.ID] = it
		}
	}
	out := make([]list.Item, 0, len(m.filteredSessions))
	for _, it := range m.filteredSessions {
		if cur, ok := live[it.session.ID]; ok {
			it = cur
		}
		out = append(out, it)
	}
	return out
}

// rowChromeByID is the latest activity for each session. List rows win,
// because a hint can land after the last filter. Hidden rows stay on the
// filtered copy.
func (m *Model) rowChromeByID() map[string]item {
	out := map[string]item{}
	for _, it := range m.filteredSessions {
		if it.session.ID != "" && !it.header {
			out[it.session.ID] = it
		}
	}
	for _, li := range m.list.Items() {
		it, ok := li.(item)
		if ok && !it.header && it.session.ID != "" {
			out[it.session.ID] = it
		}
	}
	return out
}

// keepRowChrome copies waiting and failure state onto a rebuilt row.
// makeItem already set creating and terminating, and those stay.
func keepRowChrome(it, prev item) item {
	if it.activity == "" {
		it.activity = prev.activity
	}
	it.needsInput = prev.needsInput
	it.escalated = prev.escalated
	return it
}

// renderDaemonPanel builds the right-hand panel for the currently selected row.
func (m *Model) renderDaemonPanel(mainWidth int) string {
	var mainContent string
	if sel := m.daemonList.SelectedItem(); sel != nil {
		d := sel.(daemonItem).daemon
		contentW := mainWidth - mainPanelFrame
		if contentW < 20 {
			contentW = 20
		}

		statusLabel := string(d.Status)
		switch d.Status {
		case domain.DaemonStatusRunning:
			statusLabel = successStyle.Render(statusLabel)
		case domain.DaemonStatusStopped:
			statusLabel = failStyle.Render(statusLabel)
		}

		kind := d.Kind
		if kind == "" {
			kind = "trigger"
		}
		label := daemonKindLabel(kind)
		daemonLines := []string{
			activeStyle.Render(label) + "  " + d.RemoteHost,
		}
		switch kind {
		case string(remotesvc.KindServe):
			daemonLines = append(daemonLines, "In-pane agents talk to this process (skill / aiman session).")
		case string(remotesvc.KindGateway):
			daemonLines = append(daemonLines, "Phone HTTP/WebSocket proxy in front of the agent API socket.")
		case string(remotesvc.KindFeed):
			daemonLines = append(daemonLines, "Event feed collector (aiman feed collect).")
		default:
			daemonLines = append(daemonLines, "Autonomous GitHub/cron trigger daemon.")
		}
		daemonLines = append(daemonLines, "Status: "+statusLabel)
		if d.Driver != "" && d.Driver != "none" {
			daemonLines = append(daemonLines, "Driver: "+d.Driver)
		}
		if d.Version != "" {
			daemonLines = append(daemonLines, "Version: "+d.Version)
		}
		if kind == string(remotesvc.KindServe) {
			if d.SocketOK {
				daemonLines = append(daemonLines, "Socket: "+successStyle.Render("~/.aiman/aiman.sock"))
			} else {
				daemonLines = append(daemonLines, "Socket: "+failStyle.Render("down"))
			}
		}
		if !d.UpdatedAt.IsZero() {
			daemonLines = append(daemonLines, "Last Seen: "+d.UpdatedAt.Format("15:04:05"))
		}

		if kind == string(remotesvc.KindTrigger) || kind == "" {
			var managed []string
			for _, s := range m.allSessions {
				if s.RemoteHost == d.RemoteHost && s.Mode == domain.SessionModeAutonomous {
					managed = append(managed, fmt.Sprintf("- %s (%s)", s.IssueKey, s.Status))
				}
			}
			if len(managed) > 0 {
				daemonLines = append(daemonLines, "", activeStyle.Render("Managed Sessions:"))
				daemonLines = append(daemonLines, managed...)
			} else {
				daemonLines = append(daemonLines, "", "No active autonomous sessions.")
			}
		} else if hint := agentAPIStatusHint(d); hint != "" {
			daemonLines = append(daemonLines, "", hint)
		}

		sep := statusStyle.Render(strings.Repeat("─", contentW))
		infoRaw := strings.Join(daemonLines, "\n") + "\n" + sep + "\n"
		infoPanel := lipgloss.NewStyle().Width(contentW).Render(infoRaw)

		var outputPanel strings.Builder
		outputPanel.WriteString("\n" + strings.Repeat("─", contentW) + "\n")
		outputPanel.WriteString(statusStyle.Render("i install/enable  s restart  c reload  u update  r probe  ctrl+k stop") + "\n")
		switch {
		case strings.TrimSpace(m.viewport.View()) != "":
			outputPanel.WriteString(m.viewport.View())
		case d.Logs != "":
			outputPanel.WriteString(d.Logs)
		case kind == string(remotesvc.KindServe) && d.Status != domain.DaemonStatusRunning:
			outputPanel.WriteString("\n  " + agentAPIStatusHint(d))
		case d.Status != domain.DaemonStatusRunning:
			outputPanel.WriteString("\n  Service is not running. Press i to install.")
		default:
			outputPanel.WriteString("\n  Press r to fetch logs.")
		}

		mainContent = infoPanel + outputPanel.String()
	} else {
		mainContent = "\n\n  No daemon selected."
	}
	return mainContent
}

// renderAWSCredExpiryBanner warns when any delegated AWS credential is within
// awsCredExpiryWarnWindow of expiry (or already expired). Empty when all are healthy.
func (m *Model) renderAWSCredExpiryBanner() string {
	now := time.Now()

	// A refresh started anywhere (here or on the credentials page) stays visible while it
	// runs, even when nothing is near expiry — that is the only feedback the user gets
	// once they leave the credentials page.
	glyph := "⚠"
	color := lipgloss.Color("3") // amber: expiry approaching
	text := formatAWSCredExpiryBanner(filterExpiryItemsByAllowlist(m.awsCredExpiry, m.cfg), now)
	switch {
	case m.awsCredRefreshing || m.awsCredentials.Refreshing():
		glyph = "🔑"
		color = lipgloss.Color("4") // blue: work in progress, nothing wrong
		text = "Refreshing AWS credentials… (continues in the background)"
	case text == "":
		return ""
	default:
		for _, it := range m.awsCredExpiry {
			if urgencyOf(it.expiresAt, now) == expiryExpired {
				color = lipgloss.Color("1") // red: already expired
				break
			}
		}
	}

	return lipgloss.NewStyle().
		Foreground(lipgloss.Color("0")).
		Background(color).
		Bold(true).
		Padding(0, 1).
		Render(glyph + "  " + text)
}

func (m *Model) handleRestartAgentPickerUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		if !m.agentPicker.inModelFlow() && m.agentPicker.list.FilterState() != list.Filtering {
			m.state = viewStateMain
			m.restartingSession = nil
			return m, nil
		}
	}

	var subModel tea.Model
	var cmd tea.Cmd
	subModel, cmd = m.agentPicker.Update(msg)
	m.agentPicker = subModel.(AgentPickerModel)

	if m.agentPicker.selected != nil {
		m.sessionCfg.Agent = m.agentPicker.selected
		m.agentPicker.selected = nil // prevent re-dispatch on subsequent keypresses
		_ = appendDebugLog(fmt.Sprintf("[ui %s] agent selected: %s\n", time.Now().Format("15:04:05.000"), m.sessionCfg.Agent.Name))
		// Inject all globally stored secrets on restart.
		if secrets, err := m.db.ListSecrets(context.Background()); err == nil {
			m.sessionCfg.EnvSecrets = secrets
		}
		m.priorSnapshotCandidate = nil
		m.sessionCfg.PriorSnapshot = nil
		if m.restartingSession != nil && m.sessionCfg.Agent != nil {
			if usecase.AdoptRestartAgent(m.restartingSession, m.sessionCfg.Agent.Name) {
				m.sessionCfg.FreshAgent = true
			}
		}
		return m, m.startBackgroundRestart()
	}

	return m, cmd
}

// restartSession runs the restart/revive itself. placeholderID correlates
// its progress and result with the background-tracking entry registered by
// startBackgroundRestart, exactly like background session creation.
func (m *Model) restartSession(placeholderID string) tea.Cmd {
	// Capture all required state at dispatch time (before the goroutine starts)
	// to avoid data races with the TUI loop running concurrently.
	s := m.restartingSession
	sessionCfg := m.sessionCfg
	cfg := m.cfg
	db := m.db
	flowManager := m.flowManager
	checklistDir := laptopChecklistDir()
	legacyStopped := s != nil && m.legacyStoppedID != "" && m.legacyStoppedID == s.ID

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	if cs, ok := m.creatingSessions[placeholderID]; ok {
		if cs.cancel != nil {
			cs.cancel()
		}
		cs.cancel = cancel
	}

	return func() (retMsg tea.Msg) {
		logf := func(format string, args ...interface{}) {
			line := fmt.Sprintf("[restart %s] "+format+"\n", append([]interface{}{time.Now().Format("15:04:05.000")}, args...)...)
			_ = appendDebugLog(line)
		}
		defer func() {
			cancel()
			if r := recover(); r != nil {
				retMsg = sessionCreateMsg{err: fmt.Errorf("restart panicked: %v", r), placeholderID: placeholderID}
			}
			logf("goroutine done, retMsg=%T err=%v", retMsg, func() interface{} {
				if sm, ok := retMsg.(sessionCreateMsg); ok {
					return sm.err
				}
				return nil
			}())
		}()
		logf("started")

		if s == nil {
			return sessionCreateMsg{err: fmt.Errorf("no session to restart"), placeholderID: placeholderID}
		}

		s.ID = strings.TrimSpace(s.ID)
		if s.ID == "" {
			return sessionCreateMsg{err: fmt.Errorf("session ID is empty"), placeholderID: placeholderID}
		}
		if sessionCfg.Agent == nil {
			return sessionCreateMsg{err: fmt.Errorf("no agent selected for restart"), placeholderID: placeholderID}
		}

		remote, ok := resolveRemote(cfg, *s)
		if !ok {
			return sessionCreateMsg{err: fmt.Errorf("no active remote configured"), placeholderID: placeholderID}
		}

		logf("session=%s remote=%s@%s agent=%s", s.TerminalName, remote.User, remote.Host, sessionCfg.Agent.Command)
		mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})

		var engine domain.SkillEngine
		if flowManager != nil {
			engine = flowManager.SkillEngine
		}
		req := usecase.RestartRequest{
			Cfg:           cfg,
			Session:       s,
			SessionCfg:    sessionCfg,
			ChecklistDir:  checklistDir,
			LegacyStopped: legacyStopped,
			NoUpdateGuard: !cfg.AgentUpdateGuards(),
			EnsureIgnored: func(ctx context.Context, root string) error {
				return git.NewManager(&cfg.Git).EnsureAimanSessionFilesGitignored(ctx, mgr, root)
			},
			Status: func(msg string) { m.sendStatusFor(placeholderID, msg) },
			Log:    func(format string, args ...any) { logf(format, args...) },
		}
		if clearer, ok := db.(interface {
			ClearNativeAgentIdentity(context.Context, string) error
		}); ok {
			req.ClearIdentity = clearer.ClearNativeAgentIdentity
		}
		if err := usecase.RestartSession(ctx, mgr, engine, req); err != nil {
			logf("restart FAILED: %v", err)
			return sessionCreateMsg{err: err, placeholderID: placeholderID}
		}

		if db != nil {
			_ = db.Save(ctx, s)
		}
		return sessionCreateMsg{session: *s, placeholderID: placeholderID}
	}
}

// reviewChangeDirRefusal is the toast for c on a review session. Its agent
// runs in an aiman-owned scratch directory and must never run under the PR
// checkout.
const reviewChangeDirRefusal = "⚠️  review sessions run in their own directory; c does not apply"

func (m *Model) handleChangeDirConfirmUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "y":
			if m.changingDirSession != nil && (m.changingDirSession.ReviewPR != "" || m.changingDirSession.FixPR != "") {
				m.state = viewStateMain
				m.changingDirSession = nil
				return m, m.showToast(reviewChangeDirRefusal, true, 5*time.Second)
			}
			// We need to update the session's WorkingDirectory
			m.changingDirSession.WorkingDirectory = m.sessionCfg.Directory
			if !strings.HasPrefix(m.changingDirSession.WorkingDirectory, m.changingDirSession.WorktreePath) {
				m.changingDirSession.WorkingDirectory = filepath.Join(m.changingDirSession.WorktreePath, m.sessionCfg.Directory)
			}

			// Reuse the restart machinery; it will use the updated WorkingDirectory
			m.restartingSession = m.changingDirSession
			m.changingDirSession = nil

			// We need to ensure sessionCfg has an agent.
			// If not set, use the session's current agent if we can find it, or ask.
			// For now, we'll try to find it in the scanner list.
			if m.sessionCfg.Agent == nil {
				m.loadingMsg = "Scanning agents..."
				m.loadingNext = viewStateRestartAgentPicker
				m.state = viewStateLoading
				return m, m.fetchAgents()
			}

			return m, m.startBackgroundRestart()
		case "n", "esc":
			m.state = viewStateMain
			m.changingDirSession = nil
			return m, nil
		}
	}
	return m, nil
}

func (m *Model) handleRestartConfirmUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "y", "enter":
			m.noteLegacyStopped()
			// A known agent was already resolved before this confirm (see
			// handleSessionManageKey) — skip the picker and resume directly.
			if m.sessionCfg.Agent != nil {
				return m, m.startBackgroundRestart()
			}
			return m.startAgentPickerRestart()
		case "S":
			m.noteLegacyStopped()
			m.sessionCfg.Agent = nil
			return m.startAgentPickerRestart()
		case "n", "esc":
			m.state = viewStateMain
			m.restartingSession = nil
			m.legacyStoppedID = ""
			return m, nil
		}
	}
	return m, nil
}

func (m *Model) handleSnapshotPreviewUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "y", "enter":
			m.sessionCfg.PriorSnapshot = m.priorSnapshotCandidate
			if m.priorSnapshotCandidate != nil {
				_ = m.db.MarkSnapshotInjected(context.Background(), m.priorSnapshotCandidate.ID)
			}
			m.priorSnapshotCandidate = nil
			return m, m.startBackgroundRestart()
		case "n":
			m.sessionCfg.PriorSnapshot = nil
			m.priorSnapshotCandidate = nil
			return m, m.startBackgroundRestart()
		case "esc":
			m.priorSnapshotCandidate = nil
			m.restartingSession = nil
			m.state = viewStateMain
			return m, nil
		}
	}
	return m, nil
}

func (m *Model) handleSnapshotBrowserUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok {
		if km.String() == "esc" && m.snapshotBrowser.confirmDelete == nil {
			m.state = viewStateMain
			return m, nil
		}
	}
	var sub tea.Model
	var cmd tea.Cmd
	sub, cmd = m.snapshotBrowser.Update(msg)
	m.snapshotBrowser = sub.(SnapshotBrowserModel)
	return m, cmd
}

func (m *Model) handleArchivePreviewUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "enter":
			p := m.archivePreview
			m.archivePreview = nil
			m.state = viewStateMain
			if p != nil && p.snapshot != nil {
				// Auto-clear is a fallback; snapshotSavedMsg normally replaces this.
				return m, tea.Batch(persistSnapshotCmd(m.snapshotManager, p.snapshot, p.session, m.cfg), m.showToast("📸 Saving archive…", false, 15*time.Second))
			}
			return m, nil
		case "esc":
			m.archivePreview = nil
			m.state = viewStateMain
			return m, nil
		case "d":
			// Dump raw and cleaned pane content to /tmp for inspection.
			if p := m.archivePreview; p != nil {
				name := p.session.TerminalName
				rawPath := filepath.Join(os.TempDir(), "aiman-"+name+"-raw.txt")
				cleanedPath := filepath.Join(os.TempDir(), "aiman-"+name+"-cleaned.txt")
				_ = os.WriteFile(rawPath, []byte(p.rawPane), 0600)
				_ = os.WriteFile(cleanedPath, []byte(p.cleanedPane), 0600)
				return m, m.showToast(fmt.Sprintf("📄 Dumped to /tmp/aiman-%s-{raw,cleaned}.txt", name), false, 6*time.Second)
			}
			return m, nil
		}
	}
	// Forward scroll events to the viewport.
	var cmd tea.Cmd
	m.archivePreviewVP, cmd = m.archivePreviewVP.Update(msg)
	return m, cmd
}

// buildArchivePreviewBody renders the scrollable body of the archive preview dialog.
func buildArchivePreviewBody(p *archivePreviewData, inner int) string {
	sectionStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	bulletStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	warnStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	wrapStyle := lipgloss.NewStyle().Width(inner - 4) // "  • " = 4 chars
	sentWrap := lipgloss.NewStyle().Width(inner - 2)  // "  " indent = 2 chars

	var b strings.Builder
	if p == nil || p.summary == nil {
		return ""
	}

	if len(p.summary.Overview) > 0 {
		b.WriteString(sectionStyle.Render("Overview") + "\n")
		for _, sentence := range p.summary.Overview {
			for _, l := range strings.Split(sentWrap.Render(sentence), "\n") {
				b.WriteString("  " + strings.TrimRight(l, " ") + "\n")
			}
		}
		b.WriteString("\n")
	}

	if len(p.summary.Details) > 0 {
		b.WriteString(sectionStyle.Render("Details") + "\n")
		for _, d := range p.summary.Details {
			lines := strings.Split(wrapStyle.Render(d), "\n")
			b.WriteString("  " + bulletStyle.Render("•") + " " + strings.TrimRight(lines[0], " ") + "\n")
			for _, l := range lines[1:] {
				b.WriteString("    " + strings.TrimRight(l, " ") + "\n")
			}
		}
		b.WriteString("\n")
	}

	if len(p.summary.Actions) > 0 {
		b.WriteString(sectionStyle.Render("Needs Attention") + "\n")
		for _, a := range p.summary.Actions {
			lines := strings.Split(wrapStyle.Render(a), "\n")
			b.WriteString("  " + warnStyle.Render("⚠") + " " + strings.TrimRight(lines[0], " ") + "\n")
			for _, l := range lines[1:] {
				b.WriteString("    " + strings.TrimRight(l, " ") + "\n")
			}
		}
		b.WriteString("\n")
	}

	if len(p.summary.NextSteps) > 0 {
		b.WriteString(sectionStyle.Render("Next Steps") + "\n")
		for _, s := range p.summary.NextSteps {
			lines := strings.Split(wrapStyle.Render(s), "\n")
			b.WriteString("  " + bulletStyle.Render("→") + " " + strings.TrimRight(lines[0], " ") + "\n")
			for _, l := range lines[1:] {
				b.WriteString("    " + strings.TrimRight(l, " ") + "\n")
			}
		}
		b.WriteString("\n")
	}

	// Prompt preview — shows exactly what was sent to the model.
	codeStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	if p.promptHead != "" || p.promptTail != "" {
		b.WriteString(sectionStyle.Render("Prompt Preview") + "\n")
		b.WriteString(codeStyle.Render(fmt.Sprintf(
			"  head: %d chars sent  ·  tail: %d chars sent  ·  cleaned total: %d chars\n",
			min(len(p.cleanedPane), ai.MaxHeadChars),
			min(len(p.cleanedPane), ai.MaxTailChars),
			len(p.cleanedPane),
		)))
		b.WriteString("\n")

		headLabel := fmt.Sprintf("── SESSION START (first %d chars) ──", ai.MaxHeadChars)
		b.WriteString(codeStyle.Render("  "+headLabel) + "\n")
		for _, l := range strings.Split(p.promptHead, "\n") {
			b.WriteString(codeStyle.Render("  "+l) + "\n")
		}
		b.WriteString("\n")

		if len(p.cleanedPane) > ai.MaxHeadChars {
			tailLabel := fmt.Sprintf("── SESSION RECENT ACTIVITY (last %d chars) ──", ai.MaxTailChars)
			b.WriteString(codeStyle.Render("  "+tailLabel) + "\n")
			for _, l := range strings.Split(p.promptTail, "\n") {
				b.WriteString(codeStyle.Render("  "+l) + "\n")
			}
			b.WriteString("\n")
		}
	}

	return b.String()
}

// promptHeadTail returns the head and tail of cleaned pane content that will be
// sent to the AI, mirroring the logic in OllamaIntelligence.SummariseSession.
func promptHeadTail(cleaned string) (head, tail string) {
	head = cleaned
	if len(cleaned) > ai.MaxHeadChars {
		head = cleaned[:ai.MaxHeadChars] + "\n...[truncated]"
	}
	tail = cleaned
	if len(cleaned) > ai.MaxTailChars {
		tail = "...[truncated]\n" + cleaned[len(cleaned)-ai.MaxTailChars:]
	}
	return head, tail
}

func initArchiveSteps() []archiveStep {
	steps := make([]archiveStep, len(archiveStepLabels))
	for i, l := range archiveStepLabels {
		steps[i] = archiveStep{label: l}
	}
	return steps
}

func (m *Model) handleArchiveProgressUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		if msg.String() == "esc" || msg.String() == "ctrl+c" {
			m.archivePreview = nil
			m.archiveSteps = nil
			m.state = viewStateMain
			return m, nil
		}
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.provisionSpinner, cmd = m.provisionSpinner.Update(msg)
		return m, cmd
	}
	// Forward all other msgs to main Update so step/ready messages are handled
	return m, nil
}

func (m *Model) View() tea.View {
	v := newView(m.viewString())
	if !m.mouseEnabled {
		v.MouseMode = tea.MouseModeNone
	}
	return v
}
