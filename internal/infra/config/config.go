package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/cgroup"
	"github.com/bouwerp/aiman/internal/selfupdate"
	"gopkg.in/yaml.v3"
)

const (
	DirName      = ".aiman"
	ConfigName   = "config.yaml"
	DBName       = "aiman.db"
	LogName      = "aiman.log"
	DebugLogName = "debug.log"
)

type Config struct {
	Integrations  Integrations             `yaml:"integrations"`
	Git           GitConfig                `yaml:"git,omitempty"`
	Features      FeatureFlags             `yaml:"features,omitempty"`
	Skills        SkillsConfig             `yaml:"skills,omitempty"`
	AI            AIConfig                 `yaml:"ai,omitempty"`
	AWS           AWSDefaults              `yaml:"aws,omitempty"`
	AgentDefaults map[string]AgentDefaults `yaml:"agent_defaults,omitempty"`
	Agents        AgentsConfig             `yaml:"agents,omitempty"`
	Sync          SyncConfig               `yaml:"sync,omitempty"`
	Gateway       GatewayConfig            `yaml:"gateway,omitempty"`
	Usage         UsageConfig              `yaml:"usage,omitempty"`
	// Notifications configures push/webhook/Slack delivery.
	Notifications NotificationsConfig `yaml:"notifications,omitempty"`
	// Verify configures aiman verify reviewer sessions.
	Verify VerifyConfig `yaml:"verify,omitempty"`
	// Handover configures the handover child agent.
	Handover HandoverConfig `yaml:"handover,omitempty"`
	// Overview configures overview runs.
	Overview OverviewConfig `yaml:"overview,omitempty"`
	// Sessions configures how sessions on a host may reach each other.
	Sessions SessionsConfig `yaml:"sessions,omitempty"`
	// Design configures where coordinator design pages are published.
	Design DesignConfig `yaml:"design,omitempty"`
	// Artifacts configures the artifact host and its R2 bucket.
	Artifacts ArtifactsConfig `yaml:"artifacts,omitempty"`
	// Review configures PR review sessions.
	Review ReviewConfig `yaml:"review,omitempty"`
	// CI configures serve's PR watcher.
	CI CIConfig `yaml:"ci,omitempty"`
	// Repos maps an owner/name slug to the bootstrap applied to its new
	// worktrees.
	Repos map[string]RepoBootstrap `yaml:"repos,omitempty"`
	// Coordinator configures how children deliver work to their coordinator.
	Coordinator CoordinatorConfig `yaml:"coordinator,omitempty"`
	// Roles overrides agent, model and effort for sessions with a role.
	Roles RolesConfig `yaml:"roles,omitempty"`
	// Host configures how serve keeps the host's aiman binaries current.
	Host HostConfig `yaml:"host,omitempty"`
	// Resources configures per-session cgroup limits and scratch directories.
	Resources ResourcesConfig `yaml:"resources,omitempty"`
	// Harness configures scenario runs for human testers.
	Harness HarnessConfig `yaml:"harness,omitempty"`
	// Feed configures serve's event feed.
	Feed FeedConfig `yaml:"feed,omitempty"`
	// Memory configures shared notes (docs/specs/memory-notes.md).
	Memory MemoryConfig `yaml:"memory,omitempty"`
	// Slack configures the aiman slack CLI on this machine.
	Slack SlackConfig `yaml:"slack,omitempty"`
	// Jira configures the aiman jira CLI on this machine.
	Jira JiraCLIConfig `yaml:"jira,omitempty"`
	// LocalModels is the local_models block serve reads; on the laptop it
	// lives on each remote.
	LocalModels  []LocalModel `yaml:"local_models,omitempty"`
	Remotes      []Remote     `yaml:"remotes"`
	ActiveRemote string       `yaml:"active_remote"`

	// PermissionsTightened records that Load had to remove group/other access
	// from the config file, meaning the API token in it had been readable by
	// other users. Not persisted.
	PermissionsTightened bool `yaml:"-"`
	// PermissionsError records why the repair failed, if it did. Not persisted.
	PermissionsError error `yaml:"-"`
	// Warnings lists config keys Load accepted but ignores. The caller shows
	// them to the user. Not persisted.
	Warnings []string `yaml:"-"`
}

// ServeConfig is the subset of settings used by aiman serve on a remote host.
// It excludes remotes because they describe the machine that runs the TUI.
type ServeConfig struct {
	Integrations  Integrations             `yaml:"integrations"`
	Git           GitConfig                `yaml:"git,omitempty"`
	Skills        SkillsConfig             `yaml:"skills,omitempty"`
	AgentDefaults map[string]AgentDefaults `yaml:"agent_defaults,omitempty"`
	Agents        AgentsConfig             `yaml:"agents,omitempty"`
	Gateway       GatewayConfig            `yaml:"gateway,omitempty"`
	Usage         UsageConfig              `yaml:"usage,omitempty"`
	// Notifications configures push/webhook/Slack delivery.
	Notifications NotificationsConfig `yaml:"notifications,omitempty"`
	// Verify configures aiman verify reviewer sessions.
	Verify VerifyConfig `yaml:"verify,omitempty"`
	// Handover configures the handover child agent.
	Handover HandoverConfig `yaml:"handover,omitempty"`
	// Overview configures overview runs.
	Overview OverviewConfig `yaml:"overview,omitempty"`
	// Sessions configures how sessions on a host may reach each other.
	Sessions SessionsConfig `yaml:"sessions,omitempty"`
	// Design configures where coordinator design pages are published.
	Design DesignConfig `yaml:"design,omitempty"`
	// Artifacts configures the artifact host and its R2 bucket.
	Artifacts ArtifactsConfig `yaml:"artifacts,omitempty"`
	// Review configures PR review sessions.
	Review ReviewConfig `yaml:"review,omitempty"`
	// CI configures serve's PR watcher.
	CI CIConfig `yaml:"ci,omitempty"`
	// Repos maps an owner/name slug to the bootstrap applied to its new
	// worktrees.
	Repos map[string]RepoBootstrap `yaml:"repos,omitempty"`
	// Coordinator configures how children deliver work to their coordinator.
	Coordinator CoordinatorConfig `yaml:"coordinator,omitempty"`
	// Roles overrides agent, model and effort for sessions with a role.
	Roles RolesConfig `yaml:"roles,omitempty"`
	// AWS carries this host's delegations for the phone's AWS sign-in.
	AWS ServeAWSConfig `yaml:"aws,omitempty"`
	// Host configures how serve keeps the host's aiman binaries current.
	Host HostConfig `yaml:"host,omitempty"`
	// Resources configures per-session cgroup limits and scratch directories.
	Resources ResourcesConfig `yaml:"resources,omitempty"`
	// Harness configures scenario runs for human testers.
	Harness HarnessConfig `yaml:"harness,omitempty"`
	// Feed configures serve's event feed.
	Feed FeedConfig `yaml:"feed,omitempty"`
	// Memory configures shared notes (docs/specs/memory-notes.md).
	Memory MemoryConfig `yaml:"memory,omitempty"`
	// LocalModels lists this host's local OpenAI-compatible endpoints.
	LocalModels []LocalModel `yaml:"local_models,omitempty"`
}

