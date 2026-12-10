package config

// Acceptance tests for the host-resources design (piece P1). Do not edit.
//
// Contract: HostResourcesPath(home) is ~/.aiman/resources.yaml.
// HostResourcesStore{Home}.Load() returns the stored ResourcesConfig and
// whether the file exists; Update(fn) applies fn under the flock
// <file>.lock and writes the file 0600 through a temp file and a rename. An
// error from fn writes nothing.

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestHostResourcesStoreRoundTrip(t *testing.T) {
	home := t.TempDir()
	st := HostResourcesStore{Home: home}
	if _, exists, err := st.Load(); err != nil || exists {
		t.Fatalf("empty home: exists=%v err=%v", exists, err)
	}
	if _, err := st.Update(func(*ResourcesConfig) error { return errors.New("no") }); err == nil {
		t.Fatal("fn error not returned")
	}
	if _, err := os.Stat(HostResourcesPath(home)); !os.IsNotExist(err) {
		t.Fatalf("a failed update wrote the file: %v", err)
	}
	_, err := st.Update(func(c *ResourcesConfig) error {
		c.Session.MemoryHigh, c.Session.MemoryMax = "12G", "20G"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, exists, err := st.Load()
	if err != nil || !exists || got.Session.MemoryHigh != "12G" || got.Session.MemoryMax != "20G" {
		t.Fatalf("load: %+v exists=%v err=%v", got, exists, err)
	}
	if HostResourcesPath(home) != filepath.Join(home, ".aiman", "resources.yaml") {
		t.Fatalf("path %s", HostResourcesPath(home))
	}
	fi, err := os.Stat(HostResourcesPath(home))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v %v", fi, err)
	}
}
