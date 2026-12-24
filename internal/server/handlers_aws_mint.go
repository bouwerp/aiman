package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/awsconsole"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
)

const (
	// awsMaxMintSeconds is STS's longest AssumeRole from a long-term key.
	awsMaxMintSeconds = 43200
	// awsMaxPolicyBytes is STS's packed session policy limit, used as a
	// conservative bound on the plain-text policy.
	awsMaxPolicyBytes = 2048

	// AWSExpiryWarn is how long before a phone-owned profile ends the
	// aws_expiring notification fires.
	AWSExpiryWarn = 30 * time.Minute
	// awsExpiryEvery is how often the expiry watcher looks.
	awsExpiryEvery = time.Minute
	// awsVerifyTimeout bounds one identity check of handed-in credentials.
	awsVerifyTimeout = 15 * time.Second
)

// Owners of a profile's host credentials.
const (
	ownerLaptop  = "laptop"
	ownerConsole = "console"
	ownerPhone   = "phone"
	ownerSSO     = "sso"
	ownerUnknown = "unknown"
)

// AWSCredentialVerifier learns who handed-in credentials are (sts
// get-caller-identity run with them). It must not log or return the
// credentials.
type AWSCredentialVerifier func(ctx context.Context, creds awsdelegation.SessionCredentials) (account, arn string, err error)

// AWSCredentialsWriter writes one profile's section into the host credentials
// file. cmd/aiman's writer shares its lock with the sign-in engines.
type AWSCredentialsWriter interface {
	WriteHostCredentials(profile string, creds *awsdelegation.SessionCredentials) error
}

// SetAWSCredentialVerifier sets how aws.credentials_put checks the handed-in
// credentials. Call it after SetAWS; without SetAWS it does nothing.
func (s *Server) SetAWSCredentialVerifier(v AWSCredentialVerifier) {
	if s.aws != nil {
		s.aws.verifier = v
	}
}

// SetAWSCredentialsWriter replaces the default writer, which locks the
// credentials file beside itself. Call it after SetAWS.
func (s *Server) SetAWSCredentialsWriter(w AWSCredentialsWriter) {
	if s.aws != nil {
		s.aws.writer = w
	}
}

// ownerRecords remembers the expiry each profile's section had when one
// writer (a phone put, an SSO login) last wrote it. A section whose recorded
// expiry differs was written by someone else. It holds
// no key material, and the file survives a serve restart.
type ownerRecords struct {
	path string
	// put serialises whole aws.credentials_put calls: check, write, record.
	put sync.Mutex

	mu       sync.Mutex
	loaded   bool
	expiries map[string]time.Time
	notified map[string]time.Time
}

func (p *ownerRecords) loadLocked() {
	if p.loaded {
		return
	}
	p.loaded = true
	p.expiries = map[string]time.Time{}
	p.notified = map[string]time.Time{}
	raw, err := os.ReadFile(p.path)
	if err != nil {
		return
	}
	var m map[string]string
	if json.Unmarshal(raw, &m) != nil {
		return
	}
	for k, v := range m {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			p.expiries[k] = t
		}
	}
}

func (p *ownerRecords) saveLocked() error {
	m := make(map[string]string, len(p.expiries))
	for k, v := range p.expiries {
		m[k] = v.UTC().Format(time.RFC3339)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp := p.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.path)
}

// get returns the expiry of the last phone put, or nil.
func (p *ownerRecords) get(profile string) *time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loadLocked()
	if t, ok := p.expiries[profile]; ok {
		return &t
	}
	return nil
}

func (p *ownerRecords) set(profile string, at time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loadLocked()
	p.expiries[profile] = at
	return p.saveLocked()
}

func (p *ownerRecords) forget(profile string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loadLocked()
	if _, ok := p.expiries[profile]; !ok {
		return
	}
	delete(p.expiries, profile)
	if err := p.saveLocked(); err != nil {
		log.Printf("aws owner record %s: save failed", p.path)
	}
}

func sameSecond(a, b time.Time) bool { return a.Truncate(time.Second).Equal(b.Truncate(time.Second)) }

