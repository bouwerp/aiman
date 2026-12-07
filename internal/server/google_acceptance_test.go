//go:build acceptance_p4a

// Acceptance tests for intel-feed P4a (docs/specs/intel-feed.md §7.3). Do not edit: the piece's child must make them pass.

package server

// Seam (settled in §16 of the spec): serve wires Google with
//
//	type GoogleOptions struct {
//		Home string           // the files of §7.1 live under Home/.aiman
//		HTTP *http.Client     // nil is http.DefaultClient
//		Addr string           // login listener; empty is google.ListenAddr
//		Now  func() time.Time // nil is time.Now
//	}
//	func (s *Server) SetGoogle(o GoogleOptions)
//
// Endpoints come from the google package variables, which these tests point
// at a fake. Without SetGoogle every google.* method answers unavailable.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/google"
)

const gMeetScope = "https://www.googleapis.com/auth/meetings.space.readonly"

type googleFake struct {
	srv    *httptest.Server
	mu     sync.Mutex
	api    http.HandlerFunc
	refuse bool
}

func (f *googleFake) setAPI(h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.api = h
}

func newGoogleFake(t *testing.T) *googleFake {
	t.Helper()
	f := &googleFake{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			body, _ := io.ReadAll(r.Body)
			form, _ := url.ParseQuery(string(body))
			f.mu.Lock()
			refuse := f.refuse
			f.mu.Unlock()
			switch {
			case form.Get("grant_type") == "authorization_code" && form.Get("code") == "4/good":
				_, _ = fmt.Fprintf(w, `{"access_token":"ya29.login","refresh_token":"1//login","expires_in":3599,"scope":"openid email %s https://www.googleapis.com/auth/drive.readonly","token_type":"Bearer"}`, gMeetScope)
			case form.Get("grant_type") == "refresh_token" && !refuse:
				_, _ = fmt.Fprintf(w, `{"access_token":"ya29.refreshed","expires_in":3599,"scope":"openid email %s","token_type":"Bearer"}`, gMeetScope)
			default:
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			}
		case "/userinfo":
			_, _ = io.WriteString(w, `{"sub":"1","email":"ana@example.com"}`)
		default:
			f.mu.Lock()
			api := f.api
			f.mu.Unlock()
			if api == nil {
				http.NotFound(w, r)
				return
			}
			api(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	prev := [4]string{google.TokenURL, google.UserInfoURL, google.APIBase, google.MeetBase}
	google.TokenURL = f.srv.URL + "/token"
	google.UserInfoURL = f.srv.URL + "/userinfo"
	google.APIBase = f.srv.URL
	google.MeetBase = f.srv.URL
	t.Cleanup(func() {
		google.TokenURL, google.UserInfoURL, google.APIBase, google.MeetBase = prev[0], prev[1], prev[2], prev[3]
	})
	return f
}

type googleRig struct {
	srv  *Server
	fake *googleFake
	home string
}

func (g googleRig) file(name string) string { return filepath.Join(g.home, ".aiman", name) }

// newGoogleRig is a serve with session s1 and Google wired to a fake.
func newGoogleRig(t *testing.T) googleRig {
	t.Helper()
	srv, _, _ := todoServer(t, todoSession("s1"))
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".aiman"), 0o700); err != nil {
		t.Fatal(err)
	}
	fake := newGoogleFake(t)
	srv.SetGoogle(GoogleOptions{Home: home, HTTP: fake.srv.Client(), Addr: "127.0.0.1:0"})
	return googleRig{srv: srv, fake: fake, home: home}
}

// loggedIn writes a client and a login whose token is good for an hour.
func (g googleRig) loggedIn(t *testing.T, expires time.Time) {
	t.Helper()
	if err := google.SaveClient(g.file("google-client.json"), google.Client{ID: "cid.apps.googleusercontent.com", Secret: "csecret"}); err != nil {
		t.Fatal(err)
	}
	if err := google.Store(g.file("google-oauth.json"), google.Credentials{
		AccessToken: "ya29.good", RefreshToken: "1//r", ExpiresAt: expires, Scopes: []string{"meet", "calendar"}, Email: "ana@example.com",
	}); err != nil {
		t.Fatal(err)
	}
}

type googleStatus struct {
	Type     string   `json:"type"`
	Client   bool     `json:"client"`
	LoggedIn bool     `json:"logged_in"`
	Email    string   `json:"email"`
	Scopes   []string `json:"scopes"`
	Login    *struct {
		State string `json:"state"`
		Error string `json:"error"`
	} `json:"login"`
}

