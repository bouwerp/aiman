package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bouwerp/aiman/internal/awscli"
	"github.com/bouwerp/aiman/internal/awsconsole"
	"github.com/bouwerp/aiman/internal/awslogin"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
)

const (
	// AWSLoginStartTimeout bounds one aws.login_start: client registration and
	// device authorization, each limited to 30s by the engine.
	AWSLoginStartTimeout = 60 * time.Second
	// AWSStatusTimeout bounds aws.status {check:true}, which runs the host aws
	// CLI once per delegated profile.
	AWSStatusTimeout = 60 * time.Second

	awsCheckPerProfile = 10 * time.Second
	awsCheckCacheTTL   = 60 * time.Second

	awsLoginWatchEvery = 2 * time.Second
	// awsLoginWatchLimit outlasts the engine's 10-minute polling limit plus the
	// mint and write that follow an approval.
	awsLoginWatchLimit = 15 * time.Minute
)

// aws.status row states.
const (
	awsStatusValid     = "valid"
	awsStatusExpired   = "expired"
	awsStatusNotPushed = "not_pushed"
	awsStatusUnmanaged = "unmanaged"
)

// AWSLogin is the device-flow engine serve's aws.* handlers drive.
// *awslogin.Manager implements it.
type AWSLogin interface {
	Start(ctx context.Context, d awslogin.Delegation) (awslogin.Login, error)
	Status(id string) (awslogin.Login, bool)
}

// AWSConsole is the console sign-in engine (internal/awsconsole) serve's aws.*
// handlers drive. *awsconsole.Manager implements it.
type AWSConsole interface {
	Start(ctx context.Context, d awsconsole.Delegation) (awsconsole.Login, error)
	SubmitCode(id, code string) (awsconsole.Login, error)
	Status(id string) (awsconsole.Login, bool)
	Logout(ctx context.Context, profile string) error
	Sessions() []awsconsole.Session
	// EndSession ends the profile's console session, as a phone put does.
	EndSession(profile, reason string)
}

// Sign-in methods.
const (
	awsMethodSSO     = "sso"
	awsMethodConsole = "console"
)

// awsState is what SetAWS wires. A nil state means the methods answer unavailable.
type awsState struct {
	delegations     []config.ServeAWSDelegation
	credentialsPath string
	login           AWSLogin
	console         AWSConsole
	users           *consoleUserCache
	cli             func() awscli.Info
	phoneMint       bool
	verifier        AWSCredentialVerifier
	writer          AWSCredentialsWriter
	phone           ownerRecords
	// sso records the section expiry each finished SSO login left.
	sso        ownerRecords
	grants     grantsStore
	watchEvery time.Duration

	// watching holds the login ids with a finish watcher, so a start that gets
	// a pending login back records nothing new.
	watchMu  sync.Mutex
	watching map[string]struct{}

	// stop ends every watcher without a finished row; watchers counts the
	// running ones so CloseAWSLogin can wait for them. stopped guards Add
	// against a close that has already begun, under watchMu.
	stop     chan struct{}
	stopOnce sync.Once
	stopped  bool
	watchers sync.WaitGroup

	// checking admits one get-caller-identity pass at a time; a call that loses
	// answers from the cache instead of waiting for the CLI.
	checking atomic.Bool
	checkMu  sync.Mutex
	checks   map[string]awsCheckResult
}

// awsCheckResult is one cached get-caller-identity outcome. modTime ties it to
// the file it judged, so a new write makes it stale at once.
type awsCheckResult struct {
	status  string
	at      time.Time
	modTime time.Time
}