// fileSection returns the profile's section on the host.
func (a *awsState) fileSection(profile string) (awsdelegation.HostProfile, bool, error) {
	sections, err := awsdelegation.ReadHostCredentialProfiles(a.credentialsPath)
	if err != nil {
		return awsdelegation.HostProfile{}, false, err
	}
	for _, sec := range sections {
		if sec.Name == profile {
			return sec, true, nil
		}
	}
	return awsdelegation.HostProfile{}, false, nil
}

// ownerOf says who wrote the profile's credentials last.
func (a *awsState) ownerOf(profile string) string {
	sec, ok, err := a.fileSection(profile)
	if err != nil {
		return ownerUnknown
	}
	return a.ownerFrom(profile, sec, ok)
}

func (a *awsState) ownerFrom(profile string, sec awsdelegation.HostProfile, onHost bool) string {
	if a.consoleOwns(profile) {
		return ownerConsole
	}
	if !onHost || !sec.HasExpiry {
		return ownerUnknown
	}
	if t := a.phone.get(profile); t != nil && sameSecond(*t, sec.ExpiresAt) {
		return ownerPhone
	}
	if t := a.sso.get(profile); t != nil && sameSecond(*t, sec.ExpiresAt) {
		return ownerSSO
	}
	return ownerLaptop
}

// hasRegionLock: a managed session policy, an inline policy or a region
// list restricts what a mint may do.
func hasRegionLock(d config.ServeAWSDelegation) bool {
	return d.SessionPolicyARN != "" || d.SessionPolicy != "" || len(d.Regions) > 0
}

// overlayMint fills each row's owner and mint_ready.
func (a *awsState) overlayMint(rows []awsProfileStatus) {
	for i := range rows {
		sec, ok, _ := a.fileSection(rows[i].Profile)
		rows[i].Owner = a.ownerFrom(rows[i].Profile, sec, ok)
		if d, ok := a.delegation(rows[i].Profile); ok {
			rows[i].MintReady = a.phoneMint && d.AccountID != "" && hasRegionLock(d)
		}
	}
}

func mintPolicy(d config.ServeAWSDelegation) string {
	if d.SessionPolicy != "" {
		return d.SessionPolicy
	}
	return awsdelegation.BuildRegionPolicy(d.Regions)
}

func mintDuration(d config.ServeAWSDelegation) int {
	n := d.DurationSeconds
	if n <= 0 || n > awsMaxMintSeconds {
		n = awsMaxMintSeconds
	}
	return n
}

func mintRoleName(d config.ServeAWSDelegation) string {
	if rn := strings.TrimSpace(d.RoleName); rn != "" {
		return rn
	}
	return awsdelegation.DefaultDelegatedRoleName
}

// handleAWSMintSpec tells a phone what to AssumeRole with. Read only.
func (s *Server) handleAWSMintSpec(req Request) Response {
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
	d, ok := a.delegation(p.Profile)
	if !ok {
		return errResp(req.ID, CodeInvalidParams, "profile is not delegated on this host")
	}
	if d.AccountID == "" {
		return errResp(req.ID, CodeAWSNoConsole, "profile has no account_id")
	}
	// A managed session policy replaces the inline one: the phone sends
	// policy_arns and no policy.
	var policy string
	var policyARNs []string
	if arn := strings.TrimSpace(d.SessionPolicyARN); arn != "" {
		policyARNs = []string{arn}
	} else {
		policy = mintPolicy(d)
		if policy == "" || len(policy) >= awsMaxPolicyBytes {
			return errResp(req.ID, CodeInvalidParams, "profile has no usable region lock")
		}
	}
	roleARN, err := awsdelegation.RoleARNFromParts(d.AccountID, d.RoleName)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, "profile's account or role is invalid")
	}
	region := d.ConsoleRegion
	if region == "" && len(d.Regions) > 0 {
		region = d.Regions[0]
	}
	result := map[string]any{
		"type":             "aws_mint_spec",
		"account_id":       d.AccountID,
		"role_arn":         roleARN,
		"policy":           policy,
		"duration_seconds": mintDuration(d),
		"sign_in_region":   region,
		"phone_mint":       a.phoneMint,
	}
	if len(policyARNs) > 0 {
		result["policy_arns"] = policyARNs
	}
	return Response{ID: req.ID, Result: result}
}