func gErrData(t *testing.T, resp Response) map[string]any {
	t.Helper()
	if resp.Error == nil {
		t.Fatal("no error")
	}
	raw, err := json.Marshal(resp.Error.Data)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m
}

func gWantCode(t *testing.T, resp Response, code string) {
	t.Helper()
	if resp.Error == nil || resp.Error.Code != code {
		t.Fatalf("got %+v, want code %s", resp.Error, code)
	}
}

func TestGoogleUnwiredIsUnavailable(t *testing.T) {
	srv, _, _ := todoServer(t, todoSession("s1"))
	gWantCode(t, rpc(t, srv, "", "google.status", map[string]any{}), CodeUnavailable)
}

func TestGoogleOperatorMethodsRefuseSessions(t *testing.T) {
	g := newGoogleRig(t)
	for method, params := range map[string]map[string]any{
		"google.client_set": {"client": 42}, // bad params: the caller is checked first
		"google.auth_start": {"scopes": "not-a-list"},
		"google.logout":     {},
	} {
		gWantCode(t, rpc(t, g.srv, "s1", method, params), CodeNeedsOperator)
	}
	if _, err := os.Stat(g.file("google-client.json")); !os.IsNotExist(err) {
		t.Fatal("a refused client_set wrote the client file")
	}
}

func TestGoogleUnconfigured(t *testing.T) {
	g := newGoogleRig(t)
	for _, caller := range []string{"", "s1"} {
		var st googleStatus
		rpcOK(t, g.srv, caller, "google.status", map[string]any{}, &st)
		if st.Type != "google_status" || st.Client || st.LoggedIn || st.Login != nil {
			t.Fatalf("fresh status (%q): %+v", caller, st)
		}
	}
	for _, m := range []string{"google.meet_list", "google.calendar_list"} {
		gWantCode(t, rpc(t, g.srv, "s1", m, map[string]any{}), "google_unconfigured")
	}
	gWantCode(t, rpc(t, g.srv, "", "google.auth_start", map[string]any{}), "google_unconfigured") // no client yet
}

