// Package google is serve's Google integration: the operator's OAuth client
// and login, PKCE consent, token renewal, and read-only calls to Meet,
// Calendar, Drive and Gmail. Only serve calls it; the CLI goes through
// serve's google.* methods.
package google

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Endpoints. Tests point them at a fake.
var (
	AuthorizeBase = "https://accounts.google.com/o/oauth2/v2/auth"
	TokenURL      = "https://oauth2.googleapis.com/token" //nolint:gosec // G101: an endpoint URL, not a credential
	UserInfoURL   = "https://openidconnect.googleapis.com/v1/userinfo"
	APIBase       = "https://www.googleapis.com" // calendar, drive, gmail
	MeetBase      = "https://meet.googleapis.com"
)

// ListenAddr is the loopback socket that receives Google's redirect on the
// host. A laptop login forwards the same port over ssh.
const ListenAddr = "127.0.0.1:43128"

// RedirectPath is the path of the OAuth redirect.
const RedirectPath = "/google/callback"

// ScopeURL maps aiman's short scope names to Google's read-only scopes.
var ScopeURL = map[string]string{
	"meet":     "https://www.googleapis.com/auth/meetings.space.readonly",
	"calendar": "https://www.googleapis.com/auth/calendar.events.readonly",
	"drive":    "https://www.googleapis.com/auth/drive.readonly",
	"gmail":    "https://www.googleapis.com/auth/gmail.readonly",
}

// DefaultScopes is meet and calendar. "openid" and "email" are always added.
var DefaultScopes = []string{"meet", "calendar"}

// ErrUnconfigured is a host with no client, no login, or a login Google
// refused to renew.
var ErrUnconfigured = errors.New("google is not set up on this host; run aiman google auth login")

// ScopeError is a call the login has no scope for.
type ScopeError struct{ Scope string }

func (e *ScopeError) Error() string {
	return "google login lacks the " + e.Scope + " scope; run aiman google auth login --scopes " + e.Scope
}

// APIError is any other non-2xx answer from a Google API.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("google api: status %d", e.Status)
	}
	return fmt.Sprintf("google api: status %d: %s", e.Status, e.Message)
}

// CheckScopes refuses a short name outside ScopeURL and returns the names
// without duplicates, in their given order.
func CheckScopes(scopes []string) ([]string, error) {
	var out []string
	for _, s := range scopes {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := ScopeURL[s]; !ok {
			return nil, fmt.Errorf("unknown google scope %q; use meet, calendar, drive or gmail", s)
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out, nil
}

// shortScopes turns a granted scope string into the short names of the
// ScopeURL scopes it holds, leaving out openid, email and anything else.
func shortScopes(granted string) []string {
	var out []string
	for _, s := range strings.Fields(granted) {
		for name, u := range ScopeURL {
			if s == u && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	slices.Sort(out)
	return out
}