type awsPutParams struct {
	Profile         string `json:"profile"`
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	SessionToken    string `json:"session_token"`
	Expiration      string `json:"expiration"`
	TakeOver        bool   `json:"take_over"`
}

// handleAWSCredentialsPut writes credentials a phone minted with its own key.
// Nothing in a reply, error, log or ledger row holds key material.
func (s *Server) handleAWSCredentialsPut(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "only the operator may put AWS credentials")
	}
	a := s.aws
	if a == nil {
		return awsUnavailable(req)
	}
	var p awsPutParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return errResp(req.ID, CodeInvalidParams, "invalid params")
	}
	if !a.phoneMint {
		return errResp(req.ID, CodeUnavailable, "phone minting is off on this host (aws.phone_mint)")
	}
	d, bad := a.putDelegation(req, p)
	if bad != nil {
		return *bad
	}
	expires, bad := putExpiry(req, p, d)
	if bad != nil {
		return *bad
	}
	creds := awsdelegation.SessionCredentials{
		AccessKeyID: p.AccessKeyID, SecretAccessKey: p.SecretAccessKey,
		SessionToken: p.SessionToken, Expiration: expires,
	}
	if bad := a.verifyPut(ctx, req, d, creds); bad != nil {
		return *bad
	}

	a.phone.put.Lock()
	defer a.phone.put.Unlock()
	if bad := a.checkPutOwner(req, p, expires); bad != nil {
		return *bad
	}
	if err := a.writeCredentials(p.Profile, &creds); err != nil {
		log.Printf("aws.credentials_put %s: write failed", p.Profile)
		return errResp(req.ID, CodeUnavailable, "aws credentials file could not be written; see the serve log")
	}
	if err := a.phone.set(p.Profile, expires); err != nil {
		log.Printf("aws.credentials_put %s: owner record failed", p.Profile)
	}
	if a.console != nil && a.consoleOwns(p.Profile) {
		a.console.EndSession(p.Profile, awsconsole.ReasonReplaced)
	}
	a.users.forget(p.Profile)
	at := expires.UTC().Format(time.RFC3339)
	s.appendEvent(context.Background(), domain.AWSLoginLedger, domain.EventActorUser, domain.EventAWSCredentialsPut, map[string]any{
		"profile":    p.Profile,
		"expires_at": at,
		"took_over":  p.TakeOver,
	})
	return Response{ID: req.ID, Result: map[string]any{
		"type": "aws_credentials_put", "profile": p.Profile, "expires_at": at, "owner": ownerPhone,
	}}
}

func (a *awsState) putDelegation(req Request, p awsPutParams) (config.ServeAWSDelegation, *Response) {
	fail := func(code, msg string) (config.ServeAWSDelegation, *Response) {
		r := errResp(req.ID, code, msg)
		return config.ServeAWSDelegation{}, &r
	}
	d, ok := a.delegation(p.Profile)
	if !ok {
		return fail(CodeInvalidParams, "profile is not delegated on this host")
	}
	if d.AccountID == "" {
		return fail(CodeAWSNoConsole, "profile has no account_id")
	}
	if !hasRegionLock(d) {
		return fail(CodeInvalidParams, "profile has no region lock")
	}
	if p.AccessKeyID == "" || p.SecretAccessKey == "" || p.SessionToken == "" {
		return fail(CodeInvalidParams, "access_key_id, secret_access_key and session_token are required")
	}
	return d, nil
}

// putExpiry parses the expiration and clamps it to the delegation's duration.
func putExpiry(req Request, p awsPutParams, d config.ServeAWSDelegation) (time.Time, *Response) {
	exp, err := time.Parse(time.RFC3339, p.Expiration)
	if err != nil {
		r := errResp(req.ID, CodeInvalidParams, "expiration must be RFC 3339")
		return time.Time{}, &r
	}
	now := time.Now()
	if !exp.After(now) {
		r := errResp(req.ID, CodeInvalidParams, "credentials have already expired")
		return time.Time{}, &r
	}
	if limit := now.Add(time.Duration(mintDuration(d)) * time.Second); exp.After(limit) {
		exp = limit
	}
	return exp.Truncate(time.Second), nil
}