// SlackConfig configures the aiman slack CLI.
type SlackConfig struct {
	// Writes set to "off" or "false" (any case) makes aiman slack refuse
	// every command that changes Slack. Unset is on.
	Writes string `yaml:"writes,omitempty"`
}

// WritesOn reports whether aiman slack may change Slack; unset is on.
func (s SlackConfig) WritesOn() bool {
	return writesSwitchOn(s.Writes)
}

// writesSwitchOn reads a writes switch: "off" or "false" (any case) is off,
// anything else, unset included, is on.
func writesSwitchOn(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "off", "false":
		return false
	}
	return true
}

// JiraCLIConfig configures the aiman jira CLI. It is not the
// integrations.jira block the issue picker reads.
type JiraCLIConfig struct {
	// Writes set to "off" or "false" (any case) makes aiman jira refuse
	// every command that changes Jira. Unset is on.
	Writes string `yaml:"writes,omitempty"`
}

// WritesOn reports whether aiman jira may change Jira; unset is on.
func (j JiraCLIConfig) WritesOn() bool {
	return writesSwitchOn(j.Writes)
}

// SessionsConfig configures how sessions on a host may reach each other.
type SessionsConfig struct {
	// PeerNotes lets a session message a visible session outside its tree as
	// a labelled steering note. Nil is on.
	PeerNotes *bool `yaml:"peer_notes,omitempty"`
	// SteerHooks lets an agent's hook claim its queued steering notes while it
	// works, instead of waiting for them to be typed at idle. Nil is on.
	SteerHooks *bool `yaml:"steer_hooks,omitempty"`
}

// PeerNotesOn reports whether peer notes are allowed; unset is on.
func (c SessionsConfig) PeerNotesOn() bool { return c.PeerNotes == nil || *c.PeerNotes }

// SteerHooksOn reports whether steer.claim is served; unset is on.
func (c SessionsConfig) SteerHooksOn() bool { return c.SteerHooks == nil || *c.SteerHooks }

// ServeAWSConfig is the AWS section of the serve config.
type ServeAWSConfig struct {
	Delegations []ServeAWSDelegation `yaml:"delegations,omitempty"`
	// PhoneMint is the kill switch for aws.credentials_put: nil is on.
	PhoneMint *bool `yaml:"phone_mint,omitempty"`
}

// PhoneMintOn reports whether a paired phone may hand serve credentials it
// minted with its own IAM key.
func (c ServeAWSConfig) PhoneMintOn() bool { return c.PhoneMint == nil || *c.PhoneMint }

// ServeAWSDelegation is the non-secret part of one delegation serve needs to
// mint credentials through Identity Center.
type ServeAWSDelegation struct {
	Profile       string   `yaml:"profile,omitempty"`
	AccountID     string   `yaml:"account_id,omitempty"`
	RoleName      string   `yaml:"role_name,omitempty"`
	Regions       []string `yaml:"regions,omitempty"`
	SessionPolicy string   `yaml:"session_policy,omitempty"`
	// SessionPolicyARN is the customer managed session policy every
	// AssumeRole mint passes instead of an inline policy.
	SessionPolicyARN string `yaml:"session_policy_arn,omitempty"`
	DurationSeconds  int    `yaml:"duration_seconds,omitempty"`
	SSOStartURL      string `yaml:"sso_start_url,omitempty"`
	SSORegion        string `yaml:"sso_region,omitempty"`
	SSOAccountID     string `yaml:"sso_account_id,omitempty"`
	SSORoleName      string `yaml:"sso_role_name,omitempty"`
	// ConsoleRegion is the region aws login --remote signs in to.
	ConsoleRegion string `yaml:"console_region,omitempty"`
	// ConsoleUser names the IAM user console sign-in accepts; empty means
	// aiman-signin.
	ConsoleUser string `yaml:"console_user,omitempty"`
}

// AgentsConfig configures agent selection shared by coordinator sessions and
// how serve keeps installed agents up to date.
type AgentsConfig struct {
	// Smart is the smart tier: the agents, in order, for planning, design,
	// ambiguous debugging, review and user-created sessions.
	Smart []PreferredAgent `yaml:"smart,omitempty"`
	// Preferred is the worker tier: the order in which a coordinator may
	// start child agents for well-specified tasks. The same agent may appear
	// more than once with different models.
	Preferred []PreferredAgent `yaml:"preferred"`
	// Update is agents.update.
	Update AgentUpdateConfig `yaml:"update,omitempty"`
}

// IsZero keeps an untouched agents block out of the config while still
// writing smart: [] or preferred: [] when the user clears a list.
func (a AgentsConfig) IsZero() bool {
	return a.Smart == nil && a.Preferred == nil && a.Update.IsZero()
}

// MarshalYAML writes smart and preferred only when they are set, so a block
// that carries just update does not gain empty lists on the way back in.
func (a AgentsConfig) MarshalYAML() (any, error) {
	type out struct {
		Smart     *[]PreferredAgent `yaml:"smart,omitempty"`
		Preferred *[]PreferredAgent `yaml:"preferred,omitempty"`
		Update    AgentUpdateConfig `yaml:"update,omitempty"`
	}
	o := out{Update: a.Update}
	if a.Smart != nil {
		s := a.Smart
		o.Smart = &s
	}
	if a.Preferred != nil {
		p := a.Preferred
		o.Preferred = &p
	}
	return o, nil
}

// Defaults for an unset agents.update block.
const (
	DefaultAgentUpdateMode       = "auto"
	DefaultAgentUpdateWindow     = "03:00-06:00"
	DefaultAgentUpdateCheckEvery = 6 * time.Hour
)

// AgentUpdateConfig is agents.update: how serve probes installed agents for
// new versions and when it applies them.
type AgentUpdateConfig struct {
	// Mode is off, notify or auto. Empty is DefaultAgentUpdateMode. Off
	// launches agents without the guards that disable their own
	// self-updaters.
	Mode string `yaml:"mode,omitempty"`
	// Window is the host-local "HH:MM-HH:MM" range in which auto mode
	// applies updates. Empty is DefaultAgentUpdateWindow.
	Window string `yaml:"window,omitempty"`
	// CheckEvery is the probe interval. Zero is DefaultAgentUpdateCheckEvery.
	CheckEvery time.Duration `yaml:"check_every,omitempty"`
	// Hold lists agent commands that are never updated automatically.
	// Manual updates still run.
	Hold []string `yaml:"hold,omitempty"`
	// Install lists agents serve installs by itself when they are missing.
	// Nil is DefaultAgentUpdateInstall; an empty list installs nothing.
	Install []string `yaml:"install,omitempty"`
}

