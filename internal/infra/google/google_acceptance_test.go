//go:build acceptance_p4a

// Acceptance tests for intel-feed P4a (docs/specs/intel-feed.md §7.1-7.2). Do not edit: the piece's child must make them pass.

package google_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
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
	"sync/atomic"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/infra/google"
)

var gT0 = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

const (
	meetScopeURL  = "https://www.googleapis.com/auth/meetings.space.readonly"
	gmailScopeURL = "https://www.googleapis.com/auth/gmail.readonly"
)

// fakeGoogle is one httptest server for the token, userinfo and API
// endpoints. The package's endpoint variables point at it for the test.
type fakeGoogle struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	forms    []url.Values
	refresh  atomic.Int32
	refuse   bool // refresh_token grants answer invalid_grant
	api      http.HandlerFunc
	gotAuth  []string
	granted  string // the scope string of a code exchange
	newToken string
}

func newFakeGoogle(t *testing.T) *fakeGoogle {
	t.Helper()
	f := &fakeGoogle{t: t, newToken: "ya29.new", granted: "openid email " + meetScopeURL}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	prev := [5]string{google.AuthorizeBase, google.TokenURL, google.UserInfoURL, google.APIBase, google.MeetBase}
	google.TokenURL = f.srv.URL + "/token"
	google.UserInfoURL = f.srv.URL + "/userinfo"
	google.APIBase = f.srv.URL
	google.MeetBase = f.srv.URL
	t.Cleanup(func() {
		google.AuthorizeBase, google.TokenURL, google.UserInfoURL, google.APIBase, google.MeetBase = prev[0], prev[1], prev[2], prev[3], prev[4]
	})
	return f
}

