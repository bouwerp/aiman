package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/google"
	"github.com/bouwerp/aiman/internal/redact"
)

// Google error codes (docs/specs/intel-feed.md §7.3).
const (
	CodeGoogleUnconfigured = "google_unconfigured"
	CodeGoogleScope        = "google_scope"
	CodeGoogleAPI          = "google_api"
)

const (
	// GoogleLoginTTL is how long a google.auth_start login waits for consent.
	GoogleLoginTTL = 5 * time.Minute
	// googleLoginShown is how long an ended login stays in google.status.
	googleLoginShown = 10 * time.Minute
	// GoogleCallTimeout bounds one google.* read.
	GoogleCallTimeout = 60 * time.Second
	// googleTranscriptMax is the text one google.meet_transcript answer carries.
	googleTranscriptMax = 256 << 10
	googleMeetLimitMax  = 100
)

// GoogleOptions wires serve's Google integration.
type GoogleOptions struct {
	Home string           // the files of §7.1 live under Home/.aiman
	HTTP *http.Client     // nil is http.DefaultClient
	Addr string           // login listener; empty is google.ListenAddr
	Now  func() time.Time // nil is time.Now
}

// googleService is the host's Google state: the file paths and the login in
// progress. Serve is the only Google caller on the host.
type googleService struct {
	opts       GoogleOptions
	clientPath string
	credPath   string

	mu        sync.Mutex
	login     *google.Login
	state     string // pending, done, failed, expired
	loginErr  string
	ended     time.Time
	loginDone chan struct{}
}

// SetGoogle turns the google.* methods on. Without it they answer
// unavailable.
func (s *Server) SetGoogle(o GoogleOptions) {
	if o.Addr == "" {
		o.Addr = google.ListenAddr
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	dir := filepath.Join(o.Home, ".aiman")
	s.google = &googleService{
		opts:       o,
		clientPath: filepath.Join(dir, "google-client.json"),
		credPath:   filepath.Join(dir, "google-oauth.json"),
	}
}

func (g *googleService) api() *google.API {
	tokens := &google.FileTokens{Path: g.credPath, ClientPath: g.clientPath, HTTP: g.opts.HTTP, Now: g.opts.Now}
	return google.NewAPI(tokens, g.opts.HTTP)
}

// googleOperatorOnly are the methods a session may not call.
var googleOperatorOnly = map[string]bool{
	"google.client_set": true, "google.auth_start": true, "google.logout": true,
}

func (s *Server) dispatchGoogle(ctx context.Context, req Request) Response {
	if googleOperatorOnly[req.Method] && s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, req.Method+" is the operator's")
	}
	g := s.google
	if g == nil {
		return errResp(req.ID, CodeUnavailable, "google is not wired on this serve")
	}
	switch req.Method {
	case "google.status":
		return g.status(req)
	case "google.client_set":
		return g.clientSet(req)
	case "google.auth_start":
		return g.authStart(req)
	case "google.logout":
		return g.logout(req)
	}
	return s.googleRead(ctx, req, g)
}

func (g *googleService) status(req Request) Response {
	out := map[string]any{"type": "google_status", "client": false, "logged_in": false, "scopes": []string{}}
	if _, err := google.LoadClient(g.clientPath); err == nil {
		out["client"] = true
	}
	if c, err := google.Load(g.credPath); err == nil && c.RefreshToken != "" {
		out["logged_in"] = true
		out["email"] = c.Email
		if c.Scopes != nil {
			out["scopes"] = c.Scopes
		}
		if !c.ExpiresAt.IsZero() {
			out["expires_at"] = c.ExpiresAt.UTC().Format(time.RFC3339)
		}
	}
	g.mu.Lock()
	if g.login != nil && (g.state == "pending" || g.opts.Now().Sub(g.ended) < googleLoginShown) {
		l := map[string]any{"state": g.state, "expires_at": g.login.ExpiresAt().UTC().Format(time.RFC3339)}
		if g.loginErr != "" {
			l["error"] = g.loginErr
		}
		out["login"] = l
	}
	g.mu.Unlock()
	return Response{ID: req.ID, Result: out}
}

