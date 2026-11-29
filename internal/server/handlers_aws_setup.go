package server

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/awsconsole"
	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// Sign-in user readiness, as aws.status reports it under check: true.
const (
	consoleUserMissing = "missing"
	consoleUserPartial = "partial"
	consoleUserReady   = "ready"
	consoleUserUnknown = "unknown"

	consoleUserTTL = 5 * time.Minute
)

// AWSConsoleUserReader answers the sign-in user's state for a host profile and
// user name: missing, partial or ready. An error reads as unknown.
type AWSConsoleUserReader func(ctx context.Context, profile, userName string) (string, error)

// consoleUserCache holds the readiness answers, one per profile.
type consoleUserCache struct {
	mu      sync.Mutex
	read    AWSConsoleUserReader
	entries map[string]consoleUserEntry
}

type consoleUserEntry struct {
	state string
	at    time.Time
}

// SetAWSConsoleUserReader wires the IAM read behind console_user. Call it after
// SetAWS; without SetAWS it does nothing.
func (s *Server) SetAWSConsoleUserReader(read AWSConsoleUserReader) {
	if s.aws == nil {
		return
	}
	s.aws.users = &consoleUserCache{read: read, entries: map[string]consoleUserEntry{}}
}

// consoleUserName is the IAM user console sign-in uses for d.
func consoleUserName(d config.ServeAWSDelegation) string {
	if n := strings.TrimSpace(d.ConsoleUser); n != "" {
		return n
	}
	return awsdelegation.DefaultSigninUserName
}

// forget drops one profile's answer, so the next check reads IAM again.
func (c *consoleUserCache) forget(profile string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.entries, profile)
	c.mu.Unlock()
}

// state answers from the cache while the entry is fresh, else reads IAM.
func (c *consoleUserCache) state(ctx context.Context, d config.ServeAWSDelegation, now time.Time) string {
	c.mu.Lock()
	if e, ok := c.entries[d.Profile]; ok && now.Sub(e.at) < consoleUserTTL {
		c.mu.Unlock()
		return e.state
	}
	c.mu.Unlock()
	st, err := c.read(ctx, d.Profile, consoleUserName(d))
	switch st {
	case consoleUserMissing, consoleUserPartial, consoleUserReady:
	default:
		err = errUnknownUserState
	}
	if err != nil {
		st = consoleUserUnknown
	}
	c.mu.Lock()
	c.entries[d.Profile] = consoleUserEntry{state: st, at: now}
	c.mu.Unlock()
	return st
}

type constError string

func (e constError) Error() string { return string(e) }

const errUnknownUserState = constError("unknown sign-in user state")

// applyConsoleUsers fills console_user for each delegated row with an account
// id. It runs only under check: true, because it calls IAM.
func (a *awsState) applyConsoleUsers(ctx context.Context, rows []awsProfileStatus) {
	if a.users == nil || a.users.read == nil {
		return
	}
	now := time.Now()
	for i := range rows {
		d, ok := a.delegation(rows[i].Profile)
		if !ok || d.AccountID == "" {
			continue
		}
		rows[i].ConsoleUser = a.users.state(ctx, d, now)
	}
}

// handleAWSSetupScript answers the CloudShell script that creates the sign-in
// user. It only builds text: nothing signs in and nothing is stored.
func (s *Server) handleAWSSetupScript(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "only the operator may read the AWS setup script")
	}
	a := s.aws
	if a == nil {
		return awsUnavailable(req)
	}
	var p struct {
		Profile string `json:"profile"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, CodeInvalidParams, "invalid params")
		}
	}
	d, ok := a.delegation(p.Profile)
	if !ok {
		return errResp(req.ID, CodeInvalidParams, "profile is not delegated on this host")
	}
	if d.AccountID == "" {
		return errResp(req.ID, CodeAWSNoConsole, "profile has no account_id for a console sign-in")
	}
	region := strings.TrimSpace(d.ConsoleRegion)
	if region == "" && len(d.Regions) > 0 {
		region = strings.TrimSpace(d.Regions[0])
	}
	setup, err := awsconsole.SetupScript(awsconsole.SetupSpec{
		Account:  d.AccountID,
		Region:   region,
		RoleName: d.RoleName,
		UserName: consoleUserName(d),
	})
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, "setup script: "+err.Error())
	}
	return Response{ID: req.ID, Result: map[string]any{
		"type":           "aws_setup_script",
		"profile":        d.Profile,
		"user_name":      setup.UserName,
		"script":         setup.Script,
		"cloudshell_url": setup.CloudShellURL,
		"iam_url":        setup.IAMURL,
	}}
}
