package config

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// ResourcesFile is the host's own resources settings, beside config.yaml.
// Serve writes it on the operator's first resources.settings_set; from then
// on it is the source of truth and a pushed resources block is ignored.
const ResourcesFile = "resources.yaml"

// HostResourcesPath is ~/.aiman/resources.yaml under home.
func HostResourcesPath(home string) string {
	return filepath.Join(home, DirName, ResourcesFile)
}

// HostResourcesStore reads and changes ~/.aiman/resources.yaml under Home.
type HostResourcesStore struct{ Home string }

// Load reads the host file. The bool reports whether it exists; a missing
// file is the zero value and no error.
func (s HostResourcesStore) Load() (ResourcesConfig, bool, error) {
	var r ResourcesConfig
	path := HostResourcesPath(s.Home)
	b, err := os.ReadFile(path) //nolint:gosec // G304: fixed file under the host's home
	if os.IsNotExist(err) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	if err := yaml.Unmarshal(b, &r); err != nil {
		return r, true, fmt.Errorf("%s: %w", path, err)
	}
	return r, true, nil
}

// Update reads the file, runs fn and writes the result (0600, through a
// temporary file and a rename) while it holds the flock
// ~/.aiman/resources.yaml.lock. An error from fn writes nothing.
func (s HostResourcesStore) Update(fn func(*ResourcesConfig) error) (ResourcesConfig, error) {
	path := HostResourcesPath(s.Home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return ResourcesConfig{}, err
	}
	unlock, err := lockArtifactsFile(path + ".lock")
	if err != nil {
		return ResourcesConfig{}, err
	}
	defer unlock()
	r, _, err := s.Load()
	if err != nil {
		return ResourcesConfig{}, err
	}
	if err := fn(&r); err != nil {
		return ResourcesConfig{}, err
	}
	b, err := yaml.Marshal(r)
	if err != nil {
		return ResourcesConfig{}, err
	}
	if err := writeFileAtomic(path, ".resources-*.yaml", b); err != nil {
		return ResourcesConfig{}, err
	}
	return r, nil
}

func writeFileAtomic(path, pattern string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), pattern)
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
