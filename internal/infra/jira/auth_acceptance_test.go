package jira_test

// Acceptance tests for the jira-cli design (piece J1). Do not edit.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/infra/jira"
)

const accToken = "ATATT-acceptance-secret-0123456789"

func accAuth(kind, site string) jira.Auth {
	a := jira.Auth{Kind: kind, Site: site, Email: "dev@example.com", Token: accToken}
	if kind == jira.KindScoped {
		a.CloudID = "cloud-123"
	}
	return a
}

// accGateway points jira.APIGateway at url for the test.
func accGateway(t *testing.T, url string) {
	t.Helper()
	prev := jira.APIGateway
	jira.APIGateway = url
	t.Cleanup(func() { jira.APIGateway = prev })
}

func TestAuthStoreLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jira-auth.json")
	want := accAuth(jira.KindScoped, "https://example.atlassian.net")
	want.ExpiresAt = time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	want.CheckedAt = time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	if err := jira.StoreAuth(path, want); err != nil {
		t.Fatalf("StoreAuth: %v", err)
	}
	got, err := jira.LoadAuth(path)
	if err != nil {
		t.Fatalf("LoadAuth: %v", err)
	}
	if got.Kind != want.Kind || got.Site != want.Site || got.Email != want.Email ||
		got.CloudID != want.CloudID || got.Token != want.Token ||
		!got.ExpiresAt.Equal(want.ExpiresAt) || !got.CheckedAt.Equal(want.CheckedAt) {
		t.Fatalf("round trip = %+v, want %+v", got, want)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("file is not JSON: %v", err)
	}
	for _, k := range []string{"kind", "site", "email", "cloud_id", "token", "expires_at", "checked_at"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("file lacks key %q: %s", k, raw)
		}
	}
}

func TestAuthStoreModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "home", ".aiman")
	path := filepath.Join(dir, "jira-auth.json")
	if err := jira.StoreAuth(path, accAuth(jira.KindClassic, "https://example.atlassian.net")); err != nil {
		t.Fatalf("StoreAuth: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %v, want 0600", fi.Mode().Perm())
	}
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v, want 0700", di.Mode().Perm())
	}
	// A second store replaces the file and leaves no temporary file behind.
	if err := jira.StoreAuth(path, accAuth(jira.KindScoped, "https://example.atlassian.net")); err != nil {
		t.Fatalf("second StoreAuth: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		names := []string{}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("dir holds %v, want only jira-auth.json", names)
	}
}

func TestAuthLoadMissingIsNotExist(t *testing.T) {
	_, err := jira.LoadAuth(filepath.Join(t.TempDir(), "jira-auth.json"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("LoadAuth of a missing file = %v, want os.ErrNotExist", err)
	}
}

func TestAuthStoreRefusesBadAuthWithoutToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jira-auth.json")
	cases := map[string]jira.Auth{
		"bad kind":         {Kind: "oauth", Site: "https://e.atlassian.net", Email: "e@x", Token: accToken},
		"scoped no cloud":  {Kind: jira.KindScoped, Site: "https://e.atlassian.net", Email: "e@x", Token: accToken},
		"no email":         {Kind: jira.KindClassic, Site: "https://e.atlassian.net", Token: accToken},
		"token whitespace": {Kind: jira.KindClassic, Site: "https://e.atlassian.net", Email: "e@x", Token: accToken + " x"},
	}
	for name, a := range cases {
		err := jira.StoreAuth(path, a)
		if err == nil {
			t.Errorf("%s: StoreAuth accepted %+v", name, a)
			continue
		}
		if strings.Contains(err.Error(), accToken) {
			t.Errorf("%s: error holds the token: %v", name, err)
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused store wrote the file")
	}
}

func TestAuthPathDefaultAndOverride(t *testing.T) {
	t.Setenv("AIMAN_JIRA_AUTH_FILE", "")
	if got := jira.AuthPath("/h/.aiman"); got != filepath.Join("/h/.aiman", "jira-auth.json") {
		t.Errorf("AuthPath = %q", got)
	}
	t.Setenv("AIMAN_JIRA_AUTH_FILE", "/elsewhere/j.json")
	if got := jira.AuthPath("/h/.aiman"); got != "/elsewhere/j.json" {
		t.Errorf("AuthPath with override = %q", got)
	}
}

func TestAuthNormalizeSite(t *testing.T) {
	ok := map[string]string{
		"example.atlassian.net":          "https://example.atlassian.net",
		"https://example.atlassian.net/": "https://example.atlassian.net",
		"http://127.0.0.1:8080":          "http://127.0.0.1:8080",
	}
	for in, want := range ok {
		got, err := jira.NormalizeSite(in)
		if err != nil || got != want {
			t.Errorf("NormalizeSite(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "http://example.atlassian.net", "https://example.atlassian.net/jira", "https://e.atlassian.net?x=1"} {
		if got, err := jira.NormalizeSite(bad); err == nil {
			t.Errorf("NormalizeSite(%q) = %q, want an error", bad, got)
		}
	}
}

func TestAuthBaseURL(t *testing.T) {
	accGateway(t, "https://gw.example")
	if got := accAuth(jira.KindScoped, "https://e.atlassian.net").BaseURL(); got != "https://gw.example/ex/jira/cloud-123" {
		t.Errorf("scoped BaseURL = %q", got)
	}
	if got := accAuth(jira.KindClassic, "https://e.atlassian.net").BaseURL(); got != "https://e.atlassian.net" {
		t.Errorf("classic BaseURL = %q", got)
	}
}

func TestAuthDiscoverCloudID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_edge/tenant_info" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("tenant_info sent credentials")
		}
		_, _ = w.Write([]byte(`{"cloudId":"abc-cloud-1"}`))
	}))
	defer srv.Close()
	id, err := jira.DiscoverCloudID(context.Background(), srv.Client(), srv.URL)
	if err != nil || id != "abc-cloud-1" {
		t.Fatalf("DiscoverCloudID = %q, %v", id, err)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusForbidden)
	}))
	defer bad.Close()
	if id, err := jira.DiscoverCloudID(context.Background(), bad.Client(), bad.URL); err == nil {
		t.Fatalf("DiscoverCloudID on a 403 = %q, want an error", id)
	}
}

