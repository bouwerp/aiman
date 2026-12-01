package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// LocalModelsFile is the host's own local-models settings beside config.yaml.
// Only serve writes it; a config push never touches this file.
const LocalModelsFile = "local-models.yaml"

// ErrInvalidURL refuses a base URL that is not a plain http(s) endpoint.
var ErrInvalidURL = errors.New("invalid local model URL")

// HostEndpoint is one local OpenAI-compatible endpoint the host owns.
type HostEndpoint struct {
	ID        string            `yaml:"id" json:"id"`             // stable; provider key "aiman-"+ID
	Name      string            `yaml:"name" json:"name"`         // display, renamable
	BaseURL   string            `yaml:"base_url" json:"base_url"` // canonical
	Kind      string            `yaml:"kind" json:"kind"`         // llamacpp | ollama | lmstudio | vllm | openai
	Source    string            `yaml:"source" json:"source"`     // detected | manual | imported
	Enabled   bool              `yaml:"enabled" json:"enabled"`
	Lean      bool              `yaml:"lean" json:"lean"`
	KeyRef    string            `yaml:"key_ref,omitempty" json:"key_ref,omitempty"`
	Models    []LocalModelEntry `yaml:"models,omitempty" json:"models,omitempty"`     // operator override
	Observed  []LocalModelEntry `yaml:"observed,omitempty" json:"observed,omitempty"` // last good discovery
	Reachable bool              `yaml:"reachable" json:"reachable"`
}

// HostLocalModels is the on-disk host store for local model endpoints.
type HostLocalModels struct {
	Rev        int            `yaml:"rev"`
	Endpoints  []HostEndpoint `yaml:"endpoints"`
	Suppressed []string       `yaml:"suppressed,omitempty"` // canonical URLs
	Imported   []string       `yaml:"imported,omitempty"`   // canonical URLs imported from a pushed block
}

var (
	hostEndpointID = localModelName
	keyRefPattern  = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
)

// HostLocalModelsPath is ~/.aiman/local-models.yaml under home.
func HostLocalModelsPath(home string) string {
	return filepath.Join(home, DirName, LocalModelsFile)
}

// LoadHostLocalModels reads the host store. A missing file is the zero value
// and no error.
func LoadHostLocalModels(home string) (HostLocalModels, error) {
	var h HostLocalModels
	b, err := os.ReadFile(HostLocalModelsPath(home))
	if os.IsNotExist(err) {
		return h, nil
	}
	if err != nil {
		return h, err
	}
	if err := yaml.Unmarshal(b, &h); err != nil {
		return h, fmt.Errorf("%s: %w", HostLocalModelsPath(home), err)
	}
	return h, nil
}

// SaveHostLocalModels writes the host store, mode 0600, through a temporary
// file and a rename.
func SaveHostLocalModels(home string, h HostLocalModels) error {
	path := HostLocalModelsPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := yaml.Marshal(h)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".local-models-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// CanonicalBaseURL normalises a local model base URL: http or https only,
// lower-case scheme and host, port kept, trailing slash dropped. Userinfo, a
// query or a fragment is refused.
func CanonicalBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ErrInvalidURL
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", ErrInvalidURL
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", ErrInvalidURL
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", ErrInvalidURL
	}
	host := u.Hostname()
	if host == "" {
		return "", ErrInvalidURL
	}
	host = strings.ToLower(host)
	if port := u.Port(); port != "" {
		host = net.JoinHostPort(host, port)
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	out := &url.URL{Scheme: scheme, Host: host, Path: path}
	return out.String(), nil
}

// ValidKeyRef reports whether s is an environment variable name for a key
// reference (^ [A-Z_][A-Z0-9_]{0,63} $).
func ValidKeyRef(s string) bool {
	return keyRefPattern.MatchString(s)
}

// ValidHostEndpointID reports whether s is a stable endpoint id.
func ValidHostEndpointID(s string) bool {
	return hostEndpointID.MatchString(s)
}

// LocalModel turns the endpoint into a LocalModel block for Apply. Name is
// the ID (provider key aiman-<ID>). Models are the operator override when
// set, else the last Observed list.
func (e HostEndpoint) LocalModel() LocalModel {
	models := e.Models
	if len(models) == 0 {
		models = e.Observed
	}
	lean := e.Lean
	return LocalModel{
		Name:      e.ID,
		BaseURL:   e.BaseURL,
		APIKeyEnv: e.KeyRef,
		Lean:      &lean,
		Models:    models,
	}
}
