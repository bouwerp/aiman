package secretstore

// Acceptance tests for docs/specs/SHARE.md piece S. Do not edit.

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func newStore(t *testing.T) (*Store, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	s := New(filepath.Join(t.TempDir(), "secrets"))
	s.Now = func() time.Time { return now }
	return s, &now
}

func TestValidName(t *testing.T) {
	for _, ok := range []string{"GH_TOKEN", "A", "NPM_TOKEN_2", "X" + string(make([]byte, 0))} {
		if err := ValidName(ok); err != nil {
			t.Errorf("ValidName(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "gh_token", "1TOKEN", "GH-TOKEN", "PATH", "HOME", "SHELL", "USER", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "AIMAN_ID", "TMPDIR", "A234567890123456789012345678901234567890123456789012345678901234X"} {
		if err := ValidName(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("ValidName(%q) = %v, want ErrInvalid", bad, err)
		}
	}
}

func TestSetGetListDelete(t *testing.T) {
	s, _ := newStore(t)
	m, err := s.Set("s1", "GH_TOKEN", []byte("ghp_abcdefghijklmnop"), 0, "tui")
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "GH_TOKEN" || m.Bytes != 20 || m.By != "tui" || !m.ExpiresAt.IsZero() {
		t.Fatalf("meta %+v", m)
	}
	v, got, err := s.Get("s1", "GH_TOKEN")
	if err != nil || string(v) != "ghp_abcdefghijklmnop" || got.Name != "GH_TOKEN" {
		t.Fatalf("get %q %+v %v", v, got, err)
	}
	if _, err := s.Set("s1", "A_KEY", []byte("short"), time.Hour, "phone"); err != nil {
		t.Fatal(err)
	}
	list, err := s.List("s1")
	if err != nil || len(list) != 2 || list[0].Name != "A_KEY" || list[1].Name != "GH_TOKEN" {
		t.Fatalf("list %+v %v", list, err)
	}
	if list, _ := s.List("nobody"); len(list) != 0 {
		t.Fatalf("missing session listed %+v", list)
	}
	if _, _, err := s.Get("s2", "GH_TOKEN"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other session got %v", err)
	}
	if err := s.Delete("s1", "GH_TOKEN"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get("s1", "GH_TOKEN"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete %v", err)
	}
	if err := s.Delete("s1", "GH_TOKEN"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete %v", err)
	}
}

func TestSetRefusesBadInput(t *testing.T) {
	s, _ := newStore(t)
	cases := map[string]func() error{
		"empty value": func() error { _, err := s.Set("s1", "K", nil, 0, "cli"); return err },
		"too big":     func() error { _, err := s.Set("s1", "K", make([]byte, 64<<10+1), 0, "cli"); return err },
		"bad name":    func() error { _, err := s.Set("s1", "PATH", []byte("x"), 0, "cli"); return err },
		"bad session": func() error { _, err := s.Set("../x", "K", []byte("x"), 0, "cli"); return err },
		"slash id":    func() error { _, err := s.Set("a/b", "K", []byte("x"), 0, "cli"); return err },
	}
	for name, f := range cases {
		if err := f(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if _, err := s.Set("s1", "K", make([]byte, 64<<10), 0, "cli"); err != nil {
		t.Fatalf("64 KiB exactly: %v", err)
	}
}

func TestFilesArePrivate(t *testing.T) {
	s, _ := newStore(t)
	if _, err := s.Set("s1", "GH_TOKEN", []byte("ghp_abcdefghijklmnop"), 0, "cli"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.Root, "s1")
	fi, err := os.Stat(dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v %v", fi.Mode().Perm(), err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) == 0 {
		t.Fatal("nothing written")
	}
	for _, e := range entries {
		info, _ := e.Info()
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v, want 0600", e.Name(), info.Mode().Perm())
		}
	}
}

func TestExpiryAndSweep(t *testing.T) {
	s, now := newStore(t)
	if _, err := s.Set("s1", "SHORT_LIVED", []byte("value-12345"), time.Hour, "cli"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Set("s1", "KEEP", []byte("keep-value-1"), 0, "cli"); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(2 * time.Hour)
	if _, _, err := s.Get("s1", "SHORT_LIVED"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired get %v", err)
	}
	if list, _ := s.List("s1"); len(list) != 1 || list[0].Name != "KEEP" {
		t.Fatalf("list after expiry %+v", list)
	}
	if slices.Contains(s.Values(), "value-12345") {
		t.Fatal("an expired value is still in Values")
	}
	n, err := s.Sweep()
	if err != nil || n != 1 {
		t.Fatalf("sweep %d %v", n, err)
	}
}

func TestValuesAndDrop(t *testing.T) {
	s, _ := newStore(t)
	s.Set("s1", "LONG_ONE", []byte("abcdefgh"), 0, "cli")
	s.Set("s1", "SHORT", []byte("abcdefg"), 0, "cli")
	s.Set("s2", "OTHER", []byte("zyxwvutsrq"), 0, "cli")
	v := s.Values()
	if !slices.Contains(v, "abcdefgh") || !slices.Contains(v, "zyxwvutsrq") || slices.Contains(v, "abcdefg") {
		t.Fatalf("values %q", v)
	}
	if err := s.Drop("s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Root, "s1")); !os.IsNotExist(err) {
		t.Fatalf("dir after drop: %v", err)
	}
	if slices.Contains(s.Values(), "abcdefgh") {
		t.Fatal("dropped value still listed")
	}
}