func accWantBasic(t *testing.T, r *http.Request) {
	t.Helper()
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("dev@example.com:"+accToken))
	if got := r.Header.Get("Authorization"); got != want {
		t.Errorf("Authorization = %q, want Basic email:token", got)
	}
}

func TestAuthScopedClientUsesGatewayAndBasic(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		accWantBasic(t, r)
		_, _ = w.Write([]byte(`{"accountId":"557058:abc","displayName":"Dev","emailAddress":"dev@example.com"}`))
	}))
	defer srv.Close()
	accGateway(t, srv.URL)
	c, err := jira.NewClient(accAuth(jira.KindScoped, "https://example.atlassian.net"))
	if err != nil {
		t.Fatal(err)
	}
	u, err := c.Myself(context.Background())
	if err != nil {
		t.Fatalf("Myself: %v", err)
	}
	if path != "/ex/jira/cloud-123/rest/api/3/myself" {
		t.Errorf("path = %q, want /ex/jira/cloud-123/rest/api/3/myself", path)
	}
	if u.AccountID != "557058:abc" || u.DisplayName != "Dev" {
		t.Errorf("Myself = %+v", u)
	}
}

func TestAuthClassicClientUsesSite(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		accWantBasic(t, r)
		_, _ = w.Write([]byte(`{"accountId":"a1"}`))
	}))
	defer srv.Close()
	accGateway(t, "http://127.0.0.1:1") // must not be used
	c, err := jira.NewClient(accAuth(jira.KindClassic, srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Myself(context.Background()); err != nil {
		t.Fatalf("Myself: %v", err)
	}
	if path != "/rest/api/3/myself" {
		t.Errorf("path = %q, want /rest/api/3/myself", path)
	}
}

func TestAuthUnauthorizedNamesAuthSet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		// A body that echoes the credential must not reach the error.
		_, _ = w.Write([]byte(`{"errorMessages":["bad token ` + accToken + `"]}`))
	}))
	defer srv.Close()
	c, err := jira.NewClient(accAuth(jira.KindClassic, srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Myself(context.Background())
	if !errors.Is(err, jira.ErrUnauthorized) {
		t.Fatalf("401 error = %v, want ErrUnauthorized", err)
	}
	msg := err.Error()
	for _, want := range []string{"jira_unauthorized", "expiry", "revoked", "scope", "aiman jira auth set"} {
		if !strings.Contains(msg, want) {
			t.Errorf("401 text %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, accToken) {
		t.Errorf("401 text holds the token: %q", msg)
	}
}

func TestAuthAPIErrorNeverHoldsToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"errorMessages":["field x is wrong ` + accToken + `"],"errors":{"summary":"required"}}`))
	}))
	defer srv.Close()
	c, err := jira.NewClient(accAuth(jira.KindClassic, srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	err = c.Do(context.Background(), http.MethodPost, "/rest/api/3/issue", map[string]any{"fields": map[string]any{}}, nil)
	var apiErr *jira.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
		t.Fatalf("400 error = %v, want *APIError status 400", err)
	}
	if !strings.Contains(err.Error(), "field x is wrong") || !strings.Contains(err.Error(), "required") {
		t.Errorf("400 text %q lacks Jira's messages", err)
	}
	if strings.Contains(err.Error(), accToken) {
		t.Errorf("400 text holds the token: %q", err)
	}
}

// accHome makes a temp HOME with .aiman/config.yaml holding body.
func accHome(t *testing.T, body string) (home, cfgPath string) {
	t.Helper()
	t.Setenv("AIMAN_JIRA_AUTH_FILE", "")
	home = t.TempDir()
	dir := filepath.Join(home, ".aiman")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgPath = filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return home, cfgPath
}

const accHostYAML = `integrations:
  jira:
    url: https://example.atlassian.net
    email: dev@example.com
    api_token: ` + accToken + `
    issue_statuses:
      - In Progress
slack:
  writes: "off"
`

func TestMigrateFromConfigCopiesOnceAndRemovesToken(t *testing.T) {
	home, cfgPath := accHome(t, accHostYAML)
	cfg := jira.Config{URL: "https://example.atlassian.net", Email: "dev@example.com", APIToken: accToken}
	migrated, err := jira.MigrateFromConfig(home, cfg)
	if err != nil || !migrated {
		t.Fatalf("MigrateFromConfig = %v, %v; want true, nil", migrated, err)
	}
	authPath := filepath.Join(home, ".aiman", "jira-auth.json")
	a, err := jira.LoadAuth(authPath)
	if err != nil {
		t.Fatalf("LoadAuth: %v", err)
	}
	if a.Kind != jira.KindClassic || a.Site != "https://example.atlassian.net" || a.Email != "dev@example.com" || a.Token != accToken || a.CloudID != "" {
		t.Errorf("migrated auth = %+v", a)
	}
	if fi, _ := os.Stat(authPath); fi == nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("auth file mode wrong: %v", fi)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	if strings.Contains(body, accToken) || strings.Contains(body, "api_token") {
		t.Errorf("config still holds the token:\n%s", body)
	}
	for _, keep := range []string{"https://example.atlassian.net", "dev@example.com", "In Progress", "writes"} {
		if !strings.Contains(body, keep) {
			t.Errorf("config lost %q:\n%s", keep, body)
		}
	}
	if fi, _ := os.Stat(cfgPath); fi == nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("config mode wrong after migration: %v", fi)
	}

	// A second run (the next start) changes nothing.
	before, _ := os.ReadFile(authPath)
	migrated, err = jira.MigrateFromConfig(home, jira.Config{URL: "https://other.atlassian.net", Email: "x@y", APIToken: "other-token"})
	if err != nil || migrated {
		t.Fatalf("second MigrateFromConfig = %v, %v; want false, nil", migrated, err)
	}
	after, _ := os.ReadFile(authPath)
	if string(before) != string(after) {
		t.Errorf("second run rewrote the auth file")
	}
}

func TestMigrateFromConfigNoopWhenFileExists(t *testing.T) {
	home, cfgPath := accHome(t, accHostYAML)
	authPath := filepath.Join(home, ".aiman", "jira-auth.json")
	scoped := accAuth(jira.KindScoped, "https://example.atlassian.net")
	scoped.Token = "scoped-token-already-here"
	if err := jira.StoreAuth(authPath, scoped); err != nil {
		t.Fatal(err)
	}
	migrated, err := jira.MigrateFromConfig(home, jira.Config{URL: "https://example.atlassian.net", Email: "dev@example.com", APIToken: accToken})
	if err != nil || migrated {
		t.Fatalf("MigrateFromConfig = %v, %v; want false, nil", migrated, err)
	}
	a, err := jira.LoadAuth(authPath)
	if err != nil || a.Token != "scoped-token-already-here" || a.Kind != jira.KindScoped {
		t.Errorf("existing auth changed: %+v, %v", a, err)
	}
	raw, _ := os.ReadFile(cfgPath)
	if string(raw) != accHostYAML {
		t.Errorf("config changed although the auth file existed:\n%s", raw)
	}
}

func TestMigrateFromConfigNoTokenIsNoop(t *testing.T) {
	home, _ := accHome(t, "integrations:\n  jira:\n    url: https://example.atlassian.net\n")
	migrated, err := jira.MigrateFromConfig(home, jira.Config{URL: "https://example.atlassian.net"})
	if err != nil || migrated {
		t.Fatalf("MigrateFromConfig = %v, %v; want false, nil", migrated, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".aiman", "jira-auth.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an empty token wrote an auth file")
	}
}