// DefaultAgentUpdateInstall is the install list of an unset agents.update.
var DefaultAgentUpdateInstall = []string{"freehand"}

// InstallOrDefault is the install list: nil is [freehand], a non-nil empty
// slice stays empty.
func (u AgentUpdateConfig) InstallOrDefault() []string {
	if u.Install == nil {
		return append([]string(nil), DefaultAgentUpdateInstall...)
	}
	return u.Install
}

// IsZero reports whether no agents.update key is set.
func (u AgentUpdateConfig) IsZero() bool {
	return u.Mode == "" && u.Window == "" && u.CheckEvery == 0 && u.Hold == nil && u.Install == nil
}

// MarshalYAML keeps an explicit empty install list (install: []) in the
// file, which omitempty would drop.
func (u AgentUpdateConfig) MarshalYAML() (any, error) {
	type out struct {
		Mode       string        `yaml:"mode,omitempty"`
		Window     string        `yaml:"window,omitempty"`
		CheckEvery time.Duration `yaml:"check_every,omitempty"`
		Hold       []string      `yaml:"hold,omitempty"`
		Install    *[]string     `yaml:"install,omitempty"`
	}
	o := out{Mode: u.Mode, Window: u.Window, CheckEvery: u.CheckEvery, Hold: u.Hold}
	if u.Install != nil {
		i := u.Install
		o.Install = &i
	}
	return o, nil
}

// ModeOrDefault is the configured mode, or DefaultAgentUpdateMode.
func (u AgentUpdateConfig) ModeOrDefault() string {
	if m := strings.TrimSpace(u.Mode); m != "" {
		return m
	}
	return DefaultAgentUpdateMode
}

// WindowOrDefault is the configured window, or DefaultAgentUpdateWindow.
func (u AgentUpdateConfig) WindowOrDefault() string {
	if w := strings.TrimSpace(u.Window); w != "" {
		return w
	}
	return DefaultAgentUpdateWindow
}

// CheckEveryOrDefault is the configured interval, or
// DefaultAgentUpdateCheckEvery.
func (u AgentUpdateConfig) CheckEveryOrDefault() time.Duration {
	if u.CheckEvery > 0 {
		return u.CheckEvery
	}
	return DefaultAgentUpdateCheckEvery
}

// HostConfig is the host block: settings for the aiman install on a host.
type HostConfig struct {
	// Update is host.update.
	Update HostUpdateConfig `yaml:"update,omitempty"`
	// Load is host.load.
	Load HostLoadConfig `yaml:"load,omitempty"`
}

// DefaultAgentNice is the nice increment agents start at when
// host.load.agent_nice is unset.
const DefaultAgentNice = 10

// HostLoadConfig is host.load: how serve keeps the host responsive under
// load. A zero field keeps its default.
type HostLoadConfig struct {
	// MaxInflight caps requests served at once; 0 is 64.
	MaxInflight int `yaml:"max_inflight,omitempty"`
	// PerCallerPerMinute is each session's request budget, with a burst of
	// 60; 0 is 300.
	PerCallerPerMinute int `yaml:"per_caller_per_minute,omitempty"`
	// MaxCaptures caps the pane captures serve makes for itself at once; 0 is 4.
	MaxCaptures int `yaml:"max_captures,omitempty"`
	// AgentNice is the nice increment every agent pty starts at, so the
	// agent and its builds yield to serve and the pty holders. Nil is
	// DefaultAgentNice; 0 runs agents at the holder's priority.
	AgentNice *int `yaml:"agent_nice,omitempty"`
	// PressureGate is host.load.pressure_gate: when serve stops starting new
	// sessions, helpers, review runs and CI runs on memory pressure.
	PressureGate PressureGateConfig `yaml:"pressure_gate,omitempty"`
	// CIParallel caps local CI runs at once on the host; more wait in a FIFO
	// queue. 0 is 2.
	CIParallel int `yaml:"ci_parallel,omitempty"`
}

// Pressure gate defaults: close at the user slice's memory full avg10 of 20,
// open after 30 seconds in a row below 10.
const (
	DefaultPressureCloseFull  = 20.0
	DefaultPressureReopenFull = 10.0
	DefaultPressureHold       = 30 * time.Second
)

// PressureGateConfig is host.load.pressure_gate. A zero field keeps its
// default; Enabled nil is on.
type PressureGateConfig struct {
	Enabled *bool `yaml:"enabled,omitempty"`
	// MemoryFullAvg10 closes the gate at or above it; 0 is 20.
	MemoryFullAvg10 float64 `yaml:"memory_full_avg10,omitempty"`
	// ReopenFullAvg10 is the value full avg10 stays below for Hold before
	// the gate opens; 0 is 10.
	ReopenFullAvg10 float64 `yaml:"reopen_full_avg10,omitempty"`
	// Hold is how long full avg10 stays below ReopenFullAvg10; 0 is 30s.
	Hold time.Duration `yaml:"hold,omitempty"`
}

// On reports whether the gate enforces: unset is on.
func (g PressureGateConfig) On() bool { return g.Enabled == nil || *g.Enabled }

// CloseOrDefault is the close threshold.
func (g PressureGateConfig) CloseOrDefault() float64 {
	if g.MemoryFullAvg10 > 0 {
		return g.MemoryFullAvg10
	}
	return DefaultPressureCloseFull
}

// ReopenOrDefault is the reopen threshold, never above the close threshold.
func (g PressureGateConfig) ReopenOrDefault() float64 {
	v := DefaultPressureReopenFull
	if g.ReopenFullAvg10 > 0 {
		v = g.ReopenFullAvg10
	}
	return min(v, g.CloseOrDefault())
}

// HoldOrDefault is the reopen hold.
func (g PressureGateConfig) HoldOrDefault() time.Duration {
	if g.Hold > 0 {
		return g.Hold
	}
	return DefaultPressureHold
}

// AgentNiceOrDefault is the configured increment, DefaultAgentNice when
// unset, clamped to [0,19].
func (l HostLoadConfig) AgentNiceOrDefault() int {
	if l.AgentNice == nil {
		return DefaultAgentNice
	}
	return min(max(*l.AgentNice, 0), 19)
}

// HostUpdateConfig is host.update: how serve polls for a new aiman release
// and whether it installs one itself.
type HostUpdateConfig struct {
	// Mode is off, notify or auto. Empty is auto; any other value is notify.
	Mode string `yaml:"mode,omitempty"`
	// CheckEvery is the poll interval. Zero is selfupdate.DefaultCheckEvery;
	// a value below selfupdate.MinCheckEvery is raised to it.
	CheckEvery time.Duration `yaml:"check_every,omitempty"`
}

// ModeOrDefault is the configured mode: auto when empty, notify when the
// value is not off, notify or auto.
func (u HostUpdateConfig) ModeOrDefault() string {
	switch m := selfupdate.Mode(strings.TrimSpace(u.Mode)); m {
	case "":
		return string(selfupdate.ModeAuto)
	case selfupdate.ModeOff, selfupdate.ModeNotify, selfupdate.ModeAuto:
		return string(m)
	default:
		return string(selfupdate.ModeNotify)
	}
}