func (g *googleService) clientSet(req Request) Response {
	var p struct {
		Client string `json:"client"`
	}
	if r := decodeParams(req, &p); r != nil {
		return *r
	}
	c, err := google.ParseClient([]byte(p.Client))
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	if err := google.SaveClient(g.clientPath, c); err != nil {
		return errResp(req.ID, CodeUnavailable, err.Error())
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "google_client", "client_id": c.ID}}
}

func authAnswer(id string, l *google.Login) Response {
	return Response{ID: id, Result: map[string]any{
		"type": "google_auth", "url": l.URL(), "expires_at": l.ExpiresAt().UTC().Format(time.RFC3339),
	}}
}

func (g *googleService) authStart(req Request) Response {
	var p struct {
		Scopes []string `json:"scopes"`
	}
	if r := decodeParams(req, &p); r != nil {
		return *r
	}
	scopes, err := google.CheckScopes(p.Scopes)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.login != nil && g.state == "pending" {
		return authAnswer(req.ID, g.login)
	}
	client, err := google.LoadClient(g.clientPath)
	if err != nil {
		return googleErr(req.ID, err)
	}
	if len(scopes) == 0 {
		scopes = google.DefaultScopes
	}
	ctx := google.WithHTTPClient(context.Background(), g.opts.HTTP)
	l, err := google.StartLogin(ctx, client, scopes, g.opts.Addr, GoogleLoginTTL)
	if err != nil {
		return errResp(req.ID, CodeUnavailable, err.Error())
	}
	g.login, g.state, g.loginErr = l, "pending", ""
	done := make(chan struct{})
	g.loginDone = done
	go g.finishLogin(l, done)
	return authAnswer(req.ID, l)
}

// finishLogin stores the credentials a login returns and records how it
// ended. Only this goroutine writes the login file for a login.
func (g *googleService) finishLogin(l *google.Login, done chan struct{}) {
	defer close(done)
	creds, err := l.Wait(context.Background())
	state, msg := "done", ""
	if err == nil {
		if serr := g.storeLogin(creds); serr != nil {
			err = serr
		}
	}
	if err != nil {
		state = "failed"
		if errors.Is(err, google.ErrLoginExpired) {
			state = "expired"
		}
		msg, _ = redact.Line(err.Error(), nil)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.login == l {
		g.state, g.loginErr, g.ended = state, msg, g.opts.Now()
	}
}

func (g *googleService) storeLogin(c google.Credentials) error {
	if err := os.MkdirAll(filepath.Dir(g.credPath), 0o700); err != nil {
		return err
	}
	return google.Store(g.credPath, c)
}

func (g *googleService) logout(req Request) Response {
	if err := os.Remove(g.credPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errResp(req.ID, CodeUnavailable, err.Error())
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "google_logout"}}
}

// googleErr maps an error from the google package onto §7.3's codes. No
// message carries a token or the client secret: the package never puts one
// in an error.
func googleErr(id string, err error) Response {
	var se *google.ScopeError
	var ae *google.APIError
	switch {
	case errors.Is(err, google.ErrUnconfigured):
		return errResp(id, CodeGoogleUnconfigured, err.Error())
	case errors.As(err, &se):
		r := errResp(id, CodeGoogleScope, err.Error())
		r.Error.Data = map[string]any{"scope": se.Scope}
		return r
	case errors.As(err, &ae):
		msg, _ := redact.Line(err.Error(), nil)
		r := errResp(id, CodeGoogleAPI, msg)
		r.Error.Data = map[string]any{"status": ae.Status}
		return r
	case errors.Is(err, google.ErrBinary):
		return errResp(id, CodeInvalidParams, err.Error())
	}
	msg, _ := redact.Line(err.Error(), nil)
	r := errResp(id, CodeGoogleAPI, msg)
	r.Error.Data = map[string]any{"status": 0}
	return r
}