// awsProfileStatus is one aws.status row. It holds no credential value.
type awsProfileStatus struct {
	Profile      string `json:"profile"`
	Status       string `json:"status"`
	ExpiresAt    string `json:"expires_at,omitempty"`
	ExpiryApprox bool   `json:"expiry_approx,omitempty"`
	SSOReady     bool   `json:"sso_ready"`
	// ConsoleReady is true when the delegation has an account id and the host's
	// AWS CLI can sign in with console credentials.
	ConsoleReady         bool   `json:"console_ready"`
	ConsoleSessionEndsAt string `json:"console_session_ends_at,omitempty"`
	// ConsoleUser is the sign-in IAM user's state (missing, partial, ready or
	// unknown), set only under check: true on a delegation with an account id.
	ConsoleUser string `json:"console_user,omitempty"`
	// Owner is who wrote the profile's credentials last: laptop, console,
	// phone or unknown.
	Owner string `json:"owner"`
	// MintReady is true when a phone may mint for the profile.
	MintReady bool `json:"mint_ready"`
	// GrantsCount and GrantsVersion are the last aws.grants_changed; nil before one.
	GrantsCount   *int    `json:"grants_count,omitempty"`
	GrantsVersion *string `json:"grants_version,omitempty"`
	// modTime is set only on a delegated profile with a section on the host, the
	// rows a check may judge.
	modTime time.Time
}

// awsLoginView is the wire form of a login. Only aws.login_start fills the user
// code and approval URL.
type awsLoginView struct {
	LoginID                 string `json:"login_id"`
	Profile                 string `json:"profile"`
	Method                  string `json:"method,omitempty"`
	State                   string `json:"state"`
	Failure                 string `json:"failure,omitempty"`
	ExpiresAt               string `json:"expires_at,omitempty"`
	UserCode                string `json:"user_code,omitempty"`
	VerificationURIComplete string `json:"verification_uri_complete,omitempty"`
	VerificationURI         string `json:"verification_uri,omitempty"`
	ExpiresIn               int    `json:"expires_in,omitempty"`
}

// SetAWS wires the aws.* methods: cfg is serve's delegated list,
// credentialsPath the host credentials file, login the device-flow engine.
// Without it the methods answer unavailable.
func (s *Server) SetAWS(cfg config.ServeAWSConfig, credentialsPath string, login AWSLogin) {
	s.aws = &awsState{
		delegations:     cfg.Delegations,
		credentialsPath: credentialsPath,
		phoneMint:       cfg.PhoneMintOn(),
		phone:           ownerRecords{path: credentialsPath + ".aiman-phone.json"},
		sso:             ownerRecords{path: credentialsPath + ".aiman-sso.json"},
		grants:          grantsStore{path: credentialsPath + ".aiman-grants.json"},
		login:           login,
		watchEvery:      awsLoginWatchEvery,
		watching:        map[string]struct{}{},
		stop:            make(chan struct{}),
		checks:          map[string]awsCheckResult{},
	}
}

// SetAWSConsole wires the console sign-in engine and the host AWS CLI's state.
// Call it after SetAWS; without SetAWS it does nothing.
func (s *Server) SetAWSConsole(c AWSConsole, cli func() awscli.Info) {
	if s.aws == nil {
		return
	}
	s.aws.console = c
	s.aws.cli = cli
}

// RecordAWSConsoleEvent writes the engine's mint and end events to the ledger.
// The rows hold the profile and a time or reason, never a code, URL or ARN.
func (s *Server) RecordAWSConsoleEvent(e awsconsole.Event) {
	switch e.Kind {
	case awsconsole.EventMinted:
		if s.aws != nil {
			s.aws.users.forget(e.Profile)
		}
		s.appendEvent(context.Background(), domain.AWSLoginLedger, domain.EventActorUser, domain.EventAWSConsoleMinted, map[string]any{
			"profile":    e.Profile,
			"expires_at": e.ExpiresAt.UTC().Format(time.RFC3339),
		})
	case awsconsole.EventEnded:
		s.appendEvent(context.Background(), domain.AWSLoginLedger, domain.EventActorUser, domain.EventAWSConsoleEnded, map[string]any{
			"profile": e.Profile,
			"reason":  e.Reason,
		})
	}
}

