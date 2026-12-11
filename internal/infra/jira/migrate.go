package jira

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// MigrateFromConfig moves the host config's integrations.jira.api_token into
// the auth file as a classic token, then removes the key from config.yaml.
// It does nothing when cfg has no token or the auth file already exists.
// Its errors never hold the token.
func MigrateFromConfig(home string, cfg Config) (bool, error) {
	if cfg.APIToken == "" {
		return false, nil
	}
	dir := filepath.Join(home, ".aiman")
	path := AuthPath(dir)
	if _, err := os.Stat(path); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("jira migrate: %s: %w", path, err)
	}
	site, err := NormalizeSite(cfg.URL)
	if err != nil {
		return false, fmt.Errorf("jira migrate: %w", err)
	}
	a := Auth{Kind: KindClassic, Site: site, Email: cfg.Email, Token: cfg.APIToken}
	if err := StoreAuth(path, a); err != nil {
		return false, fmt.Errorf("jira migrate: %w", err)
	}
	if err := removeConfigToken(filepath.Join(dir, "config.yaml")); err != nil {
		return false, fmt.Errorf("jira migrate: the auth file is written, but %w", err)
	}
	return true, nil
}

// removeConfigToken deletes integrations.jira.api_token from the YAML file,
// keeping every other key. A missing file or key changes nothing.
func removeConfigToken(path string) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot read %s", path)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("%s is not valid YAML", path)
	}
	if len(doc.Content) == 0 {
		return nil
	}
	jira := mappingValue(mappingValue(doc.Content[0], "integrations"), "jira")
	if !deleteMappingKey(jira, "api_token") {
		return nil
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return fmt.Errorf("cannot encode %s", path)
	}
	if err := enc.Close(); err != nil {
		return fmt.Errorf("cannot encode %s", path)
	}
	if err := writeFileAtomic(path, buf.Bytes()); err != nil {
		return fmt.Errorf("cannot write %s: %w", path, err)
	}
	return nil
}

// mappingValue returns the value node of key in a mapping node, or nil.
func mappingValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// deleteMappingKey removes key and its value from a mapping node.
func deleteMappingKey(m *yaml.Node, key string) bool {
	if m == nil || m.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
			return true
		}
	}
	return false
}
