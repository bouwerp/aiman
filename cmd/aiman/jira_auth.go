package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/infra/jira"
	"golang.org/x/term"
)

// jiraExpiryWarnDays is how close expires_at must be for auth check to warn.
const jiraExpiryWarnDays = 14

const jiraClassicWarning = "classic token: full user rights on the site; replace it with a scoped token (aiman jira auth set)"

func init() {
	registerJira("auth", jiraCommand{
		run: runJiraAuth,
		usage: `<set|status|check|state> …

  auth set --site S --email E [--cloud-id ID] [--expires YYYY-MM-DD] [--classic]
                               read the API token from stdin, check it with /myself and store it
                               in ~/.aiman/jira-auth.json; without --cloud-id the site's
                               tenant_info gives the cloud id (scoped tokens)
  auth set --remote NAME …     store the token on remote NAME; it travels on ssh's stdin
  auth status                  show the stored auth without the token (no network)
  auth check                   call /myself, record checked_at and warn about classic or
                               expiring tokens
  auth state                   print ok, classic, missing or invalid for the auth file (no network)`,
	})
}

func runJiraAuth(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	if len(args) == 0 {
		return jiraUsage(errOut)
	}
	switch args[0] {
	case "set":
		return runJiraAuthSet(ctx, args[1:], in, out, errOut)
	case "status":
		return runJiraAuthStatus(out, errOut)
	case "check":
		return runJiraAuthCheck(ctx, out, errOut)
	case "state":
		return runJiraAuthState(out, errOut)
	default:
		return jiraUsage(errOut)
	}
}

// jiraSetParams are auth set's flags.
type jiraSetParams struct {
	site, email, cloudID, expires, remote string
	classic                               bool
	expiresAt                             time.Time
}

func parseJiraSet(args []string) (jiraSetParams, error) {
	flags, rest := slackFlags(args, "classic")
	if len(rest) > 0 {
		return jiraSetParams{}, fmt.Errorf("unexpected argument %q", rest[0])
	}
	for k := range flags {
		switch k {
		case "site", "email", "cloud-id", "expires", "remote", "classic":
		default:
			return jiraSetParams{}, fmt.Errorf("unknown flag --%s", k)
		}
	}
	p := jiraSetParams{
		site: flags["site"], email: strings.TrimSpace(flags["email"]), cloudID: strings.TrimSpace(flags["cloud-id"]),
		expires: flags["expires"], remote: flags["remote"], classic: flags["classic"] != "",
	}
	if p.site == "" || p.email == "" {
		return p, errors.New("auth set needs --site and --email")
	}
	if p.classic && p.cloudID != "" {
		return p, errors.New("--classic takes no --cloud-id")
	}
	if p.expires != "" {
		t, err := time.Parse(time.DateOnly, p.expires)
		if err != nil {
			return p, errors.New("--expires takes YYYY-MM-DD")
		}
		today := time.Now().UTC().Truncate(24 * time.Hour)
		if t.Before(today) {
			return p, errors.New("--expires is in the past")
		}
		p.expiresAt = t
	}
	return p, nil
}

// readJiraToken reads the token from the first line of stdin; a terminal
// gets a prompt first.
func readJiraToken(in io.Reader, errOut io.Writer) (string, error) {
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		_, _ = fmt.Fprint(errOut, "Paste the Jira API token and press Enter: ")
	}
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", errors.New("cannot read the token from stdin")
	}
	return strings.TrimSpace(line), nil
}

func runJiraAuthSet(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	p, err := parseJiraSet(args)
	if err != nil {
		return jiraFail(errOut, "jira_params", err.Error())
	}
	if p.remote != "" {
		return runJiraAuthSetRemote(ctx, p, in, out, errOut)
	}
	token, err := readJiraToken(in, errOut)
	if err != nil || token == "" {
		return jiraFail(errOut, "jira_params", "no token on stdin: pipe the API token into aiman jira auth set")
	}
	site, err := jira.NormalizeSite(p.site)
	if err != nil {
		return jiraFail(errOut, "jira_params", err.Error())
	}
	a := jira.Auth{Kind: jira.KindScoped, Site: site, Email: p.email, CloudID: p.cloudID, Token: token, ExpiresAt: p.expiresAt}
	if p.classic {
		a.Kind = jira.KindClassic
	} else if a.CloudID == "" {
		id, err := jira.DiscoverCloudID(ctx, nil, site)
		if err != nil {
			return jiraFail(errOut, "jira_params", "cannot find the cloud id of "+site+" ("+err.Error()+"); pass --cloud-id")
		}
		a.CloudID = id
	}
	u, a, err := jiraCheckAuth(ctx, a)
	if err != nil {
		return jiraAuthErr(errOut, err)
	}
	path, err := jiraAuthPath()
	if err != nil {
		return jiraFail(errOut, "jira_params", err.Error())
	}
	if err := jira.StoreAuth(path, a); err != nil {
		return jiraFail(errOut, "jira_params", err.Error())
	}
	return jiraWrite(out, map[string]any{
		"ok": true, "kind": a.Kind, "site": a.Site, "email": a.Email, "cloud_id": a.CloudID,
		"account_id": u.AccountID, "display_name": u.DisplayName, "expires_at": jiraTime(a.ExpiresAt),
	})
}