// dispatchAWS routes the phone's AWS sign-in methods.
func (s *Server) dispatchAWS(ctx context.Context, req Request) Response {
	switch req.Method {
	case "aws.status":
		return s.handleAWSStatus(ctx, req)
	case "aws.login_start":
		return s.handleAWSLoginStart(ctx, req)
	case "aws.log":
		return s.handleAWSLog(ctx, req)
	case "aws.login_code":
		return s.handleAWSLoginCode(ctx, req)
	case "aws.logout":
		return s.handleAWSLogout(ctx, req)
	case "aws.console_refresh":
		return s.handleAWSConsoleRefresh(ctx, req)
	case "aws.setup_script":
		return s.handleAWSSetupScript(ctx, req)
	case "aws.mint_spec":
		return s.handleAWSMintSpec(req)
	case "aws.credentials_put":
		return s.handleAWSCredentialsPut(ctx, req)
	case "aws.session_policy_spec":
		return s.handleAWSSessionPolicySpec(req)
	case "aws.grants_changed":
		return s.handleAWSGrantsChanged(ctx, req)
	default:
		return s.handleAWSLoginStatus(req)
	}
}

func awsUnavailable(req Request) Response {
	return errResp(req.ID, CodeUnavailable, "aws: no delegations on this host")
}

func (s *Server) handleAWSStatus(ctx context.Context, req Request) Response {
	a := s.aws
	if a == nil {
		return awsUnavailable(req)
	}
	var p struct {
		Check bool `json:"check"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, CodeInvalidParams, "invalid params")
		}
	}
	rows, err := a.statusRows(time.Now())
	if err != nil {
		log.Printf("aws.status: %v", err)
		return errResp(req.ID, CodeUnavailable, "aws credentials file unavailable")
	}
	a.overlayMint(rows)
	a.overlayGrants(rows)
	if p.Check {
		s.applyAWSChecks(ctx, rows)
		a.applyConsoleUsers(ctx, rows)
	}
	result := map[string]any{"type": "aws_status", "profiles": rows}
	if a.cli != nil {
		info := a.cli()
		a.overlayConsole(rows, info)
		result["cli"] = map[string]any{"version": info.Version, "path": info.Path, "state": info.State}
	}
	return Response{ID: req.ID, Result: result}
}

// overlayConsole fills each delegated row's console fields.
func (a *awsState) overlayConsole(rows []awsProfileStatus, info awscli.Info) {
	ends := map[string]time.Time{}
	if a.console != nil {
		for _, sess := range a.console.Sessions() {
			ends[sess.Profile] = sess.EndsAt
		}
	}
	for i := range rows {
		d, ok := a.delegation(rows[i].Profile)
		if !ok {
			continue
		}
		rows[i].ConsoleReady = a.console != nil && d.AccountID != "" && info.State == awscli.StateOK
		if at, ok := ends[rows[i].Profile]; ok {
			rows[i].ConsoleSessionEndsAt = at.UTC().Format(time.RFC3339)
		}
	}
}

func (s *Server) handleAWSLoginStart(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "only the operator may start an AWS sign-in")
	}
	a := s.aws
	if a == nil {
		return awsUnavailable(req)
	}
	var p struct {
		Profile  string `json:"profile"`
		Method   string `json:"method"`
		TakeOver bool   `json:"take_over"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return errResp(req.ID, CodeInvalidParams, "invalid params")
	}
	d, ok := a.delegation(p.Profile)
	if !ok {
		return errResp(req.ID, CodeInvalidParams, "profile is not delegated on this host")
	}
	switch p.Method {
	case "", awsMethodSSO:
		return s.startAWSSSO(ctx, req, d)
	case awsMethodConsole:
		return s.startAWSConsole(ctx, req, d, p.TakeOver)
	default:
		return errResp(req.ID, CodeInvalidParams, "method must be sso or console")
	}
}