// redactText passes each line of s through redact.Lines.
func redactText(s string) string {
	if s == "" {
		return s
	}
	lines, n := redact.Lines(strings.Split(s, "\n"), nil)
	if n == 0 {
		return s
	}
	return strings.Join(lines, "\n")
}

func parseGoogleTime(raw, name string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, errors.New(name + " must be an RFC 3339 time")
	}
	return t, nil
}

type googleReadParams struct {
	Since  string `json:"since"`
	From   string `json:"from"`
	To     string `json:"to"`
	Q      string `json:"q"`
	Page   string `json:"page"`
	Limit  int    `json:"limit"`
	Record string `json:"record"`
	ID     string `json:"id"`
	Offset int    `json:"offset"`
}

// googleRead answers the read methods. Params are checked before Google is
// called; each answer records google.read on the caller's ledger.
func (s *Server) googleRead(ctx context.Context, req Request, g *googleService) Response {
	ledger, actor := domain.GoogleLedger, domain.EventActorUser
	if scope, isSession := s.sessionScopeOf(ctx, req); isSession {
		if scope.caller == "" {
			return errResp(req.ID, CodeSessionScope, "this process has no session identity, so it may not read Google")
		}
		ledger, actor = scope.caller, domain.EventActorAgent
	}
	var p googleReadParams
	if r := decodeParams(req, &p); r != nil {
		return *r
	}
	result, ids, err := g.read(ctx, req.Method, p)
	if err != nil {
		var bad badGoogleParams
		if errors.As(err, &bad) {
			return errResp(req.ID, CodeInvalidParams, bad.msg)
		}
		return googleErr(req.ID, err)
	}
	raw, _ := json.Marshal(result)
	if ids == nil {
		ids = []string{}
	}
	s.appendEvent(ctx, ledger, actor, domain.EventGoogleRead, map[string]any{
		"method": req.Method, "ids": ids, "bytes": len(raw),
	})
	return Response{ID: req.ID, Result: result}
}

type badGoogleParams struct{ msg string }

func (b badGoogleParams) Error() string { return b.msg }

