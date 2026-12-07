package google

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Client is the operator's OAuth client (a Desktop app in Google Cloud).
type Client struct{ ID, Secret string }

type clientFile struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"` //nolint:gosec // G117: the stored OAuth client
}

// ParseClient accepts Google's downloaded JSON ({"installed":{…}}) or
// {"client_id","client_secret"}. Both fields are required.
func ParseClient(raw []byte) (Client, error) {
	var doc struct {
		clientFile
		Installed *clientFile `json:"installed"`
		Web       *clientFile `json:"web"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Client{}, errors.New("google client: not JSON")
	}
	f := doc.clientFile
	switch {
	case doc.Installed != nil:
		f = *doc.Installed
	case doc.Web != nil:
		f = *doc.Web
	}
	c := Client{ID: strings.TrimSpace(f.ClientID), Secret: strings.TrimSpace(f.ClientSecret)}
	if c.ID == "" || c.Secret == "" {
		return Client{}, errors.New("google client: needs client_id and client_secret")
	}
	return c, nil
}

// SaveClient writes the client mode 0600.
func SaveClient(path string, c Client) error {
	if c.ID == "" || c.Secret == "" {
		return errors.New("google client: needs client_id and client_secret")
	}
	return writeJSON(path, clientFile{ClientID: c.ID, ClientSecret: c.Secret})
}

// LoadClient reads the client. A missing file wraps ErrUnconfigured.
func LoadClient(path string) (Client, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Client{}, fmt.Errorf("no google client: %w", ErrUnconfigured)
	}
	if err != nil {
		return Client{}, fmt.Errorf("read google client: %w", err)
	}
	return ParseClient(raw)
}

// Credentials is the stored login.
type Credentials struct {
	AccessToken  string    `json:"access_token"`  //nolint:gosec // G117: the credential store
	RefreshToken string    `json:"refresh_token"` //nolint:gosec // G117: the credential store
	ExpiresAt    time.Time `json:"expires_at"`
	Scopes       []string  `json:"scopes"` // short names
	Email        string    `json:"email"`
}

// Load reads the login. A missing file wraps ErrUnconfigured.
func Load(path string) (Credentials, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Credentials{}, fmt.Errorf("no google login: %w", ErrUnconfigured)
	}
	if err != nil {
		return Credentials{}, fmt.Errorf("read google login: %w", err)
	}
	var c Credentials
	if err := json.Unmarshal(raw, &c); err != nil {
		return Credentials{}, errors.New("read google login: bad file")
	}
	return c, nil
}

// Store writes the login mode 0600.
func Store(path string, c Credentials) error {
	if c.Scopes == nil {
		c.Scopes = []string{}
	}
	return writeJSON(path, c)
}

// writeJSON writes v mode 0600 to a temporary file and renames it over path,
// so a reader never sees half a file.
func writeJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".google-*.tmp")
	if err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	return nil
}