// CheckEveryOrDefault is the configured interval, selfupdate.DefaultCheckEvery
// when unset, and never below selfupdate.MinCheckEvery.
func (u HostUpdateConfig) CheckEveryOrDefault() time.Duration {
	switch {
	case u.CheckEvery <= 0:
		return selfupdate.DefaultCheckEvery
	case u.CheckEvery < selfupdate.MinCheckEvery:
		return selfupdate.MinCheckEvery
	default:
		return u.CheckEvery
	}
}

// AgentUpdateGuards reports whether aiman launches agents with their
// self-updaters disabled. Only agents.update.mode off turns that off.
func (c *Config) AgentUpdateGuards() bool {
	if c == nil {
		return true
	}
	return !strings.EqualFold(strings.TrimSpace(c.Agents.Update.Mode), "off")
}

// VerifyConfig configures reviewer sessions started by aiman verify.
type VerifyConfig struct {
	// Agents are reviewer candidates in order of preference; the first one
	// installed that differs from the worker's agent is used.
	Agents []string `yaml:"agents,omitempty"`
	// BeforePR asks agents to run a review before opening a pull request.
	BeforePR bool `yaml:"before_pr,omitempty"`
	// Timeout bounds one review; zero means the verifier's default.
	Timeout time.Duration `yaml:"timeout,omitempty"`
	// TestCommand runs on the reviewed snapshot; a review passes only when
	// it exits 0. Without it no review can pass.
	TestCommand string `yaml:"test_command,omitempty"`
	// Reproduce runs TestCommand at the base before the reviewer starts and
	// expects it to fail. Unset means on for Bug issues only.
	Reproduce *bool `yaml:"reproduce,omitempty"`
}

// DefaultHandoverTimeout bounds one handover child run when handover.timeout
// is unset.
const DefaultHandoverTimeout = 10 * time.Minute

// DefaultOverviewTimeout bounds one overview run when overview.timeout is
// unset.
const DefaultOverviewTimeout = 10 * time.Minute

// OverviewConfig configures overview runs.
type OverviewConfig struct {
	// Timeout bounds one run; zero means DefaultOverviewTimeout.
	Timeout time.Duration `yaml:"timeout,omitempty"`
}

// RunTimeout is the limit of one overview run.
func (o OverviewConfig) RunTimeout() time.Duration {
	if o.Timeout > 0 {
		return o.Timeout
	}
	return DefaultOverviewTimeout
}

// HandoverConfig configures the child agent that rewrites a session's
// handover and proposes memory candidates.
type HandoverConfig struct {
	// Child turns the handover child on or off. Unset means on.
	Child *bool `yaml:"child,omitempty"`
	// Timeout bounds one child run; zero means DefaultHandoverTimeout.
	Timeout time.Duration `yaml:"timeout,omitempty"`
}

// ChildEnabled reports whether a handover trigger starts a child agent.
func (h HandoverConfig) ChildEnabled() bool {
	return h.Child == nil || *h.Child
}

// ChildTimeout is the configured run limit, or DefaultHandoverTimeout.
func (h HandoverConfig) ChildTimeout() time.Duration {
	if h.Timeout > 0 {
		return h.Timeout
	}
	return DefaultHandoverTimeout
}

// DefaultReviewConsultTimeout bounds a review session's consult when
// review.consult_timeout is unset. A chunked review takes longer than a design
// consult.
const DefaultReviewConsultTimeout = 30 * time.Minute

// DefaultReviewFixTimeout bounds a review's fixer when review.fix_timeout is
// unset.
const DefaultReviewFixTimeout = 60 * time.Minute

// ReviewConfig configures PR review sessions.
type ReviewConfig struct {
	// ConsultTimeout is how long a review session's consult may run without a
	// report; zero means DefaultReviewConsultTimeout.
	ConsultTimeout time.Duration `yaml:"consult_timeout,omitempty"`
	// FixTimeout is how long a review's fixer may run without pushing; zero
	// means DefaultReviewFixTimeout.
	FixTimeout time.Duration `yaml:"fix_timeout,omitempty"`
	// Sandbox holds the compose network for the review sandbox. Empty and
	// "none" are offline; any other value uses compose's default network.
	Sandbox ReviewSandboxConfig `yaml:"sandbox,omitempty"`
}

// ReviewSandboxConfig is review.sandbox in config.yaml.
type ReviewSandboxConfig struct {
	Network string `yaml:"network,omitempty"`
}

// ConsultTimeoutOrDefault is ConsultTimeout, or DefaultReviewConsultTimeout
// when unset.
func (r ReviewConfig) ConsultTimeoutOrDefault() time.Duration {
	if r.ConsultTimeout > 0 {
		return r.ConsultTimeout
	}
	return DefaultReviewConsultTimeout
}

// FixTimeoutOrDefault is FixTimeout, or DefaultReviewFixTimeout when unset.
func (r ReviewConfig) FixTimeoutOrDefault() time.Duration {
	if r.FixTimeout > 0 {
		return r.FixTimeout
	}
	return DefaultReviewFixTimeout
}

// DefaultDesignDir is the directory design pages live in when design.dir is
// unset.
const DefaultDesignDir = "docs/designs"

// Artifact credential kinds for ArtifactsConfig.Auth.
const (
	ArtifactsAuthCFOAuth = "cf_oauth" // the cf CLI's OAuth login, R2 REST object API
	ArtifactsAuthR2Key   = "r2_key"   // a bucket-scoped key, R2 S3 API
)

// ArtifactsConfig names where artifact pages are published. Credentials are
// not here: they live on the host only, in ~/.aiman/artifacts-r2.json or the
// cf CLI's config.
type ArtifactsConfig struct {
	// Host is the site that serves artifacts, such as aiman.fyi.
	Host string `yaml:"host,omitempty"`
	// AccountID is the Cloudflare account holding the bucket.
	AccountID string `yaml:"account_id,omitempty"`
	// Bucket is the R2 bucket name.
	Bucket string `yaml:"bucket,omitempty"`
	// Owners are the emails that may view every artifact. The Worker reads
	// them; on a host they are informational.
	Owners []string `yaml:"owners,omitempty"`
	// Team is the Zero Trust team domain (<team>.cloudflareaccess.com, or
	// just <team>); aiman artifact setup reads it when --team is not given.
	Team string `yaml:"team,omitempty"`
	// IdentityProvider is the Access identity provider id (Google) for
	// aiman artifact setup when --idp is not given.
	IdentityProvider string `yaml:"identity_provider,omitempty"`
	// Auth is ArtifactsAuthCFOAuth or ArtifactsAuthR2Key. Unset picks r2_key
	// when the host has its R2 key file, else cf_oauth when it has the cf
	// CLI's config.
	Auth string `yaml:"auth,omitempty"`

	// ShareEmails and ShareDomains are the host's default share list: serve
	// copies them into each new artifact unless it is published private.
	// They are the operator's, changed through artifact.defaults_set.
	ShareEmails  []string `yaml:"share_emails,omitempty"`
	ShareDomains []string `yaml:"share_domains,omitempty"`
	// ShareDesignPages gives design pages (and review briefs) the default
	// share list too. Nil is on.
	ShareDesignPages *bool `yaml:"share_design_pages,omitempty"`
}

