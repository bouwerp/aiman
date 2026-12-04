// Acceptance tests for docs/specs/ART-STYLE.md piece P (default sharing). Do not edit.

package config

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
)

// Seams this file requires:
//
//	ArtifactsConfig.ShareEmails      []string `yaml:"share_emails,omitempty"`
//	ArtifactsConfig.ShareDomains     []string `yaml:"share_domains,omitempty"`
//	ArtifactsConfig.ShareDesignPages *bool    `yaml:"share_design_pages,omitempty"` (nil is on)
//	func (a ArtifactsConfig) DesignPagesShared() bool
//	func MergeArtifactsSetup(old, setup ArtifactsConfig) ArtifactsConfig
//	type HostArtifactsStore struct{ Home string }
//	func (s HostArtifactsStore) Load() (ArtifactsConfig, error)
//	func (s HostArtifactsStore) Update(fn func(*ArtifactsConfig) error) (ArtifactsConfig, error)
//
// Update reads artifacts.yaml, runs fn and writes the result (0600) while it
// holds the flock ~/.aiman/artifacts.yaml.lock; an error from fn writes nothing.

func TestArtifactsDesignPagesShared(t *testing.T) {
	on, off := true, false
	tests := []struct {
		v    *bool
		want bool
	}{{nil, true}, {&on, true}, {&off, false}}
	for _, tt := range tests {
		if got := (ArtifactsConfig{ShareDesignPages: tt.v}).DesignPagesShared(); got != tt.want {
			t.Errorf("ShareDesignPages %v: got %v, want %v", tt.v, got, tt.want)
		}
	}
}

func TestHostArtifactsShareFieldsRoundTrip(t *testing.T) {
	home := t.TempDir()
	off := false
	want := ArtifactsConfig{
		Host: "aiman.fyi", AccountID: "acct", Bucket: "b",
		ShareEmails: []string{"a@x.com"}, ShareDomains: []string{"x.com"}, ShareDesignPages: &off,
	}
	if err := SaveHostArtifacts(home, want); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(HostArtifactsPath(home))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"share_emails:", "share_domains:", "share_design_pages:"} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("file lacks %q:\n%s", key, raw)
		}
	}
	fi, err := os.Stat(HostArtifactsPath(home))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode: %v %v", fi, err)
	}
	got, err := HostArtifacts(home, ArtifactsConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.ShareEmails, want.ShareEmails) || !slices.Equal(got.ShareDomains, want.ShareDomains) || got.DesignPagesShared() {
		t.Fatalf("round trip %+v", got)
	}
}

// aiman artifact setup loads the file, merges and saves: the share defaults
// survive, the setup fields are setup's.
func TestMergeArtifactsSetupKeepsShareFields(t *testing.T) {
	off := false
	old := ArtifactsConfig{
		Host: "old.example", AccountID: "old", Bucket: "old-b", Team: "old-team",
		ShareEmails: []string{"a@x.com"}, ShareDomains: []string{"x.com"}, ShareDesignPages: &off,
	}
	setup := ArtifactsConfig{
		Host: "aiman.fyi", AccountID: "acct", Bucket: "b", Owners: []string{"me@x.com"},
		Team: "team", IdentityProvider: "idp", Auth: ArtifactsAuthCFOAuth,
	}
	got := MergeArtifactsSetup(old, setup)
	if got.Host != "aiman.fyi" || got.AccountID != "acct" || got.Bucket != "b" || got.Team != "team" ||
		got.IdentityProvider != "idp" || got.Auth != ArtifactsAuthCFOAuth || !slices.Equal(got.Owners, setup.Owners) {
		t.Fatalf("setup fields not taken: %+v", got)
	}
	if !slices.Equal(got.ShareEmails, old.ShareEmails) || !slices.Equal(got.ShareDomains, old.ShareDomains) || got.DesignPagesShared() {
		t.Fatalf("share fields lost: %+v", got)
	}
}

func TestHostArtifactsStoreUpdate(t *testing.T) {
	home := t.TempDir()
	if err := SaveHostArtifacts(home, ArtifactsConfig{Host: "aiman.fyi", AccountID: "acct", Bucket: "b"}); err != nil {
		t.Fatal(err)
	}
	st := HostArtifactsStore{Home: home}

	// Concurrent updates each land: Update holds the lock across read and write.
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := st.Update(func(a *ArtifactsConfig) error {
				a.ShareEmails = append(a.ShareEmails, fmt.Sprintf("u%d@x.com", i))
				return nil
			}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.ShareEmails) != 20 || got.Host != "aiman.fyi" || got.Bucket != "b" {
		t.Fatalf("after updates: %+v", got)
	}
	fi, err := os.Stat(HostArtifactsPath(home))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode: %v %v", fi, err)
	}

	// An error from fn writes nothing.
	if _, err := st.Update(func(a *ArtifactsConfig) error {
		a.ShareEmails = nil
		return fmt.Errorf("refused")
	}); err == nil {
		t.Fatal("Update returned no error")
	}
	if again, _ := st.Load(); len(again.ShareEmails) != 20 {
		t.Fatalf("failed update wrote: %+v", again)
	}
}