func (s *Server) startAWSSSO(ctx context.Context, req Request, d config.ServeAWSDelegation) Response {
	a := s.aws
	if a.consoleOwns(d.Profile) {
		return errResp(req.ID, CodeInvalidParams, "profile has a console session; sign out of it before an SSO sign-in")
	}
	if !awsSSOReady(d) {
		return errResp(req.ID, CodeAWSNoSSO, "profile has no Identity Center settings")
	}
	startCtx, cancel := context.WithTimeout(ctx, AWSLoginStartTimeout)
	defer cancel()
	login, err := a.login.Start(startCtx, awslogin.Delegation{
		Profile:   d.Profile,
		StartURL:  d.SSOStartURL,
		SSORegion: d.SSORegion,
		AccountID: d.SSOAccountID,
		RoleName:  d.SSORoleName,
	})
	switch {
	case errors.Is(err, awslogin.ErrRateLimited):
		return errResp(req.ID, CodeAWSRateLimited, "too many AWS sign-ins; try again in a few minutes")
	case errors.Is(err, awslogin.ErrNoSSO):
		return errResp(req.ID, CodeAWSNoSSO, "profile has no Identity Center settings")
	case err != nil:
		log.Printf("aws.login_start %s: %v", d.Profile, err)
		return errResp(req.ID, CodeUnavailable, "AWS sign-in could not start; see the serve log")
	}
	s.recordAWSLoginStart(login.ID, login.Profile, awsMethodSSO, login.State, func(id string) (string, string, string, bool) {
		l, ok := a.login.Status(id)
		return l.Profile, l.State, l.Failure, ok
	})
	view := awsLoginStatusView(login)
	view.UserCode = login.UserCode
	view.VerificationURIComplete = login.VerificationURIComplete
	view.ExpiresIn = login.ExpiresIn
	return Response{ID: req.ID, Result: map[string]any{"type": "aws_login", "login": view}}
}

func (s *Server) startAWSConsole(ctx context.Context, req Request, d config.ServeAWSDelegation, takeOver bool) Response {
	a := s.aws
	if d.AccountID == "" {
		return errResp(req.ID, CodeAWSNoConsole, "profile has no account_id for a console sign-in")
	}
	if a.console == nil {
		return errResp(req.ID, CodeUnavailable, "aws: console sign-in is not available on this host")
	}
	if a.cli == nil || a.cli().State != awscli.StateOK {
		return errResp(req.ID, CodeAWSCLIOld, "the host's AWS CLI is missing, installing or older than "+awscli.MinVersion)
	}
	if !takeOver && a.ownerOf(d.Profile) == ownerPhone {
		return errResp(req.ID, CodeAWSProfileOwned, "profile holds credentials the phone put; pass take_over to sign in with the console")
	}
	startCtx, cancel := context.WithTimeout(ctx, AWSLoginStartTimeout)
	defer cancel()
	login, err := a.console.Start(startCtx, awsconsole.Delegation{
		Profile:          d.Profile,
		AccountID:        d.AccountID,
		RoleName:         d.RoleName,
		Regions:          d.Regions,
		SessionPolicy:    d.SessionPolicy,
		SessionPolicyARN: d.SessionPolicyARN,
		ConsoleRegion:    d.ConsoleRegion,
		ConsoleUser:      d.ConsoleUser,
	})
	switch {
	case errors.Is(err, awsconsole.ErrNoConsole):
		return errResp(req.ID, CodeAWSNoConsole, "profile has no account_id for a console sign-in")
	case err != nil:
		log.Printf("aws.login_start %s (console): %v", d.Profile, err)
		return errResp(req.ID, CodeUnavailable, "AWS sign-in could not start; see the serve log")
	}
	a.phone.forget(d.Profile)
	s.recordAWSLoginStart(login.ID, login.Profile, awsMethodConsole, login.State, func(id string) (string, string, string, bool) {
		l, ok := a.console.Status(id)
		return l.Profile, l.State, l.Failure, ok
	})
	view := awsConsoleView(login)
	view.VerificationURI = login.VerificationURI
	return Response{ID: req.ID, Result: map[string]any{"type": "aws_login", "login": view}}
}