// DesignPagesShared reports whether design pages take the default share
// list; unset is on.
func (a ArtifactsConfig) DesignPagesShared() bool {
	return a.ShareDesignPages == nil || *a.ShareDesignPages
}

// MergeArtifactsSetup is what aiman artifact setup saves: setup's fields over
// old, keeping old's share defaults, which setup never sets.
func MergeArtifactsSetup(old, setup ArtifactsConfig) ArtifactsConfig {
	setup.ShareEmails = old.ShareEmails
	setup.ShareDomains = old.ShareDomains
	setup.ShareDesignPages = old.ShareDesignPages
	return setup
}

// Configured reports whether host, account and bucket are all set.
func (a ArtifactsConfig) Configured() bool {
	return strings.TrimSpace(a.Host) != "" && strings.TrimSpace(a.AccountID) != "" && strings.TrimSpace(a.Bucket) != ""
}

// DesignConfig names the docs repository design pages are published to.
type DesignConfig struct {
	// Repo is the owner/name of the docs repository, or a git URL or local
	// path. Empty keeps pages in the session's git directory.
	Repo string `yaml:"repo,omitempty"`
	// Dir is the directory in Repo holding the pages.
	Dir string `yaml:"dir,omitempty"`
	// Site is the base URL of the rendered site. Empty asks GitHub Pages.
	Site string `yaml:"site,omitempty"`
}

// DirOrDefault is Dir, or DefaultDesignDir when unset.
func (d DesignConfig) DirOrDefault() string {
	if dir := strings.Trim(strings.TrimSpace(d.Dir), "/"); dir != "" {
		return dir
	}
	return DefaultDesignDir
}

// ServeConfigOptions holds what the client knows about the host it pushes to.
type ServeConfigOptions struct {
	// JiraAuthOnHost leaves the Jira API token out: the host reads its own
	// from its Jira auth file.
	JiraAuthOnHost bool
}

// MarshalServeConfig serializes the settings a remote Agent API needs.
func (c *Config) MarshalServeConfig(host string) ([]byte, error) {
	return c.MarshalServeConfigWith(host, ServeConfigOptions{})
}

// MarshalServeConfigWith is MarshalServeConfig with opts applied. It never
// changes the receiver.
func (c *Config) MarshalServeConfigWith(host string, opts ServeConfigOptions) ([]byte, error) {
	if c == nil {
		return yaml.Marshal(ServeConfig{})
	}
	integrations := c.Integrations
	if opts.JiraAuthOnHost {
		integrations.Jira.APIToken = ""
	}
	return yaml.Marshal(ServeConfig{
		Integrations:  integrations,
		Git:           c.Git,
		Skills:        c.Skills,
		AgentDefaults: c.AgentDefaults,
		Agents:        c.Agents,
		Gateway:       c.Gateway,
		Usage:         c.Usage,
		Notifications: c.NotificationsFor(host),
		Verify:        c.Verify,
		Handover:      c.Handover,
		Overview:      c.Overview,
		Sessions:      c.Sessions,
		Design:        c.Design,
		Review:        c.Review,
		CI:            c.CI,
		Repos:         c.Repos,
		Coordinator:   c.Coordinator,
		Roles:         c.Roles,
		AWS:           c.serveAWSFor(host),
		Host:          c.Host,
		Resources:     c.Resources,
		Harness:       c.Harness,
		Feed:          c.Feed,
		Memory:        c.Memory,
		LocalModels:   c.LocalModelsFor(host),
	})
}

// serveAWSFor lists the synced delegations of host's remote, field by field so
// the laptop's source profile name stays on the laptop.
func (c *Config) serveAWSFor(host string) ServeAWSConfig {
	var out ServeAWSConfig
	for _, r := range c.Remotes {
		if r.Host != host {
			continue
		}
		for _, d := range r.AllDelegations() {
			if d == nil || !d.SyncCredentials {
				continue
			}
			out.Delegations = append(out.Delegations, ServeAWSDelegation{
				Profile:          d.Profile,
				AccountID:        d.AccountID,
				RoleName:         d.RoleName,
				Regions:          d.Regions,
				SessionPolicy:    d.SessionPolicy,
				SessionPolicyARN: d.SessionPolicyARN,
				DurationSeconds:  d.DurationSeconds,
				SSOStartURL:      d.SSOStartURL,
				SSORegion:        d.SSORegion,
				SSOAccountID:     d.SSOAccountID,
				SSORoleName:      d.SSORoleName,
				ConsoleRegion:    d.ConsoleRegion,
				ConsoleUser:      d.ConsoleUser,
			})
		}
		break
	}
	return out
}

// NotificationsFor returns notifications config merged with remote overrides.
func (c *Config) NotificationsFor(host string) NotificationsConfig {
	if c == nil {
		return NotificationsConfig{}
	}
	out := c.Notifications
	for _, r := range c.Remotes {
		if r.Host != host || r.Notifications == nil {
			continue
		}
		o := r.Notifications
		if o.Events != nil {
			out.Events = append([]string(nil), o.Events...)
		}
		if o.Phone != nil {
			out.Phone = o.Phone
		}
		if o.Webhook != "" {
			out.Webhook = o.Webhook
		}
		if o.SlackChannel != "" {
			out.SlackChannel = o.SlackChannel
		}
		if o.MinInterval != "" {
			out.MinInterval = o.MinInterval
		}
		break
	}
	return out
}

// UsageConfig is usage pricing and the optional context window, copied to the
// remote serve config. Prices are USD per million tokens.
// ContextWindowTokens is an explicit window for every model. Zero means the
// key was omitted and does not win over a confirmed table row.
// UsageBudgets holds token-budget defaults. DefaultTokens 0 means none.
type UsageBudgets struct {
	DefaultTokens int64 `yaml:"default_tokens,omitempty"`
}

type UsageConfig struct {
	Prices              map[string]ModelPrice `yaml:"prices,omitempty"`
	ContextWindowTokens int                   `yaml:"context_window_tokens,omitempty"`
	TestCommands        []string              `yaml:"test_commands,omitempty"`
	Budgets             UsageBudgets          `yaml:"budgets,omitempty"`
}

// ModelPrice is one model's token prices. Omitted numbers decode as zero.
type ModelPrice struct {
	Input        float64 `yaml:"input"`
	Output       float64 `yaml:"output"`
	CacheRead    float64 `yaml:"cache_read"`
	CacheWrite5m float64 `yaml:"cache_write_5m"`
	CacheWrite1h float64 `yaml:"cache_write_1h"`
}