func (g *googleService) read(ctx context.Context, method string, p googleReadParams) (map[string]any, []string, error) {
	api := g.api()
	switch method {
	case "google.meet_list":
		since, err := parseGoogleTime(p.Since, "since")
		if err != nil {
			return nil, nil, badGoogleParams{err.Error()}
		}
		if p.Limit < 0 || p.Limit > googleMeetLimitMax {
			p.Limit = googleMeetLimitMax
		}
		ctx, cancel := context.WithTimeout(ctx, GoogleCallTimeout)
		defer cancel()
		page, err := api.MeetRecordsN(ctx, since, p.Page, p.Limit)
		if err != nil {
			return nil, nil, err
		}
		ids := make([]string, 0, len(page.Items))
		for _, r := range page.Items {
			ids = append(ids, r.Name)
		}
		return withNext(map[string]any{"type": "google_meet_records", "records": page.Items}, page.Next), ids, nil
	case "google.meet_transcript":
		if !strings.HasPrefix(p.Record, "conferenceRecords/") {
			return nil, nil, badGoogleParams{"record must be a conferenceRecords/… name"}
		}
		ctx, cancel := context.WithTimeout(ctx, GoogleCallTimeout)
		defer cancel()
		page, err := api.MeetTranscript(ctx, p.Record, p.Page)
		if err != nil {
			return nil, nil, err
		}
		entries, truncated := make([]google.TranscriptEntry, 0, len(page.Items)), false
		size := 0
		for _, e := range page.Items {
			e.Speaker, e.Text = redactText(e.Speaker), redactText(e.Text)
			size += len(e.Speaker) + len(e.Text)
			if size > googleTranscriptMax {
				truncated = true
				break
			}
			entries = append(entries, e)
		}
		out := map[string]any{"type": "google_meet_transcript", "record": p.Record, "entries": entries, "truncated": truncated}
		return withNext(out, page.Next), []string{p.Record}, nil
	case "google.calendar_list":
		from, err := parseGoogleTime(p.From, "from")
		if err != nil {
			return nil, nil, badGoogleParams{err.Error()}
		}
		to, err := parseGoogleTime(p.To, "to")
		if err != nil {
			return nil, nil, badGoogleParams{err.Error()}
		}
		if from.IsZero() && to.IsZero() {
			from = g.opts.Now().Add(-24 * time.Hour)
			to = from.Add(8 * 24 * time.Hour)
		}
		ctx, cancel := context.WithTimeout(ctx, GoogleCallTimeout)
		defer cancel()
		page, err := api.CalendarEvents(ctx, from, to, p.Q, p.Page)
		if err != nil {
			return nil, nil, err
		}
		ids := make([]string, 0, len(page.Items))
		for i := range page.Items {
			page.Items[i].Title = redactText(page.Items[i].Title)
			ids = append(ids, page.Items[i].ID)
		}
		return withNext(map[string]any{"type": "google_calendar_events", "events": page.Items}, page.Next), ids, nil
	case "google.drive_search":
		if strings.TrimSpace(p.Q) == "" {
			return nil, nil, badGoogleParams{"q is required"}
		}
		ctx, cancel := context.WithTimeout(ctx, GoogleCallTimeout)
		defer cancel()
		page, err := api.DriveSearch(ctx, p.Q, p.Page)
		if err != nil {
			return nil, nil, err
		}
		ids := make([]string, 0, len(page.Items))
		for i := range page.Items {
			page.Items[i].Name = redactText(page.Items[i].Name)
			ids = append(ids, page.Items[i].ID)
		}
		return withNext(map[string]any{"type": "google_drive_files", "files": page.Items}, page.Next), ids, nil
	case "google.drive_read":
		if p.ID == "" {
			return nil, nil, badGoogleParams{"id is required"}
		}
		if p.Offset < 0 {
			return nil, nil, badGoogleParams{"offset must not be negative"}
		}
		ctx, cancel := context.WithTimeout(ctx, GoogleCallTimeout)
		defer cancel()
		f, err := api.DriveRead(ctx, p.ID, p.Offset, p.Limit)
		if err != nil {
			return nil, nil, err
		}
		return map[string]any{
			"type": "google_drive_file", "id": f.ID, "name": redactText(f.Name), "mime": f.Mime,
			"offset": f.Offset, "data": redactText(f.Data), "eof": f.EOF,
		}, []string{p.ID}, nil
	case "google.gmail_search":
		if strings.TrimSpace(p.Q) == "" {
			return nil, nil, badGoogleParams{"q is required"}
		}
		ctx, cancel := context.WithTimeout(ctx, GoogleCallTimeout)
		defer cancel()
		page, err := api.GmailSearch(ctx, p.Q, p.Page)
		if err != nil {
			return nil, nil, err
		}
		ids := make([]string, 0, len(page.Items))
		for i := range page.Items {
			t := &page.Items[i]
			t.Subject, t.From, t.Snippet = redactText(t.Subject), redactText(t.From), redactText(t.Snippet)
			ids = append(ids, t.ID)
		}
		return withNext(map[string]any{"type": "google_gmail_threads", "threads": page.Items}, page.Next), ids, nil
	case "google.gmail_thread":
		if p.ID == "" {
			return nil, nil, badGoogleParams{"id is required"}
		}
		ctx, cancel := context.WithTimeout(ctx, GoogleCallTimeout)
		defer cancel()
		th, err := api.GmailThread(ctx, p.ID)
		if err != nil {
			return nil, nil, err
		}
		for i := range th.Messages {
			m := &th.Messages[i]
			m.From, m.To, m.Subject, m.Text = redactText(m.From), redactText(m.To), redactText(m.Subject), redactText(m.Text)
		}
		return map[string]any{"type": "google_gmail_thread", "id": th.ID, "messages": th.Messages, "truncated": th.Truncated}, []string{p.ID}, nil
	}
	return nil, nil, badGoogleParams{"unknown method " + method}
}

func withNext(m map[string]any, next string) map[string]any {
	if next != "" {
		m["next"] = next
	}
	return m
}