// handleAWSLoginCode hands the operator's sign-in code to the console engine.
// It never logs or records params, and the answer never holds the code.
func (s *Server) handleAWSLoginCode(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "only the operator may submit an AWS sign-in code")
	}
	a := s.aws
	if a == nil {
		return awsUnavailable(req)
	}
	var p struct {
		LoginID string `json:"login_id"`
		Code    string `json:"code"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return errResp(req.ID, CodeInvalidParams, "invalid params")
	}
	if p.LoginID == "" || p.Code == "" {
		return errResp(req.ID, CodeInvalidParams, "login_id and code are required")
	}
	if a.console == nil {
		return errResp(req.ID, CodeUnavailable, "aws: console sign-in is not available on this host")
	}
	login, err := a.console.SubmitCode(p.LoginID, p.Code)
	switch {
	case errors.Is(err, awsconsole.ErrNotFound):
		return errResp(req.ID, CodeNotFound, "login not found")
	case errors.Is(err, awsconsole.ErrNotAwaitingCode):
		return errResp(req.ID, CodeInvalidParams, "login is not waiting for a code")
	case errors.Is(err, awsconsole.ErrBadCode):
		return errResp(req.ID, CodeInvalidParams, "code must be one line")
	case err != nil:
		log.Printf("aws.login_code: submit failed")
		return errResp(req.ID, CodeUnavailable, "AWS sign-in code could not be submitted; see the serve log")
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "aws_login", "login": awsConsoleView(login)}}
}

// AWSConsoleRefresher is the optional part of the console engine that mints
// again now; *awsconsole.Manager implements it.
type AWSConsoleRefresher interface {
	Refresh(ctx context.Context, profile string) (time.Time, error)
}

// handleAWSConsoleRefresh mints a console session's credentials again now.
func (s *Server) handleAWSConsoleRefresh(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "only the operator may refresh AWS credentials")
	}
	a := s.aws
	if a == nil {
		return awsUnavailable(req)
	}
	var p struct {
		Profile string `json:"profile"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return errResp(req.ID, CodeInvalidParams, "invalid params")
	}
	if _, ok := a.delegation(p.Profile); !ok {
		return errResp(req.ID, CodeInvalidParams, "profile is not delegated on this host")
	}
	r, ok := a.console.(AWSConsoleRefresher)
	if a.console == nil || !ok {
		return errResp(req.ID, CodeUnavailable, "aws: console refresh is not available on this host")
	}
	live := false
	for _, ss := range a.console.Sessions() {
		if ss.Profile == p.Profile {
			live = true
		}
	}
	if !live {
		return errResp(req.ID, CodeInvalidParams, "profile has no live console session")
	}
	at, err := r.Refresh(ctx, p.Profile)
	switch {
	case errors.Is(err, awsconsole.ErrNoSession):
		return errResp(req.ID, CodeInvalidParams, "profile has no live console session")
	case err != nil:
		log.Printf("aws.console_refresh %s: %v", p.Profile, err)
		return errResp(req.ID, CodeUnavailable, "AWS credential refresh failed; see the serve log")
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "aws_console_refresh", "profile": p.Profile, "expires_at": at.UTC().Format(time.RFC3339)}}
}

// handleAWSLogout ends a profile's console session and logs the CLI out.
func (s *Server) handleAWSLogout(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "only the operator may sign out of AWS")
	}
	a := s.aws
	if a == nil {
		return awsUnavailable(req)
	}
	var p struct {
		Profile string `json:"profile"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return errResp(req.ID, CodeInvalidParams, "invalid params")
	}
	if _, ok := a.delegation(p.Profile); !ok {
		return errResp(req.ID, CodeInvalidParams, "profile is not delegated on this host")
	}
	if a.console == nil {
		return errResp(req.ID, CodeUnavailable, "aws: console sign-in is not available on this host")
	}
	if err := a.console.Logout(ctx, p.Profile); err != nil {
		log.Printf("aws.logout %s: %v", p.Profile, err)
		return errResp(req.ID, CodeUnavailable, "AWS sign-out failed; see the serve log")
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "aws_logout", "profile": p.Profile}}
}

// consoleOwns reports whether a console session holds the profile's host
// credentials: one owner per profile.
func (a *awsState) consoleOwns(profile string) bool {
	if a.console == nil {
		return false
	}
	for _, sess := range a.console.Sessions() {
		if sess.Profile == profile {
			return true
		}
	}
	return false
}

func (s *Server) handleAWSLoginStatus(req Request) Response {
	a := s.aws
	if a == nil {
		return awsUnavailable(req)
	}
	var p struct {
		LoginID string `json:"login_id"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return errResp(req.ID, CodeInvalidParams, "invalid params")
	}
	if p.LoginID == "" {
		return errResp(req.ID, CodeInvalidParams, "login_id is required")
	}
	if login, ok := a.login.Status(p.LoginID); ok {
		return Response{ID: req.ID, Result: map[string]any{"type": "aws_login", "login": awsLoginStatusView(login)}}
	}
	if a.console != nil {
		if login, ok := a.console.Status(p.LoginID); ok {
			return Response{ID: req.ID, Result: map[string]any{"type": "aws_login", "login": awsConsoleView(login)}}
		}
	}
	return errResp(req.ID, CodeNotFound, "login not found")
}