// verifyPut requires the credentials to be an assumed session of the
// delegation's role in its account. The verifier's error is never echoed.
func (a *awsState) verifyPut(ctx context.Context, req Request, d config.ServeAWSDelegation, creds awsdelegation.SessionCredentials) *Response {
	if a.verifier == nil {
		r := errResp(req.ID, CodeUnavailable, "aws: credential verification is not available on this host")
		return &r
	}
	vctx, cancel := context.WithTimeout(ctx, awsVerifyTimeout)
	defer cancel()
	account, arn, err := a.verifier(vctx, creds)
	if err != nil {
		r := errResp(req.ID, CodeInvalidParams, "STS did not accept these credentials")
		return &r
	}
	prefix := "arn:aws:sts::" + d.AccountID + ":assumed-role/" + mintRoleName(d) + "/"
	session := strings.TrimPrefix(arn, prefix)
	if account != d.AccountID || session == arn || session == "" || strings.Contains(session, "/") {
		r := errResp(req.ID, CodeInvalidParams, "credentials are not a session of the delegated role")
		return &r
	}
	return nil
}

// checkPutOwner refuses a put over credentials another writer put on the host,
// and a put that ends before the credentials on file.
func (a *awsState) checkPutOwner(req Request, p awsPutParams, expires time.Time) *Response {
	sec, onHost, err := a.fileSection(p.Profile)
	if err != nil {
		r := errResp(req.ID, CodeUnavailable, "aws credentials file unavailable")
		return &r
	}
	if p.TakeOver || !onHost || !sec.HasExpiry {
		return nil
	}
	if t := a.phone.get(p.Profile); t == nil || !sameSecond(*t, sec.ExpiresAt) {
		r := errResp(req.ID, CodeAWSProfileOwned, "profile's credentials were written by something other than the phone; pass take_over to replace them")
		return &r
	}
	if expires.Before(sec.ExpiresAt) {
		r := errResp(req.ID, CodeInvalidParams, "these credentials end before the ones on the host")
		return &r
	}
	return nil
}

func (a *awsState) writeCredentials(profile string, creds *awsdelegation.SessionCredentials) error {
	if a.writer != nil {
		return a.writer.WriteHostCredentials(profile, creds)
	}
	return awsdelegation.WriteHostCredentials(a.credentialsPath, a.credentialsPath+".lock", profile, creds)
}

// RunAWSExpiry notifies once per credential expiry, AWSExpiryWarn ahead, for
// each phone-owned profile. It returns when ctx ends.
func (s *Server) RunAWSExpiry(ctx context.Context) {
	if s.aws == nil {
		return
	}
	tick := time.NewTicker(awsExpiryEvery)
	defer tick.Stop()
	for {
		s.awsExpiryPass(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Server) awsExpiryPass(ctx context.Context, now time.Time) {
	a := s.aws
	for _, d := range a.delegations {
		sec, ok, err := a.fileSection(d.Profile)
		if err != nil || a.ownerFrom(d.Profile, sec, ok) != ownerPhone {
			continue
		}
		left := sec.ExpiresAt.Sub(now)
		if left <= 0 || left > AWSExpiryWarn {
			continue
		}
		a.phone.mu.Lock()
		a.phone.loadLocked()
		done := sameSecond(a.phone.notified[d.Profile], sec.ExpiresAt)
		if !done {
			a.phone.notified[d.Profile] = sec.ExpiresAt
		}
		a.phone.mu.Unlock()
		if done {
			continue
		}
		text := "AWS credentials for " + d.Profile + " end in " + left.Round(time.Minute).String() + "; open the phone to renew"
		if err := s.NotifyRecorder().Emit(ctx, "", "", domain.NotifyAWSExpiring, text); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("aws expiry notify: %v", err)
		}
	}
}

// SetAWSPhoneMint applies the phone_mint kill switch (nil is on). Call it
// after SetAWS; without SetAWS it does nothing.
func (s *Server) SetAWSPhoneMint(on *bool) {
	if s.aws != nil {
		s.aws.phoneMint = on == nil || *on
	}
}