func (f *fakeGoogle) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/token":
		if r.Method != http.MethodPost {
			f.t.Errorf("token endpoint got %s", r.Method)
		}
		body, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(body))
		f.mu.Lock()
		f.forms = append(f.forms, form)
		f.mu.Unlock()
		switch form.Get("grant_type") {
		case "refresh_token":
			if f.refuse {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`)
				return
			}
			n := f.refresh.Add(1)
			_, _ = fmt.Fprintf(w, `{"access_token":"ya29.r%d","expires_in":3599,"scope":"openid email %s","token_type":"Bearer"}`, n, meetScopeURL)
		case "authorization_code":
			_, _ = fmt.Fprintf(w, `{"access_token":%q,"refresh_token":"1//refresh","expires_in":3599,"scope":%q,"token_type":"Bearer","id_token":"x.y.z"}`, f.newToken, f.granted)
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"unsupported_grant_type"}`)
		}
	case "/userinfo":
		if r.Header.Get("Authorization") != "Bearer "+f.newToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"sub":"1","email":"ana@example.com","email_verified":true}`)
	default:
		f.mu.Lock()
		f.gotAuth = append(f.gotAuth, r.Header.Get("Authorization"))
		api := f.api
		f.mu.Unlock()
		if api == nil {
			http.NotFound(w, r)
			return
		}
		api(w, r)
	}
}

func (f *fakeGoogle) formsWith(grant string) []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []url.Values
	for _, v := range f.forms {
		if v.Get("grant_type") == grant {
			out = append(out, v)
		}
	}
	return out
}

func writeFiles(t *testing.T, creds google.Credentials) (clientPath, credPath string) {
	t.Helper()
	dir := t.TempDir()
	clientPath = filepath.Join(dir, "google-client.json")
	credPath = filepath.Join(dir, "google-oauth.json")
	if err := google.SaveClient(clientPath, google.Client{ID: "cid.apps.googleusercontent.com", Secret: "csecret"}); err != nil {
		t.Fatal(err)
	}
	if err := google.Store(credPath, creds); err != nil {
		t.Fatal(err)
	}
	return clientPath, credPath
}

func TestGoogleConstants(t *testing.T) {
	if google.ListenAddr != "127.0.0.1:43128" || google.RedirectPath != "/google/callback" {
		t.Fatalf("ListenAddr %q RedirectPath %q", google.ListenAddr, google.RedirectPath)
	}
	if !slices.Equal(google.DefaultScopes, []string{"meet", "calendar"}) {
		t.Fatalf("DefaultScopes = %v", google.DefaultScopes)
	}
	for k, v := range map[string]string{
		"meet": meetScopeURL, "calendar": "https://www.googleapis.com/auth/calendar.events.readonly",
		"drive": "https://www.googleapis.com/auth/drive.readonly", "gmail": gmailScopeURL,
	} {
		if google.ScopeURL[k] != v {
			t.Errorf("ScopeURL[%s] = %q", k, google.ScopeURL[k])
		}
	}
	if got := (&google.ScopeError{Scope: "drive"}).Error(); got != "google login lacks the drive scope; run aiman google auth login --scopes drive" {
		t.Fatalf("ScopeError text = %q", got)
	}
}

func TestGoogleParseClient(t *testing.T) {
	for name, raw := range map[string]string{
		"downloaded": `{"installed":{"client_id":"cid.apps.googleusercontent.com","project_id":"p","auth_uri":"https://accounts.google.com/o/oauth2/auth","client_secret":"csecret","redirect_uris":["http://localhost"]}}`,
		"flat":       `{"client_id":"cid.apps.googleusercontent.com","client_secret":"csecret"}`,
	} {
		c, err := google.ParseClient([]byte(raw))
		if err != nil || c.ID != "cid.apps.googleusercontent.com" || c.Secret != "csecret" {
			t.Errorf("%s: %+v %v", name, c, err)
		}
	}
	for _, bad := range []string{``, `not json`, `{}`, `{"client_id":"only-id"}`, `{"installed":{"client_secret":"s"}}`} {
		if _, err := google.ParseClient([]byte(bad)); err == nil {
			t.Errorf("ParseClient(%q) accepted", bad)
		}
	}
}

func TestGoogleFilesRoundTripAndMode(t *testing.T) {
	dir := t.TempDir()
	cp, kp := filepath.Join(dir, "google-client.json"), filepath.Join(dir, "google-oauth.json")
	if _, err := google.LoadClient(cp); !errors.Is(err, google.ErrUnconfigured) {
		t.Fatalf("LoadClient of a missing file: %v, want ErrUnconfigured", err)
	}
	if _, err := google.Load(kp); !errors.Is(err, google.ErrUnconfigured) {
		t.Fatalf("Load of a missing file: %v, want ErrUnconfigured", err)
	}
	c := google.Client{ID: "cid", Secret: "csecret"}
	if err := google.SaveClient(cp, c); err != nil {
		t.Fatal(err)
	}
	creds := google.Credentials{AccessToken: "ya29.a", RefreshToken: "1//r", ExpiresAt: gT0, Scopes: []string{"meet", "calendar"}, Email: "ana@example.com"}
	if err := google.Store(kp, creds); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{cp, kp} {
		info, err := os.Stat(p)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode %v %v, want 0600", p, info.Mode().Perm(), err)
		}
	}
	gotC, err := google.LoadClient(cp)
	if err != nil || gotC != c {
		t.Fatalf("LoadClient = %+v %v", gotC, err)
	}
	got, err := google.Load(kp)
	if err != nil || got.AccessToken != "ya29.a" || got.RefreshToken != "1//r" || !got.ExpiresAt.Equal(gT0) ||
		!slices.Equal(got.Scopes, []string{"meet", "calendar"}) || got.Email != "ana@example.com" {
		t.Fatalf("Load = %+v %v", got, err)
	}
	var onDisk map[string]any
	raw, _ := os.ReadFile(kp)
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"access_token", "refresh_token", "expires_at", "scopes", "email"} {
		if _, ok := onDisk[k]; !ok {
			t.Errorf("google-oauth.json lacks %q: %s", k, raw)
		}
	}
}

func TestGoogleFileTokensRefresh(t *testing.T) {
	f := newFakeGoogle(t)
	now := gT0
	clock := func() time.Time { return now }

	cp, kp := writeFiles(t, google.Credentials{AccessToken: "ya29.fresh", RefreshToken: "1//keep", ExpiresAt: gT0.Add(time.Hour), Scopes: []string{"meet"}, Email: "ana@example.com"})
	ft := &google.FileTokens{Path: kp, ClientPath: cp, HTTP: f.srv.Client(), Now: clock}
	tok, err := ft.Token(context.Background())
	if err != nil || tok != "ya29.fresh" || f.refresh.Load() != 0 {
		t.Fatalf("a fresh token refreshed: %q %v (%d refreshes)", tok, err, f.refresh.Load())
	}

	// Four minutes before expiry is inside the five-minute margin.
	now = gT0.Add(56 * time.Minute)
	tok, err = ft.Token(context.Background())
	if err != nil || tok != "ya29.r1" {
		t.Fatalf("refresh: %q %v", tok, err)
	}
	forms := f.formsWith("refresh_token")
	if len(forms) != 1 || forms[0].Get("refresh_token") != "1//keep" || forms[0].Get("client_id") != "cid.apps.googleusercontent.com" || forms[0].Get("client_secret") != "csecret" {
		t.Fatalf("refresh form %v", forms)
	}
	got, err := google.Load(kp)
	if err != nil || got.AccessToken != "ya29.r1" || got.RefreshToken != "1//keep" || got.Email != "ana@example.com" ||
		!got.ExpiresAt.Equal(now.Add(3599*time.Second)) {
		t.Fatalf("stored after refresh: %+v %v", got, err)
	}

	// Several clients at once: the lock and the re-read give one refresh.
	now = now.Add(58 * time.Minute)
	var wg sync.WaitGroup
	toks := make([]string, 6)
	for i := range toks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			other := &google.FileTokens{Path: kp, ClientPath: cp, HTTP: f.srv.Client(), Now: clock}
			toks[i], _ = other.Token(context.Background())
		}()
	}
	wg.Wait()
	if f.refresh.Load() != 2 {
		t.Fatalf("concurrent clients refreshed %d times in all, want 2", f.refresh.Load())
	}
	for _, tk := range toks {
		if tk != "ya29.r2" {
			t.Fatalf("tokens %v, want every client on ya29.r2", toks)
		}
	}
}

func TestGoogleFileTokensRefusedRefresh(t *testing.T) {
	f := newFakeGoogle(t)
	f.refuse = true
	cp, kp := writeFiles(t, google.Credentials{AccessToken: "ya29.old", RefreshToken: "1//gone", ExpiresAt: gT0, Scopes: []string{"meet"}})
	ft := &google.FileTokens{Path: kp, ClientPath: cp, HTTP: f.srv.Client(), Now: func() time.Time { return gT0.Add(time.Hour) }}
	_, err := ft.Token(context.Background())
	if !errors.Is(err, google.ErrUnconfigured) {
		t.Fatalf("refused refresh: %v, want ErrUnconfigured", err)
	}
	if strings.Contains(err.Error(), "1//gone") || strings.Contains(err.Error(), "csecret") {
		t.Fatalf("error leaks a secret: %v", err)
	}
	ft2 := &google.FileTokens{Path: filepath.Join(t.TempDir(), "none.json"), ClientPath: cp, HTTP: f.srv.Client()}
	if _, err := ft2.Token(context.Background()); !errors.Is(err, google.ErrUnconfigured) {
		t.Fatalf("no login file: %v, want ErrUnconfigured", err)
	}
}

func TestGoogleLoginPKCE(t *testing.T) {
	f := newFakeGoogle(t)
	f.granted = "openid https://www.googleapis.com/auth/userinfo.email " + meetScopeURL + " " + gmailScopeURL
	ctx := context.Background()
	c := google.Client{ID: "cid.apps.googleusercontent.com", Secret: "csecret"}
	l, err := google.StartLogin(ctx, c, []string{"meet", "gmail"}, "127.0.0.1:0", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if l.ExpiresAt().Before(time.Now().Add(50*time.Second)) || l.ExpiresAt().After(time.Now().Add(70*time.Second)) {
		t.Fatalf("ExpiresAt %v is not about a minute away", l.ExpiresAt())
	}
	u, err := url.Parse(l.URL())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(l.URL(), google.AuthorizeBase+"?") {
		t.Fatalf("consent URL %q does not start with AuthorizeBase", l.URL())
	}
	q := u.Query()
	for k, v := range map[string]string{
		"client_id": c.ID, "response_type": "code", "code_challenge_method": "S256",
		"access_type": "offline", "prompt": "consent",
	} {
		if q.Get(k) != v {
			t.Errorf("consent URL %s = %q, want %q", k, q.Get(k), v)
		}
	}
	if q.Get("client_secret") != "" {
		t.Fatal("client secret in the consent URL")
	}
	scopes := strings.Fields(q.Get("scope"))
	for _, want := range []string{"openid", "email", meetScopeURL, gmailScopeURL} {
		if !slices.Contains(scopes, want) {
			t.Errorf("scope %q missing from %v", want, scopes)
		}
	}
	if slices.Contains(scopes, google.ScopeURL["calendar"]) {
		t.Errorf("calendar asked although not requested: %v", scopes)
	}
	redirect, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || redirect.Scheme != "http" || redirect.Hostname() != "127.0.0.1" || redirect.Port() == "0" || redirect.Port() == "" || redirect.Path != google.RedirectPath {
		t.Fatalf("redirect_uri = %q", q.Get("redirect_uri"))
	}
	state, challenge := q.Get("state"), q.Get("code_challenge")
	if state == "" || challenge == "" {
		t.Fatalf("state %q challenge %q", state, challenge)
	}

	// A wrong state is refused and the login keeps waiting.
	resp, err := http.Get(q.Get("redirect_uri") + "?state=wrong&code=evil")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode < 400 {
		t.Fatalf("callback with a wrong state answered %d", resp.StatusCode)
	}
	if len(f.formsWith("authorization_code")) != 0 {
		t.Fatal("a wrong state exchanged a code")
	}

	resp, err = http.Get(q.Get("redirect_uri") + "?state=" + url.QueryEscape(state) + "&code=4%2Fgood")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("callback answered %d", resp.StatusCode)
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	creds, err := l.Wait(wctx)
	if err != nil {
		t.Fatal(err)
	}
	forms := f.formsWith("authorization_code")
	if len(forms) != 1 {
		t.Fatalf("code exchanges = %d", len(forms))
	}
	form := forms[0]
	sum := sha256.Sum256([]byte(form.Get("code_verifier")))
	if base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
		t.Fatal("code_verifier does not match the S256 challenge")
	}
	if form.Get("code") != "4/good" || form.Get("redirect_uri") != q.Get("redirect_uri") || form.Get("client_id") != c.ID || form.Get("client_secret") != "csecret" {
		t.Fatalf("exchange form %v", form)
	}
	if creds.AccessToken != "ya29.new" || creds.RefreshToken != "1//refresh" || creds.Email != "ana@example.com" || creds.ExpiresAt.Before(time.Now().Add(50*time.Minute)) {
		t.Fatalf("credentials %+v", creds)
	}
	got := slices.Clone(creds.Scopes)
	slices.Sort(got)
	if !slices.Equal(got, []string{"gmail", "meet"}) {
		t.Fatalf("Scopes = %v, want the short names meet and gmail", creds.Scopes)
	}

	// The listener is gone once the login ended.
	listenerGone(t, q.Get("redirect_uri"))
}

func listenerGone(t *testing.T, redirect string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := http.Get(redirect)
		if err != nil {
			return
		}
		resp.Body.Close()
		if time.Now().After(deadline) {
			t.Fatal("the login listener still answers after the login ended")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestGoogleLoginExpires(t *testing.T) {
	newFakeGoogle(t)
	l, err := google.StartLogin(context.Background(), google.Client{ID: "cid", Secret: "s"}, google.DefaultScopes, "127.0.0.1:0", 200*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := l.Wait(ctx); err == nil {
		t.Fatal("Wait returned no error after the login timed out")
	}
	u, _ := url.Parse(l.URL())
	listenerGone(t, u.Query().Get("redirect_uri"))
}

type staticTokens string

func (s staticTokens) Token(context.Context) (string, error) { return string(s), nil }

func TestGoogleAPIErrorsAndPaging(t *testing.T) {
	f := newFakeGoogle(t)
	api := google.NewAPI(staticTokens("ya29.api"), f.srv.Client())
	ctx := context.Background()

	f.api = func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v2/conferenceRecords"):
			if r.URL.Query().Get("pageToken") != "p1" {
				t.Errorf("pageToken = %q", r.URL.Query().Get("pageToken"))
			}
			_, _ = io.WriteString(w, `{"conferenceRecords":[{"name":"conferenceRecords/abc","startTime":"2026-12-07T09:00:00Z","endTime":"2026-12-07T09:15:00Z","space":"spaces/xyz"}],"nextPageToken":"p2"}`)
		case strings.HasPrefix(r.URL.Path, "/v2/spaces/"):
			_, _ = io.WriteString(w, `{"name":"spaces/xyz","meetingCode":"abc-defg-hij"}`)
		default:
			http.NotFound(w, r)
		}
	}
	page, err := api.MeetRecords(ctx, gT0.Add(-24*time.Hour), "p1")
	if err != nil {
		t.Fatal(err)
	}
	if page.Next != "p2" || len(page.Items) != 1 {
		t.Fatalf("page %+v", page)
	}
	var rec map[string]any
	raw, _ := json.Marshal(page.Items[0])
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec["name"] != "conferenceRecords/abc" || rec["space"] != "spaces/xyz" || rec["start"] == nil || rec["end"] == nil {
		t.Fatalf("record JSON %s", raw)
	}
	if mc, ok := rec["meeting_code"]; ok && mc != "abc-defg-hij" && mc != "" {
		t.Fatalf("meeting_code %v", mc)
	}
	f.mu.Lock()
	auth := slices.Clone(f.gotAuth)
	f.mu.Unlock()
	if len(auth) == 0 || auth[0] != "Bearer ya29.api" {
		t.Fatalf("Authorization headers %v", auth)
	}

	f.api = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="https://accounts.google.com/", error="insufficient_scope", scope="`+gmailScopeURL+`"`)
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":{"code":403,"message":"Request had insufficient authentication scopes.","status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT","domain":"googleapis.com"}]}}`)
	}
	_, err = api.GmailSearch(ctx, "from:bo", "")
	var se *google.ScopeError
	if !errors.As(err, &se) || se.Scope != "gmail" {
		t.Fatalf("403 insufficient scope: %v, want *ScopeError{gmail}", err)
	}

	f.api = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"code":500,"message":"Backend Error","status":"INTERNAL"}}`)
	}
	_, err = api.CalendarEvents(ctx, gT0, gT0.Add(time.Hour), "", "")
	var ae *google.APIError
	if !errors.As(err, &ae) || ae.Status != 500 || !strings.Contains(ae.Message, "Backend Error") {
		t.Fatalf("500: %v, want *APIError{500}", err)
	}
	if errors.As(err, &se) {
		t.Fatal("a 500 is not a scope error")
	}
}
