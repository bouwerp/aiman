package jira

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// Token kinds stored in the auth file.
const (
	// KindScoped is a scoped API token; requests go through APIGateway.
	KindScoped = "scoped"
	// KindClassic is an unscoped API token; requests go to the site.
	KindClassic = "classic"
)

// AuthFileName is the auth file's name inside the aiman directory.
const AuthFileName = "jira-auth.json"

// authFileEnv overrides the auth file's path.
const authFileEnv = "AIMAN_JIRA_AUTH_FILE"

// Auth is this machine's Jira credential (~/.aiman/jira-auth.json). It is
// never pushed between machines.
type Auth struct {
	Kind      string    `json:"kind"`
	Site      string    `json:"site"`
	Email     string    `json:"email"`
	CloudID   string    `json:"cloud_id"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	CheckedAt time.Time `json:"checked_at,omitzero"`
}

// AuthPath is the auth file under aimanDir, or $AIMAN_JIRA_AUTH_FILE.
func AuthPath(aimanDir string) string {
	if p := os.Getenv(authFileEnv); p != "" {
		return p
	}
	return filepath.Join(aimanDir, AuthFileName)
}

// Validate checks the fields. Its errors never hold the token.
func (a Auth) Validate() error {
	switch a.Kind {
	case KindScoped:
		if strings.TrimSpace(a.CloudID) == "" {
			return errors.New("jira auth: a scoped token needs a cloud id")
		}
	case KindClassic:
	default:
		return fmt.Errorf("jira auth: kind must be %s or %s", KindScoped, KindClassic)
	}
	if _, err := NormalizeSite(a.Site); err != nil {
		return err
	}
	if strings.TrimSpace(a.Email) == "" {
		return errors.New("jira auth: email is required")
	}
	if a.Token == "" {
		return errors.New("jira auth: token is required")
	}
	if strings.ContainsFunc(a.Token, unicode.IsSpace) {
		return errors.New("jira auth: token holds whitespace")
	}
	return nil
}

// LoadAuth reads the auth file. A missing file is os.ErrNotExist; a bad
// file's error never holds its bytes.
func LoadAuth(path string) (Auth, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Auth{}, err
	}
	var a Auth
	if err := json.Unmarshal(raw, &a); err != nil {
		return Auth{}, fmt.Errorf("jira auth: %s is not valid JSON", path)
	}
	if err := a.Validate(); err != nil {
		return Auth{}, fmt.Errorf("%s: %w", path, err)
	}
	return a, nil
}

// StoreAuth validates a and writes it to path atomically with mode 0600,
// creating the directory with mode 0700 when it is missing.
func StoreAuth(path string, a Auth) error {
	site, err := NormalizeSite(a.Site)
	if err != nil {
		return err
	}
	a.Site = site
	if err := a.Validate(); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return errors.New("jira auth: cannot encode the auth file")
	}
	return writeFileAtomic(path, append(raw, '\n'))
}

// writeFileAtomic writes data to a 0600 temporary file beside path and
// renames it over path.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// NormalizeSite turns a site into scheme://host with no path. A bare host
// gets https; http is allowed only for a loopback host.
func NormalizeSite(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("jira site is empty")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("jira site %q is not a URL", raw)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("jira site %q must be scheme and host only", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !loopbackHost(u.Hostname()) {
			return "", fmt.Errorf("jira site %q must use https", raw)
		}
	default:
		return "", fmt.Errorf("jira site %q must use https", raw)
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}

func loopbackHost(h string) bool {
	switch strings.ToLower(h) {
	case "127.0.0.1", "::1", "localhost":
		return true
	}
	return false
}

// DiscoverCloudID asks the site's public tenant_info for its cloud id. It
// sends no credentials.
func DiscoverCloudID(ctx context.Context, hc *http.Client, site string) (string, error) {
	base, err := NormalizeSite(site)
	if err != nil {
		return "", err
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/_edge/tenant_info", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("tenant_info: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("tenant_info answered %d", resp.StatusCode)
	}
	var v struct {
		CloudID string `json:"cloudId"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&v); err != nil {
		return "", errors.New("tenant_info answer is not JSON")
	}
	if strings.TrimSpace(v.CloudID) == "" {
		return "", errors.New("tenant_info gave no cloud id")
	}
	return v.CloudID, nil
}

// AuthState reads the auth file at path without the network: "ok" for a
// valid scoped token, "classic" for a valid classic one, "missing" when there
// is no file and "invalid" for anything else.
func AuthState(path string) string {
	a, err := LoadAuth(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "missing"
	case err != nil:
		return "invalid"
	case a.Kind == KindScoped:
		return "ok"
	default:
		return "classic"
	}
}