// AWSDefaults sets what the AWS fields on the session summary screen start
// with, so a profile does not have to be retyped for every session.
type AWSDefaults struct {
	// DefaultProfile is the local ~/.aws profile new sessions use to mint
	// credentials. Empty means fall back to the delegation's source_profile.
	DefaultProfile string `yaml:"default_profile,omitempty"`
	// DefaultRegion is the region new sessions start with. Empty falls back to
	// the delegation's region.
	DefaultRegion string `yaml:"default_region,omitempty"`
	// IncludeProfiles is the local ~/.aws profile names aiman will use. nil
	// (omitted) means every local profile; an empty list means none.
	IncludeProfiles *[]string `yaml:"include_profiles,omitempty"`
	// Delegations is what serve reads back of the aws.delegations section the
	// laptop pushes (ServeConfig.AWS). A laptop's own delegations live under
	// remotes; this list is never pushed.
	Delegations []ServeAWSDelegation `yaml:"delegations,omitempty"`
	// PhoneMint is serve's kill switch for aws.credentials_put (nil is on).
	PhoneMint *bool `yaml:"phone_mint,omitempty"`
}

// AgentDefaults is the launch model and reasoning effort for one agent binary
// (keyed by command: claude, grok, agy, codex, …).
type AgentDefaults struct {
	Model  string `yaml:"model,omitempty"`
	Effort string `yaml:"effort,omitempty"`
}

// ResolveAWSSessionDefaults returns the profile and region a new session on
// this remote should be pre-filled with.
//
// Precedence, most specific first: the remote's own aws_default_profile /
// aws_default_region, then the global aws: block, then the delegation's own
// source_profile / region. The user can still override either on the summary
// screen; this only decides what that screen starts with.
func (c *Config) ResolveAWSSessionDefaults(remote Remote, delegation *AWSDelegation) (profile, region string) {
	if delegation != nil {
		profile, region = delegation.SourceProfile, delegation.Region
	}
	if c != nil {
		if v := strings.TrimSpace(c.AWS.DefaultProfile); v != "" {
			profile = v
		}
		if v := strings.TrimSpace(c.AWS.DefaultRegion); v != "" {
			region = v
		}
	}
	if v := strings.TrimSpace(remote.AWSDefaultProfile); v != "" {
		profile = v
	}
	if v := strings.TrimSpace(remote.AWSDefaultRegion); v != "" {
		region = v
	}
	return profile, region
}

// SyncConfig tunes what mutagen mirrors between the remote worktree and the
// local copy. The defaults exclude dependency and build directories, which
// dominate transfer time on a slow link without being worth mirroring.
type SyncConfig struct {
	// Ignore adds patterns on top of the built-in set. An entry prefixed with
	// "!" removes the matching built-in instead, e.g. "!dist" to mirror a
	// project that genuinely tracks its dist directory.
	Ignore []string `yaml:"ignore,omitempty"`
	// UseDefaultIgnores mirrors everything when explicitly false. Unset means
	// the built-in ignore set applies.
	UseDefaultIgnores *bool `yaml:"use_default_ignores,omitempty"`
}

// SyncIgnoresEnabled reports whether the built-in ignore set should apply.
func (c *Config) SyncIgnoresEnabled() bool {
	if c == nil || c.Sync.UseDefaultIgnores == nil {
		return true
	}
	return *c.Sync.UseDefaultIgnores
}

// SyncIgnorePatterns returns the user's additional ignore patterns.
func (c *Config) SyncIgnorePatterns() []string {
	if c == nil {
		return nil
	}
	return c.Sync.Ignore
}

// AIConfig controls the local SLM intelligence features powered by Ollama.
type AIConfig struct {
	// Enabled turns on AI-powered features. When false, all intelligence calls
	// return ErrIntelligenceUnavailable without contacting Ollama.
	Enabled bool `yaml:"enabled"`
	// OllamaHost is the base URL of the Ollama server. Defaults to http://localhost:11434.
	OllamaHost string `yaml:"ollama_host,omitempty"`
	// Model is the Ollama model name to use. Defaults to qwen3:4b.
	Model string `yaml:"model,omitempty"`
	// ClassifyModel is the model used for session activity classification.
	// Defaults to Model. Smaller models were measured and rejected: against
	// panes captured from real sessions, qwen3:4b scored 3/3 at ~600 ms while
	// qwen3:1.7b managed 1/3 at ~210 ms. Set this only if a faster model proves
	// itself on your own sessions.
	ClassifyModel string `yaml:"classify_model,omitempty"`
}

type SkillsConfig struct {
	Repo string `yaml:"repo"`
	Path string `yaml:"path,omitempty"`
}

type Integrations struct {
	Jira JiraConfig `yaml:"jira"`
}

type GitConfig struct {
	// IncludePersonal, when nil, means true (include your GitHub account repos).
	// Omitted keys in YAML must not disable personal repos; use explicit false to opt out.
	IncludePersonal *bool    `yaml:"include_personal,omitempty"`
	IncludeOrgs     []string `yaml:"include_orgs,omitempty"`
	IncludePatterns []string `yaml:"include_patterns,omitempty"`
	ExcludePatterns []string `yaml:"exclude_patterns,omitempty"`
	// Root is the parent of main clones and `<repo>@<branch>` worktrees on this
	// host. serve uses it when remotes[] is empty (the Agent API config has no
	// remotes). Empty means infer: $HOME/repos if that directory exists, else $HOME.
	Root string `yaml:"root,omitempty"`
	// PartialCloneOver is the repository size over which a new main clone is a
	// partial clone (git clone --filter=blob:none): full history, file contents
	// fetched when read. A size such as 200M or 1G; off never; empty is
	// DefaultPartialCloneOver.
	PartialCloneOver string `yaml:"partial_clone_over,omitempty"`
}

// DefaultPartialCloneOver is git.partial_clone_over when it is unset.
const DefaultPartialCloneOver = "200M"

// PartialCloneThreshold is git.partial_clone_over in bytes; 0 means never. An
// unreadable value keeps the default and returns an error to log.
func (g *GitConfig) PartialCloneThreshold() (int64, error) {
	raw := ""
	if g != nil {
		raw = strings.TrimSpace(g.PartialCloneOver)
	}
	switch strings.ToLower(raw) {
	case "":
		raw = DefaultPartialCloneOver
	case "off", "never", "0", "false", "none":
		return 0, nil
	}
	n, err := cgroup.ParseSize(raw)
	if err == nil && n == cgroup.Infinity {
		return 0, nil
	}
	if err != nil || n <= 0 {
		def, _ := cgroup.ParseSize(DefaultPartialCloneOver)
		if err == nil {
			err = fmt.Errorf("not a positive size")
		}
		return def, fmt.Errorf("git.partial_clone_over %q: %v; using %s", raw, err, DefaultPartialCloneOver)
	}
	return n, nil
}

