package config

import (
	"fmt"
	"net/url"
	"regexp"
)

// LocalModel is one local OpenAI-compatible endpoint (llama.cpp, vLLM,
// Ollama) that serve writes into Pi, OpenCode and Qwen Code.
type LocalModel struct {
	Name      string `yaml:"name"`
	BaseURL   string `yaml:"base_url"`
	APIKeyEnv string `yaml:"api_key_env,omitempty"`
	// Lean nil means on.
	Lean *bool `yaml:"lean,omitempty"`
	// Models empty means serve discovers them from the endpoint.
	Models []LocalModelEntry `yaml:"models,omitempty"`
}

// LocalModelEntry is one model a LocalModel serves.
type LocalModelEntry struct {
	ID      string `yaml:"id" json:"id"`
	Name    string `yaml:"name,omitempty" json:"name,omitempty"`
	Context int    `yaml:"context,omitempty" json:"context,omitempty"`
	Output  int    `yaml:"output,omitempty" json:"output,omitempty"`
}

// LeanOn reports whether OpenCode trims its prompt for this provider.
func (m LocalModel) LeanOn() bool { return m.Lean == nil || *m.Lean }

// ProviderKey is the key aiman owns in the agents' provider maps.
func (m LocalModel) ProviderKey() string { return "aiman-" + m.Name }

var localModelName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

// ValidateLocalModels drops each entry with a bad name or base URL and
// returns one error per dropped entry. A name used twice keeps the first.
func ValidateLocalModels(in []LocalModel) (kept []LocalModel, errs []error) {
	seen := map[string]bool{}
	for i, m := range in {
		if !localModelName.MatchString(m.Name) {
			errs = append(errs, fmt.Errorf("local_models[%d]: name %q must match %s", i, m.Name, localModelName))
			continue
		}
		u, err := url.Parse(m.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, fmt.Errorf("local_models[%d] %s: base_url must be an http or https URL", i, m.Name))
			continue
		}
		if seen[m.Name] {
			errs = append(errs, fmt.Errorf("local_models[%d] %s: name used twice", i, m.Name))
			continue
		}
		seen[m.Name] = true
		kept = append(kept, m)
	}
	return kept, errs
}

// LocalModelsFor returns the local_models block of the first remote whose
// host is host, in config order.
func (c *Config) LocalModelsFor(host string) []LocalModel {
	if c == nil {
		return nil
	}
	for _, r := range c.Remotes {
		if r.Host == host {
			return r.LocalModels
		}
	}
	return nil
}