// jiraCheckAuth calls /myself with a and returns a with checked_at now.
func jiraCheckAuth(ctx context.Context, a jira.Auth) (jira.User, jira.Auth, error) {
	c, err := jira.NewClient(a)
	if err != nil {
		return jira.User{}, a, err
	}
	u, err := c.Myself(ctx)
	if err != nil {
		return jira.User{}, a, err
	}
	a.CheckedAt = time.Now().UTC().Truncate(time.Second)
	return u, a, nil
}

// jiraAuthErr maps a client error; anything not from Jira is a bad value.
func jiraAuthErr(errOut io.Writer, err error) error {
	var apiErr *jira.APIError
	if errors.Is(err, jira.ErrUnauthorized) || errors.As(err, &apiErr) {
		return jiraAPI(errOut, err)
	}
	return jiraFail(errOut, "jira_api", err.Error())
}

// loadJiraAuth reads this machine's auth file; a missing file is
// jira_unconfigured.
func loadJiraAuth(errOut io.Writer) (string, jira.Auth, error) {
	path, err := jiraAuthPath()
	if err != nil {
		return "", jira.Auth{}, jiraFail(errOut, "jira_unconfigured", err.Error())
	}
	a, err := jira.LoadAuth(path)
	if errors.Is(err, os.ErrNotExist) {
		return path, a, jiraFail(errOut, "jira_unconfigured", "no Jira token on this machine; run aiman jira auth set")
	}
	if err != nil {
		return path, a, jiraFail(errOut, "jira_unconfigured", err.Error()+"; run aiman jira auth set")
	}
	return path, a, nil
}

// runJiraAuthState prints the auth file's state word; the serve probe runs it.
func runJiraAuthState(out, errOut io.Writer) error {
	path, err := jiraAuthPath()
	if err != nil {
		return jiraFail(errOut, "jira_unconfigured", err.Error())
	}
	_, err = fmt.Fprintln(out, jira.AuthState(path))
	return err
}

func runJiraAuthStatus(out, errOut io.Writer) error {
	path, a, err := loadJiraAuth(errOut)
	if err != nil {
		return err
	}
	return jiraWrite(out, map[string]any{
		"kind": a.Kind, "site": a.Site, "email": a.Email, "cloud_id": a.CloudID,
		"expires_at": jiraTime(a.ExpiresAt), "checked_at": jiraTime(a.CheckedAt), "path": path,
	})
}

func runJiraAuthCheck(ctx context.Context, out, errOut io.Writer) error {
	path, a, err := loadJiraAuth(errOut)
	if err != nil {
		return err
	}
	u, a, err := jiraCheckAuth(ctx, a)
	if err != nil {
		return jiraAuthErr(errOut, err)
	}
	if err := jira.StoreAuth(path, a); err != nil {
		return jiraFail(errOut, "jira_api", "the token works, but "+err.Error())
	}
	warnings := []string{}
	if a.Kind == jira.KindClassic {
		warnings = append(warnings, jiraClassicWarning)
	}
	var daysLeft any
	if !a.ExpiresAt.IsZero() {
		n := jiraDaysLeft(a.ExpiresAt, time.Now())
		daysLeft = n
		if n <= jiraExpiryWarnDays {
			warnings = append(warnings, fmt.Sprintf("token expires on %s (%d days); create a new one and run aiman jira auth set",
				a.ExpiresAt.UTC().Format(time.DateOnly), n))
		}
	}
	return jiraWrite(out, map[string]any{
		"ok": true, "kind": a.Kind, "site": a.Site, "email": a.Email, "cloud_id": a.CloudID,
		"account_id": u.AccountID, "display_name": u.DisplayName, "expires_at": jiraTime(a.ExpiresAt),
		"days_left": daysLeft, "warnings": warnings,
	})
}

// jiraDaysLeft counts calendar days (UTC) from now to the expiry date.
func jiraDaysLeft(exp, now time.Time) int {
	day := func(t time.Time) time.Time {
		t = t.UTC()
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	}
	return int(day(exp).Sub(day(now)).Hours() / 24)
}

// jiraTime is t in RFC 3339, or nil when zero.
func jiraTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}