func TestGoogleClientSetAndLogin(t *testing.T) {
	g := newGoogleRig(t)
	gWantCode(t, rpc(t, g.srv, "", "google.client_set", map[string]any{"client": "not json"}), CodeInvalidParams)

	var cl struct {
		Type     string `json:"type"`
		ClientID string `json:"client_id"`
	}
	rpcOK(t, g.srv, "", "google.client_set", map[string]any{
		"client": `{"installed":{"client_id":"cid.apps.googleusercontent.com","client_secret":"csecret","redirect_uris":["http://localhost"]}}`,
	}, &cl)
	if cl.Type != "google_client" || cl.ClientID != "cid.apps.googleusercontent.com" {
		t.Fatalf("client_set answer %+v", cl)
	}
	info, err := os.Stat(g.file("google-client.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("client file: %v %v", info, err)
	}
	var st googleStatus
	rpcOK(t, g.srv, "", "google.status", map[string]any{}, &st)
	if !st.Client || st.LoggedIn {
		t.Fatalf("status after client_set %+v", st)
	}

	gWantCode(t, rpc(t, g.srv, "", "google.auth_start", map[string]any{"scopes": []string{"fax"}}), CodeInvalidParams)

	var auth struct {
		Type      string `json:"type"`
		URL       string `json:"url"`
		ExpiresAt string `json:"expires_at"`
	}
	rpcOK(t, g.srv, "", "google.auth_start", map[string]any{"scopes": []string{"meet", "drive"}}, &auth)
	if auth.Type != "google_auth" || !strings.HasPrefix(auth.URL, google.AuthorizeBase+"?") || auth.ExpiresAt == "" {
		t.Fatalf("auth_start answer %+v", auth)
	}
	var again struct {
		URL string `json:"url"`
	}
	rpcOK(t, g.srv, "", "google.auth_start", map[string]any{}, &again)
	if again.URL != auth.URL {
		t.Fatal("auth_start while a login is pending must return that login's URL")
	}
	rpcOK(t, g.srv, "", "google.status", map[string]any{}, &st)
	if st.Login == nil || st.Login.State != "pending" {
		t.Fatalf("status during the login %+v", st)
	}

	u, _ := url.Parse(auth.URL)
	q := u.Query()
	resp, err := http.Get(q.Get("redirect_uri") + "?state=" + url.QueryEscape(q.Get("state")) + "&code=4%2Fgood")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		rpcOK(t, g.srv, "", "google.status", map[string]any{}, &st)
		if st.Login != nil && st.Login.State != "pending" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st.Login == nil || st.Login.State != "done" || !st.LoggedIn || st.Email != "ana@example.com" {
		t.Fatalf("status after the callback %+v", st)
	}
	if !slices.Contains(st.Scopes, "meet") || !slices.Contains(st.Scopes, "drive") || slices.Contains(st.Scopes, "openid") {
		t.Fatalf("status scopes %v, want short names", st.Scopes)
	}
	info, err = os.Stat(g.file("google-oauth.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("login file: %v %v", info, err)
	}
	creds, err := google.Load(g.file("google-oauth.json"))
	if err != nil || creds.RefreshToken != "1//login" {
		t.Fatalf("stored login %+v %v", creds, err)
	}
	raw, _ := json.Marshal(st)
	if strings.Contains(string(raw), "ya29") || strings.Contains(string(raw), "1//login") || strings.Contains(string(raw), "csecret") {
		t.Fatalf("status leaks a secret: %s", raw)
	}
}

func meetRecords(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasPrefix(r.URL.Path, "/v2/conferenceRecords"):
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"conferenceRecords":[{"name":"conferenceRecords/abc","startTime":"2026-12-07T09:00:00Z","endTime":"2026-12-07T09:15:00Z","space":"spaces/xyz"}],"nextPageToken":"p2"}`)
	case strings.HasPrefix(r.URL.Path, "/v2/spaces/"):
		_, _ = io.WriteString(w, `{"name":"spaces/xyz","meetingCode":"abc-defg-hij"}`)
	default:
		http.NotFound(w, r)
	}
}

func googleReads(t *testing.T, g googleRig, ledger string) []map[string]any {
	t.Helper()
	lister, ok := g.srv.repo.(sessionEventLister)
	if !ok {
		t.Fatal("repository has no ledger")
	}
	rows, err := lister.ListSessionEvents(context.Background(), ledger, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, r := range rows {
		if string(r.Kind) != "google.read" {
			continue
		}
		var p map[string]any
		if err := json.Unmarshal(r.Payload, &p); err != nil {
			t.Fatal(err)
		}
		p["_raw"] = string(r.Payload)
		out = append(out, p)
	}
	return out
}

func TestGoogleReadsRecordLedger(t *testing.T) {
	g := newGoogleRig(t)
	g.loggedIn(t, time.Now().Add(time.Hour))
	g.fake.setAPI(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/calendar/v3/") {
			_, _ = io.WriteString(w, `{"items":[{"id":"ev1","summary":"Secret roadmap ghp_abcdefghijklmnopqrstuvwxyz0123456789","start":{"dateTime":"2026-12-07T09:00:00Z"},"end":{"dateTime":"2026-12-07T09:30:00Z"},"htmlLink":"https://calendar.google.com/event?eid=1"}]}`)
			return
		}
		meetRecords(w, r)
	})

	var recs struct {
		Type    string `json:"type"`
		Records []struct {
			Name  string `json:"name"`
			Space string `json:"space"`
		} `json:"records"`
		Next string `json:"next"`
	}
	rpcOK(t, g.srv, "s1", "google.meet_list", map[string]any{"since": "2026-12-06T00:00:00Z"}, &recs)
	if recs.Type != "google_meet_records" || len(recs.Records) != 1 || recs.Records[0].Name != "conferenceRecords/abc" || recs.Next != "p2" {
		t.Fatalf("meet_list %+v", recs)
	}
	rows := googleReads(t, g, "s1")
	if len(rows) != 1 || rows[0]["method"] != "google.meet_list" {
		t.Fatalf("s1 ledger google.read rows %v", rows)
	}
	if b, _ := rows[0]["bytes"].(float64); b <= 0 {
		t.Fatalf("google.read bytes %v", rows[0]["bytes"])
	}
	if !strings.Contains(rows[0]["_raw"].(string), "conferenceRecords/abc") {
		t.Fatalf("google.read ids lack the record: %v", rows[0]["_raw"])
	}

	var cal struct {
		Type   string `json:"type"`
		Events []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"events"`
	}
	rpcOK(t, g.srv, "", "google.calendar_list", map[string]any{}, &cal)
	if cal.Type != "google_calendar_events" || len(cal.Events) != 1 || cal.Events[0].ID != "ev1" {
		t.Fatalf("calendar_list %+v", cal)
	}
	if strings.Contains(cal.Events[0].Title, "ghp_abcdefghijklmnopqrstuvwxyz0123456789") || !strings.Contains(cal.Events[0].Title, "Secret roadmap") {
		t.Fatalf("title not redacted: %q", cal.Events[0].Title)
	}
	op := googleReads(t, g, domain.GoogleLedger)
	if len(op) != 1 || op[0]["method"] != "google.calendar_list" || strings.Contains(op[0]["_raw"].(string), "roadmap") {
		t.Fatalf("operator google.read rows %v (content must never be recorded)", op)
	}
}

