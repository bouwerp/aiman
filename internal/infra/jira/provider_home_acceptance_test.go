package jira_test

// Acceptance tests for the jira-cli design (piece J3). Do not edit.

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/jira"
)

const (
	jiraHomeFileToken = "ATATT-provider-file-secret-111"
	jiraHomeCfgToken  = "ATATT-provider-config-secret-222"
)

type jiraHomeHit struct {
	path, query, auth string
}

type jiraHomeServer struct {
	*httptest.Server
	mu   sync.Mutex
	hits []jiraHomeHit
}

func newJiraHomeServer(t *testing.T) *jiraHomeServer {
	t.Helper()
	s := &jiraHomeServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits = append(s.hits, jiraHomeHit{path: r.URL.Path, query: r.URL.RawQuery, auth: r.Header.Get("Authorization")})
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/rest/api/3/issue/") {
			_, _ = w.Write([]byte(`{"key":"PROJ-1","fields":{"summary":"one","status":{"name":"Dev Ready"},"issuetype":{"name":"Task"}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"issues":[{"key":"PROJ-1","fields":{"summary":"one","status":{"name":"Dev Ready"},"issuetype":{"name":"Task"}}}]}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *jiraHomeServer) taken() []jiraHomeHit {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]jiraHomeHit(nil), s.hits...)
}

func jiraHomeBasic(email, token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(email+":"+token))
}

// jiraHomeSetup makes a temp home with no auth file override and a config
// whose URL is cfgURL.
func jiraHomeSetup(t *testing.T, cfgURL string) (string, jira.Config) {
	t.Helper()
	t.Setenv("AIMAN_JIRA_AUTH_FILE", "")
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".aiman"), 0o700); err != nil {
		t.Fatal(err)
	}
	return home, jira.Config{
		URL:                     cfgURL,
		Email:                   "cfg@example.com",
		APIToken:                jiraHomeCfgToken,
		IssueStatuses:           []string{"Dev Ready"},
		AcceptanceCriteriaField: "customfield_10035",
	}
}

func jiraHomeAuthPath(home string) string {
	return filepath.Join(home, ".aiman", "jira-auth.json")
}

func jiraHomeExercise(t *testing.T, p *jira.Provider) {
	t.Helper()
	if p == nil {
		t.Fatal("provider is nil")
	}
	issues, err := p.SearchIssues(context.Background(), "")
	if err != nil {
		t.Fatalf("SearchIssues: %v", err)
	}
	if len(issues) != 1 || issues[0].Key != "PROJ-1" {
		t.Fatalf("issues = %+v", issues)
	}
	if _, err := p.GetIssue(context.Background(), "PROJ-1"); err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
}

func TestJiraProviderFromHomeClassicFile(t *testing.T) {
	fileSrv, cfgSrv := newJiraHomeServer(t), newJiraHomeServer(t)
	home, cfg := jiraHomeSetup(t, cfgSrv.URL)
	if err := jira.StoreAuth(jiraHomeAuthPath(home), jira.Auth{Kind: jira.KindClassic, Site: fileSrv.URL, Email: "file@example.com", Token: jiraHomeFileToken}); err != nil {
		t.Fatal(err)
	}
	p, err := jira.ProviderFromHome(home, cfg)
	if err != nil {
		t.Fatalf("ProviderFromHome: %v", err)
	}
	jiraHomeExercise(t, p)
	if hits := cfgSrv.taken(); len(hits) != 0 {
		t.Fatalf("config URL was used: %+v", hits)
	}
	hits := fileSrv.taken()
	if len(hits) != 2 {
		t.Fatalf("file site hits = %+v", hits)
	}
	for _, h := range hits {
		if h.auth != jiraHomeBasic("file@example.com", jiraHomeFileToken) {
			t.Errorf("%s: Authorization is not the file's credential", h.path)
		}
		if !strings.HasPrefix(h.path, "/rest/api/3/") {
			t.Errorf("classic path %q", h.path)
		}
	}
	// The config's statuses and acceptance field still shape the search.
	if q := hits[0].query; !strings.Contains(q, "Dev+Ready") && !strings.Contains(q, "Dev%20Ready") {
		t.Errorf("search query lacks the config's statuses: %s", q)
	}
	if !strings.Contains(hits[0].query, "customfield_10035") {
		t.Errorf("search query lacks the acceptance field: %s", hits[0].query)
	}
}

func TestJiraProviderFromHomeScopedFile(t *testing.T) {
	gw, cfgSrv := newJiraHomeServer(t), newJiraHomeServer(t)
	prev := jira.APIGateway
	jira.APIGateway = gw.URL
	t.Cleanup(func() { jira.APIGateway = prev })
	home, cfg := jiraHomeSetup(t, cfgSrv.URL)
	if err := jira.StoreAuth(jiraHomeAuthPath(home), jira.Auth{Kind: jira.KindScoped, Site: "https://example.atlassian.net", CloudID: "cloud-9", Email: "file@example.com", Token: jiraHomeFileToken}); err != nil {
		t.Fatal(err)
	}
	p, err := jira.ProviderFromHome(home, cfg)
	if err != nil {
		t.Fatalf("ProviderFromHome: %v", err)
	}
	jiraHomeExercise(t, p)
	if hits := cfgSrv.taken(); len(hits) != 0 {
		t.Fatalf("config URL was used: %+v", hits)
	}
	for _, h := range gw.taken() {
		if !strings.HasPrefix(h.path, "/ex/jira/cloud-9/rest/api/3/") {
			t.Errorf("scoped path %q does not go through the gateway", h.path)
		}
		if h.auth != jiraHomeBasic("file@example.com", jiraHomeFileToken) {
			t.Errorf("%s: Authorization is not the file's credential", h.path)
		}
	}
	if len(gw.taken()) != 2 {
		t.Fatalf("gateway hits = %+v", gw.taken())
	}
}

func TestJiraProviderFromHomeNoFile(t *testing.T) {
	cfgSrv := newJiraHomeServer(t)
	home, cfg := jiraHomeSetup(t, cfgSrv.URL)
	p, err := jira.ProviderFromHome(home, cfg)
	if err != nil {
		t.Fatalf("ProviderFromHome with no file: %v", err)
	}
	jiraHomeExercise(t, p)
	hits := cfgSrv.taken()
	if len(hits) != 2 {
		t.Fatalf("config URL hits = %+v", hits)
	}
	for _, h := range hits {
		if h.auth != jiraHomeBasic("cfg@example.com", jiraHomeCfgToken) {
			t.Errorf("%s: Authorization is not the config's credential", h.path)
		}
	}
}

func TestJiraProviderFromHomeBadFile(t *testing.T) {
	cfgSrv := newJiraHomeServer(t)
	home, cfg := jiraHomeSetup(t, cfgSrv.URL)
	bad := `{"kind":"scoped","site":"https://example.atlassian.net","email":"file@example.com","token":"` + jiraHomeFileToken + `"`
	if err := os.WriteFile(jiraHomeAuthPath(home), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := jira.ProviderFromHome(home, cfg)
	if err == nil {
		t.Fatal("a file that does not load gave no error")
	}
	for _, tok := range []string{jiraHomeFileToken, jiraHomeCfgToken} {
		if strings.Contains(err.Error(), tok) {
			t.Fatalf("error holds a token: %v", err)
		}
	}
	jiraHomeExercise(t, p)
	if len(cfgSrv.taken()) != 2 {
		t.Fatalf("the provider did not fall back to the config: %+v", cfgSrv.taken())
	}
}

func TestJiraAuthState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "jira-auth.json")
	if got := jira.AuthState(path); got != "missing" {
		t.Fatalf("no file: %q, want missing", got)
	}
	if err := jira.StoreAuth(path, jira.Auth{Kind: jira.KindScoped, Site: "https://example.atlassian.net", CloudID: "c", Email: "e@example.com", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	if got := jira.AuthState(path); got != "ok" {
		t.Fatalf("scoped file: %q, want ok", got)
	}
	if err := jira.StoreAuth(path, jira.Auth{Kind: jira.KindClassic, Site: "https://example.atlassian.net", Email: "e@example.com", Token: "tok"}); err != nil {
		t.Fatal(err)
	}
	if got := jira.AuthState(path); got != "classic" {
		t.Fatalf("classic file: %q, want classic", got)
	}
	for _, body := range []string{"{", `{"kind":"other","site":"https://x.atlassian.net","email":"e","token":"t"}`, `{"kind":"scoped","site":"https://x.atlassian.net","email":"e","token":"t"}`} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := jira.AuthState(path); got != "invalid" {
			t.Errorf("%s: %q, want invalid", body, got)
		}
	}
}