// PersonalReposEnabled returns whether repos under the authenticated GitHub user should be listed.
func PersonalReposEnabled(g *GitConfig) bool {
	if g == nil || g.IncludePersonal == nil {
		return true
	}
	return *g.IncludePersonal
}

type FeatureFlags struct {
	InputPromptDetection bool `yaml:"input_prompt_detection,omitempty"`
	// AutoUpdateRemotes keeps each remote's agent API on the client's release.
	// A pointer so an absent key means enabled: almost every runtime fix lives
	// in serve rather than the TUI, and a remote silently left behind loses them
	// while looking healthy.
	AutoUpdateRemotes *bool `yaml:"auto_update_remotes,omitempty"`
}

// GatewayConfig is the phone-gateway settings stored on the host that runs
// aiman-gateway (typically the remote).
type GatewayConfig struct {
	// AllowLogins is the Tailscale login names WhoIs must match on the
	// tailnet path. Empty means any identity WhoIs returns is accepted.
	AllowLogins []string `yaml:"allow_logins,omitempty"`
	// Funnel is whether `--funnel` is allowed. A pointer so an absent key
	// means permitted; set false to refuse public Funnel even when the flag
	// is passed. Funnel still has to be turned on with `--funnel`.
	Funnel *bool `yaml:"funnel,omitempty"`
	// ConsoleLogins is the Tailscale logins allowed to open a harness share
	// link through the gateway's console. Empty turns the shared console off.
	ConsoleLogins []string `yaml:"console_logins,omitempty"`
}

// GatewayFunnelPermitted reports whether the gateway may listen with Funnel.
// Defaults to on; `--funnel` is still required to actually expose the port.
func (c *Config) GatewayFunnelPermitted() bool {
	if c == nil || c.Gateway.Funnel == nil {
		return true
	}
	return *c.Gateway.Funnel
}

// AutoUpdateRemotes reports whether the client should update remotes that are
// running an older release than itself. Defaults to on.
func (c *Config) AutoUpdateRemotes() bool {
	if c == nil || c.Features.AutoUpdateRemotes == nil {
		return true
	}
	return *c.Features.AutoUpdateRemotes
}

type JiraConfig struct {
	URL              string `yaml:"url"`
	Email            string `yaml:"email"`
	APIToken         string `yaml:"api_token,omitempty"`
	TransitionStatus string `yaml:"transition_status,omitempty"` // Status to move issue to when starting (e.g. "In Development")
	// IssueStatuses limits the issue picker to issues in these statuses. Empty falls back
	// to jira.DefaultIssueStatuses.
	IssueStatuses []string `yaml:"issue_statuses,omitempty"`
	// AcceptanceCriteriaField is the custom field id holding acceptance
	// criteria. Empty means they come from the description.
	AcceptanceCriteriaField string `yaml:"acceptance_criteria_field,omitempty"`
}

type Remote struct {
	Name string `yaml:"name"`
	Host string `yaml:"host"`
	User string `yaml:"user"`
	Root string `yaml:"root"`
	// AWSDelegation describes a named profile (assume-role) to merge into ~/.aws/config on this remote.
	// No secrets are stored here; source_profile must already exist on the server.
	AWSDelegation *AWSDelegation `yaml:"aws_delegation,omitempty"`
	// AWSDelegations allows multiple delegation profiles per remote (e.g. default + prod).
	// When both AWSDelegation and AWSDelegations are set, all entries are used.
	AWSDelegations []*AWSDelegation `yaml:"aws_delegations,omitempty"`
	// AWSDefaultProfile overrides the global aws.default_profile for sessions
	// created on this remote. Empty means inherit.
	AWSDefaultProfile string `yaml:"aws_default_profile,omitempty"`
	// AWSDefaultRegion overrides the global aws.default_region for this remote.
	AWSDefaultRegion string `yaml:"aws_default_region,omitempty"`
	// Notifications configures push/webhook/Slack delivery.
	Notifications *NotificationsConfig `yaml:"notifications,omitempty"`
	// LocalModels lists local OpenAI-compatible endpoints serve writes into
	// the agents' config on this remote.
	LocalModels []LocalModel `yaml:"local_models,omitempty"`
}

// AWSDelegation is stored in aiman config; role_arn on the remote is derived from
// account_id + role_name. account_id is resolved via local `aws sts get-caller-identity`
// for source_profile when saving; Profile defaults to "default" in the TUI.
//
//	[default]
//	role_arn = arn:aws:iam::ACCOUNT:role/RoleName   (generated)
//	source_profile = their-long-lived-profile
//	region = us-east-1                              (optional)
type AWSDelegation struct {
	Profile         string `yaml:"profile,omitempty"`          // defaults to "default" in UI
	AccountID       string `yaml:"account_id,omitempty"`       // from local AWS CLI
	RoleName        string `yaml:"role_name,omitempty"`        // empty → TemporaryDelegatedRole in generated ARN
	SourceProfile   string `yaml:"source_profile,omitempty"`   // local profile used for account lookup; must exist on remote
	SyncCredentials bool   `yaml:"sync_credentials,omitempty"` // whether to push temporary session tokens to the remote
	// ManagedRole, when true, tells aiman to automatically create the IAM role
	// (account_id + role_name) if it does not already exist, with a trust policy
	// that allows the source_profile identity to assume it. The role is given a
	// passthrough policy (Allow *:* on *) so effective permissions equal the
	// intersection with the source_profile user's own permissions.
	// TODO: add fine-grained permission configuration once the core flow is proven.
	ManagedRole bool `yaml:"managed_role,omitempty"`
	// Optional restrictions applied when SyncCredentials is true.
	Region        string   `yaml:"region,omitempty"`         // written into the remote profile as "region = <value>"
	Regions       []string `yaml:"regions,omitempty"`        // restrict credentials via aws:RequestedRegion condition policy; default ["us-east-2"] in UI
	SessionPolicy string   `yaml:"session_policy,omitempty"` // inline JSON IAM policy passed to sts assume-role --policy
	// SessionPolicyARN, when set, is passed as the only --policy-arns on every AssumeRole mint.
	SessionPolicyARN string `yaml:"session_policy_arn,omitempty"`
	DurationSeconds  int    `yaml:"duration_seconds,omitempty"` // credential lifetime 900–43200; 0 = DefaultDurationSeconds (43200)
	// Identity Center facts serve uses for the phone's device-flow sign-in.
	SSOStartURL  string `yaml:"sso_start_url,omitempty"`
	SSORegion    string `yaml:"sso_region,omitempty"`
	SSOAccountID string `yaml:"sso_account_id,omitempty"`
	// SSORoleName names the delegated permission set, never the operator's
	// own portal role.
	SSORoleName string `yaml:"sso_role_name,omitempty"`
	// ConsoleRegion is the region aws login --remote signs in to.
	ConsoleRegion string `yaml:"console_region,omitempty"`
	// ConsoleUser names the IAM user console sign-in accepts; empty means
	// aiman-signin.
	ConsoleUser string `yaml:"console_user,omitempty"`
}