func TestGoogleErrorCodes(t *testing.T) {
	g := newGoogleRig(t)
	g.loggedIn(t, time.Now().Add(time.Hour))
	gWantCode(t, rpc(t, g.srv, "s1", "google.meet_transcript", map[string]any{}), CodeInvalidParams) // no record
	gWantCode(t, rpc(t, g.srv, "s1", "google.drive_read", map[string]any{}), CodeInvalidParams)      // no id

	g.fake.setAPI(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="https://accounts.google.com/", error="insufficient_scope", scope="`+gMeetScope+`"`)
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"code":403,"message":"Request had insufficient authentication scopes.","status":"PERMISSION_DENIED","details":[{"reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT"}]}}`)
	})
	resp := rpc(t, g.srv, "s1", "google.meet_list", map[string]any{})
	gWantCode(t, resp, "google_scope")
	if d := gErrData(t, resp); d["scope"] != "meet" {
		t.Fatalf("google_scope data %v", d)
	}

	g.fake.setAPI(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"error":{"code":502,"message":"upstream"}}`)
	})
	resp = rpc(t, g.srv, "s1", "google.meet_list", map[string]any{})
	gWantCode(t, resp, "google_api")
	if d := gErrData(t, resp); d["status"] != float64(502) {
		t.Fatalf("google_api data %v", d)
	}

	// An expired token whose refresh Google refuses.
	g.loggedIn(t, time.Now().Add(-time.Hour))
	g.fake.mu.Lock()
	g.fake.refuse = true
	g.fake.mu.Unlock()
	g.fake.setAPI(meetRecords)
	gWantCode(t, rpc(t, g.srv, "s1", "google.meet_list", map[string]any{}), "google_unconfigured")

}

func TestGoogleRefreshThroughServe(t *testing.T) {
	g := newGoogleRig(t)
	g.loggedIn(t, time.Now().Add(2*time.Minute)) // inside the refresh margin
	var tokens []string
	var mu sync.Mutex
	g.fake.setAPI(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		tokens = append(tokens, r.Header.Get("Authorization"))
		mu.Unlock()
		meetRecords(w, r)
	})
	rpcOK(t, g.srv, "", "google.meet_list", map[string]any{}, nil)
	mu.Lock()
	defer mu.Unlock()
	if len(tokens) == 0 || tokens[0] != "Bearer ya29.refreshed" {
		t.Fatalf("API saw %v, want the refreshed token", tokens)
	}
	creds, err := google.Load(g.file("google-oauth.json"))
	if err != nil || creds.AccessToken != "ya29.refreshed" || creds.RefreshToken != "1//r" {
		t.Fatalf("stored after refresh %+v %v", creds, err)
	}
}

func TestGoogleLogout(t *testing.T) {
	g := newGoogleRig(t)
	g.loggedIn(t, time.Now().Add(time.Hour))
	var out struct {
		Type string `json:"type"`
	}
	rpcOK(t, g.srv, "", "google.logout", map[string]any{}, &out)
	if out.Type != "google_logout" {
		t.Fatalf("logout answer %+v", out)
	}
	if _, err := os.Stat(g.file("google-oauth.json")); !os.IsNotExist(err) {
		t.Fatalf("login file still there after logout: %v", err)
	}
	var st googleStatus
	rpcOK(t, g.srv, "", "google.status", map[string]any{}, &st)
	if st.LoggedIn || !st.Client {
		t.Fatalf("status after logout %+v, want the client kept and no login", st)
	}
	gWantCode(t, rpc(t, g.srv, "s1", "google.meet_list", map[string]any{}), "google_unconfigured")
}