// awsLoginStatusView is safe for a session caller: it never holds the user code
// or the approval URL.
func awsLoginStatusView(l awslogin.Login) awsLoginView {
	v := awsLoginView{LoginID: l.ID, Profile: l.Profile, Method: awsMethodSSO, State: l.State, Failure: l.Failure}
	if !l.ExpiresAt.IsZero() {
		v.ExpiresAt = l.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return v
}

// awsConsoleView is the status form of a console login: no code, no URL.
func awsConsoleView(l awsconsole.Login) awsLoginView {
	v := awsLoginView{LoginID: l.ID, Profile: l.Profile, Method: awsMethodConsole, State: l.State, Failure: l.Failure}
	if !l.ExpiresAt.IsZero() {
		v.ExpiresAt = l.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return v
}

func awsSSOReady(d config.ServeAWSDelegation) bool {
	return d.SSOStartURL != "" && d.SSORegion != "" && d.SSOAccountID != ""
}

// delegation returns profile's delegation with SessionPolicyARN set to the
// effective ARN, so every reader (mint_spec, mint_ready, console start)
// follows an adopted policy.
func (a *awsState) delegation(profile string) (config.ServeAWSDelegation, bool) {
	if profile == "" {
		return config.ServeAWSDelegation{}, false
	}
	for _, d := range a.delegations {
		if d.Profile == profile {
			d.SessionPolicyARN = a.effectivePolicyARN(d)
			return d, true
		}
	}
	return config.ServeAWSDelegation{}, false
}

// effectivePolicyARN is the managed session policy serve mints with: the
// config ARN when set, else the computed ARN once a client has reported a
// grants change for the profile, else none. It is computed on each read and
// never stored, so a grants record a previous serve wrote adopts at once.
func (a *awsState) effectivePolicyARN(d config.ServeAWSDelegation) string {
	if arn := strings.TrimSpace(d.SessionPolicyARN); arn != "" {
		return arn
	}
	if d.AccountID == "" {
		return ""
	}
	if _, ok := a.grants.get(d.Profile); ok {
		return awsdelegation.SessionPolicyARN(d.AccountID, d.Profile)
	}
	return ""
}

// AWSSessionPolicyARNs answers profile's effective managed session policy for
// the console engine, which asks on every mint. Nil when there is none.
func (s *Server) AWSSessionPolicyARNs(profile string) []string {
	if s.aws == nil {
		return nil
	}
	d, ok := s.aws.delegation(profile)
	if !ok || d.SessionPolicyARN == "" {
		return nil
	}
	return []string{d.SessionPolicyARN}
}

// statusRows is the union of the delegations and the file's sections: delegated
// profiles in config order, then the file's other sections in file order.
func (a *awsState) statusRows(now time.Time) ([]awsProfileStatus, error) {
	sections, err := awsdelegation.ReadHostCredentialProfiles(a.credentialsPath)
	if err != nil {
		return nil, err
	}
	onHost := make(map[string]awsdelegation.HostProfile, len(sections))
	for _, sec := range sections {
		onHost[sec.Name] = sec
	}
	rows := make([]awsProfileStatus, 0, len(a.delegations)+len(sections))
	seen := make(map[string]struct{}, len(a.delegations))
	for _, d := range a.delegations {
		if _, dup := seen[d.Profile]; dup || d.Profile == "" {
			continue
		}
		seen[d.Profile] = struct{}{}
		rows = append(rows, delegatedAWSRow(d, onHost, now))
	}
	for _, sec := range sections {
		if _, delegated := seen[sec.Name]; !delegated {
			rows = append(rows, strayAWSRow(sec, now))
		}
	}
	return rows, nil
}

func delegatedAWSRow(d config.ServeAWSDelegation, onHost map[string]awsdelegation.HostProfile, now time.Time) awsProfileStatus {
	row := awsProfileStatus{Profile: d.Profile, SSOReady: awsSSOReady(d)}
	sec, ok := onHost[d.Profile]
	if !ok {
		row.Status = awsStatusNotPushed
		return row
	}
	row.modTime = sec.ModTime
	if sec.HasExpiry {
		row.setExpiry(sec.ExpiresAt, now)
		return row
	}
	seconds := d.DurationSeconds
	if seconds <= 0 {
		seconds = awsdelegation.DefaultDurationSeconds
	}
	row.setExpiry(sec.ModTime.Add(time.Duration(seconds)*time.Second), now)
	row.ExpiryApprox = true
	return row
}

func strayAWSRow(sec awsdelegation.HostProfile, now time.Time) awsProfileStatus {
	row := awsProfileStatus{Profile: sec.Name}
	if !sec.HasExpiry {
		row.Status = awsStatusUnmanaged
		return row
	}
	row.setExpiry(sec.ExpiresAt, now)
	return row
}

func (r *awsProfileStatus) setExpiry(at, now time.Time) {
	r.ExpiresAt = at.UTC().Format(time.RFC3339)
	r.Status = awsStatusValid
	if !at.After(now) {
		r.Status = awsStatusExpired
	}
}

// applyAWSChecks overlays get-caller-identity results on the file-derived rows.
func (s *Server) applyAWSChecks(ctx context.Context, rows []awsProfileStatus) {
	a := s.aws
	if a.checking.CompareAndSwap(false, true) {
		defer a.checking.Store(false)
		s.refreshAWSChecks(ctx, rows)
	}
	now := time.Now()
	for i := range rows {
		if status, ok := a.cachedCheck(rows[i], now); ok {
			rows[i].Status = status
		}
	}
}

// refreshAWSChecks checks each delegated profile on the host in turn. With no
// aws on the host it does nothing, because CheckCredentials reads any non-zero
// exit as expired, "command not found" included.
func (s *Server) refreshAWSChecks(ctx context.Context, rows []awsProfileStatus) {
	a := s.aws
	ctx, cancel := context.WithTimeout(ctx, AWSStatusTimeout)
	defer cancel()
	if !s.awsCLIPresent(ctx) {
		return
	}
	for _, row := range rows {
		if row.modTime.IsZero() {
			continue
		}
		if _, fresh := a.cachedCheck(row, time.Now()); fresh {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if status, ok := s.checkAWSProfile(ctx, row.Profile); ok {
			a.storeCheck(row, status)
		}
	}
}

func (s *Server) awsCLIPresent(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, awsCheckPerProfile)
	defer cancel()
	out, err := s.remote.Execute(ctx, "command -v aws")
	return err == nil && strings.TrimSpace(out) != ""
}

// checkAWSProfile answers false when the check says nothing about the tokens,
// which leaves the file-derived status. The error text embeds CLI output, so
// only its sentinel is read.
func (s *Server) checkAWSProfile(ctx context.Context, profile string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, awsCheckPerProfile)
	defer cancel()
	err := awsdelegation.CheckCredentials(ctx, s.remote, profile)
	switch {
	case err == nil:
		return awsStatusValid, true
	case errors.Is(err, awsdelegation.ErrCredentialsExpired):
		return awsStatusExpired, true
	default:
		return "", false
	}
}

func (a *awsState) cachedCheck(row awsProfileStatus, now time.Time) (string, bool) {
	if row.modTime.IsZero() {
		return "", false
	}
	a.checkMu.Lock()
	defer a.checkMu.Unlock()
	c, ok := a.checks[row.Profile]
	if !ok || !c.modTime.Equal(row.modTime) || now.Sub(c.at) >= awsCheckCacheTTL {
		return "", false
	}
	return c.status, true
}

func (a *awsState) storeCheck(row awsProfileStatus, status string) {
	a.checkMu.Lock()
	defer a.checkMu.Unlock()
	a.checks[row.Profile] = awsCheckResult{status: status, at: time.Now(), modTime: row.modTime}
}

// awsLoginPoll reads one login's profile, state and failure from its engine.
type awsLoginPoll func(id string) (profile, state, failure string, ok bool)

// recordAWSLoginStart writes aws.login_started and watches for the login's end.
// A login the engine handed back again is already recorded and watched. The
// ledger holds no login id: a session caller could poll a login with it.
func (s *Server) recordAWSLoginStart(id, profile, method, state string, poll awsLoginPoll) {
	a := s.aws
	a.watchMu.Lock()
	_, dup := a.watching[id]
	if !dup {
		a.watching[id] = struct{}{}
		if !a.stopped {
			a.watchers.Add(1)
		}
	}
	stopped := a.stopped
	a.watchMu.Unlock()
	if dup {
		return
	}
	s.appendEvent(context.Background(), domain.AWSLoginLedger, domain.EventActorUser, domain.EventAWSLoginStarted, map[string]any{
		"profile": profile,
		"method":  method,
		"state":   state,
	})
	if stopped {
		return
	}
	go s.watchAWSLogin(id, method, poll)
}

// CloseAWSLogin stops every login watcher and waits for them to return, so a
// watcher never reads an engine that is closing. Call it before the engine's
// Close. A second call returns once the first has finished waiting.
func (s *Server) CloseAWSLogin() {
	a := s.aws
	if a == nil {
		return
	}
	a.stopOnce.Do(func() {
		a.watchMu.Lock()
		a.stopped = true
		a.watchMu.Unlock()
		close(a.stop)
	})
	a.watchers.Wait()
}

// watchAWSLogin polls the engine, which has no finish callback, and records the
// end state once. A serve that exits first ends the login with no finished row.
// A stop from CloseAWSLogin returns without writing.
func (s *Server) watchAWSLogin(id, method string, poll awsLoginPoll) {
	a := s.aws
	defer a.watchers.Done()
	defer func() {
		a.watchMu.Lock()
		delete(a.watching, id)
		a.watchMu.Unlock()
	}()
	tick := time.NewTicker(a.watchEvery)
	defer tick.Stop()
	limit := time.NewTimer(awsLoginWatchLimit)
	defer limit.Stop()
	for {
		select {
		case <-limit.C:
			log.Printf("aws login watcher: gave up after %s", awsLoginWatchLimit)
			return
		case <-a.stop:
			return
		case <-tick.C:
		}
		profile, state, failure, ok := poll(id)
		if !ok {
			return
		}
		if !awsLoginEnded(state) {
			continue
		}
		// A stop that raced the tick or the read wins: the engine may be
		// answering from a shutdown.
		select {
		case <-a.stop:
			return
		default:
		}
		payload := map[string]any{"profile": profile, "state": state}
		if method != awsMethodSSO {
			payload["method"] = method
		}
		if failure != "" {
			payload["failure"] = failure
		}
		if method == awsMethodSSO && state == awslogin.StateDone {
			a.recordSSOOwner(profile)
		}
		s.appendEvent(context.Background(), domain.AWSLoginLedger, domain.EventActorUser, domain.EventAWSLoginFinished, payload)
		return
	}
}

func awsLoginEnded(state string) bool {
	switch state {
	case awslogin.StateDone, awslogin.StateDenied, awslogin.StateExpired, awslogin.StateFailed:
		return true
	}
	return false
}

// recordSSOOwner records the expiry the SSO engine left in the profile's
// section, so aws.status answers owner sso until someone else writes it.
func (a *awsState) recordSSOOwner(profile string) {
	sec, ok, err := a.fileSection(profile)
	if err != nil || !ok || !sec.HasExpiry {
		return
	}
	if err := a.sso.set(profile, sec.ExpiresAt); err != nil {
		log.Printf("aws sso owner %s: save failed", profile)
	}
}