// AllDelegations returns all AWSDelegation entries for the remote, combining
// both the singular AWSDelegation field and the AWSDelegations slice.
// Entries with SyncCredentials=false are included; callers filter as needed.
func (r Remote) AllDelegations() []*AWSDelegation {
	var out []*AWSDelegation
	if r.AWSDelegation != nil {
		out = append(out, r.AWSDelegation)
	}
	out = append(out, r.AWSDelegations...)
	return out
}

// UpsertAWSDelegation adds d to the named remote's aws_delegations, or updates
// the entry (singular or listed) whose Profile equals d.Profile. The remote name
// is matched ignoring case. An unknown remote or an empty d.Profile is an error
// and changes nothing. An update writes only the four SSO facts: the entry's
// source_profile, regions, role, account and sync setting are what the laptop's
// own renewal uses, so they stay as the operator wrote them.
func (c *Config) UpsertAWSDelegation(remote string, d AWSDelegation) error {
	if strings.TrimSpace(d.Profile) == "" {
		return errors.New("aws delegation needs a profile name")
	}
	var r *Remote
	names := make([]string, 0, len(c.Remotes))
	for i := range c.Remotes {
		names = append(names, c.Remotes[i].Name)
		if r == nil && strings.EqualFold(c.Remotes[i].Name, remote) {
			r = &c.Remotes[i]
		}
	}
	if r == nil {
		return fmt.Errorf("no remote %s in the config; remotes: %s", remote, strings.Join(names, ", "))
	}
	for _, existing := range r.AllDelegations() {
		if existing == nil || existing.Profile != d.Profile {
			continue
		}
		existing.SSOStartURL = d.SSOStartURL
		existing.SSORegion = d.SSORegion
		existing.SSOAccountID = d.SSOAccountID
		existing.SSORoleName = d.SSORoleName
		return nil
	}
	entry := d
	entry.Regions = append([]string(nil), d.Regions...)
	r.AWSDelegations = append(r.AWSDelegations, &entry)
	return nil
}

// UniqueRemotes returns remotes with duplicate SSH targets (same host, user, root) removed.
// The first entry in the config order is kept. Prevents scanning the same machine twice,
// which duplicated sessions and mutagen handling.
func UniqueRemotes(remotes []Remote) []Remote {
	if len(remotes) <= 1 {
		return remotes
	}
	seen := make(map[string]bool, len(remotes))
	out := make([]Remote, 0, len(remotes))
	for _, r := range remotes {
		key := strings.TrimSpace(r.Host) + "\x00" + strings.TrimSpace(r.User) + "\x00" + strings.TrimSpace(r.Root)
		if r.Host == "" {
			continue
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, r)
	}
	return out
}

// GetConfigPath returns the path to the configuration file.
func GetConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}
	return filepath.Join(home, DirName, ConfigName), nil
}

// Load loads the configuration from the config file.
func Load() (*Config, error) {
	path, err := GetConfigPath()
	if err != nil {
		return nil, err
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("config file not found at %s. Please run 'aiman init' (to be implemented)", path)
		}
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}

	// Save writes 0600, but nothing kept it that way: a manual edit, a restore
	// from backup, or an older release could leave a plaintext API token in a
	// world-readable file. Repair it on every load and tell the caller, so the
	// exposure is both fixed and reported rather than silently carried forward.
	tightened, permErr := SecureConfigFile(path)
	cfg.PermissionsTightened = tightened
	cfg.PermissionsError = permErr
	cfg.Warnings = append(ignoredKeyWarnings(data), cfg.Memory.MemoryWarnings()...)

	return &cfg, nil
}

// ignoredKeyWarnings decodes the raw file a second time to find keys that
// still parse but no longer do anything. A shadow decode sees what the user
// wrote even after the field leaves Config. It never fails Load: the main
// decode already accepted the file.
func ignoredKeyWarnings(data []byte) []string {
	var shadow struct {
		Remotes []struct {
			Name           string `yaml:"name"`
			Host           string `yaml:"host"`
			SessionBackend string `yaml:"session_backend"`
		} `yaml:"remotes"`
	}
	if err := yaml.Unmarshal(data, &shadow); err != nil {
		return nil
	}
	var warnings []string
	for _, r := range shadow.Remotes {
		if r.SessionBackend == "" {
			continue
		}
		name := r.Name
		if name == "" {
			name = r.Host
		}
		warnings = append(warnings, fmt.Sprintf(
			"remotes[%s].session_backend is ignored: every session runs in the built-in pty terminal; remove the key", name))
	}
	return warnings
}

// configFileMode is the only permission set appropriate for a file holding a
// plaintext API token: readable and writable by its owner alone.
const configFileMode os.FileMode = 0600

// SecureConfigFile removes group and other access from the config file. It
// reports whether it had to change anything, so a caller can surface the fact
// that the token had been exposed. A missing file is not an error.
func SecureConfigFile(path string) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}

	// Compare only the permission bits; setuid and friends are not our concern.
	current := info.Mode().Perm()
	if current&0077 == 0 {
		return false, nil
	}
	if err := os.Chmod(path, configFileMode); err != nil {
		return false, fmt.Errorf("config file %s is mode %#o and could not be tightened to %#o: %w", path, current, configFileMode, err)
	}
	return true, nil
}

// Save saves the configuration to the config file.
func (c *Config) Save() error {
	path, err := GetConfigPath()
	if err != nil {
		return err
	}

	data, err := yaml.Marshal(c)
	if err != nil {
		return fmt.Errorf("failed to marshal config: %w", err)
	}

	// The directory holding config.yaml may not exist yet (first run, or a
	// caller that saves before EnsureDir has ever been called) — create it
	// rather than silently failing the write. 0700: this directory also
	// holds the session database and SSH control sockets.
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	if err := os.WriteFile(path, data, 0600); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}

	return nil
}

// GetDir returns ~/.aiman.
func GetDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}
	return filepath.Join(home, DirName), nil
}

// GetDBPath returns the path to the database file.
func GetDBPath() (string, error) {
	dir, err := GetDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, DBName), nil
}

func GetServeLogPath() (string, error) {
	dir, err := GetDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "serve.log"), nil
}

// GetDebugLogPath is the default file for `aiman --debug`.
func GetDebugLogPath() (string, error) {
	dir, err := GetDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, DebugLogName), nil
}

// GetLogPath returns the path of the log file the TUI redirects to, so
// background goroutines never write onto the rendered frame.
func GetLogPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}
	return filepath.Join(home, DirName, LogName), nil
}

// EnsureDir ensures that the configuration directory exists.
func EnsureDir() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to get home directory: %w", err)
	}
	dir := filepath.Join(home, DirName)
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		// 0700: this directory holds config.yaml with a plaintext API token,
		// the session database, and the SSH control sockets.
		if err := os.MkdirAll(dir, 0700); err != nil {
			return fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
	}
	return nil
}
