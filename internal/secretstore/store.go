// Package secretstore keeps write-only secrets per session under
// ~/.aiman/secrets/<session id>/: each secret is <NAME> (the value) and
// <NAME>.meta.json, both 0600 in a 0700 directory. Only serve reads values,
// and only to hand them to the session's own processes.
package secretstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	ErrNotFound = errors.New("secret not found")
	ErrInvalid  = errors.New("invalid secret")
)

// MaxValueBytes is the largest value Set accepts.
const MaxValueBytes = 64 << 10

// MinRedactBytes is the shortest value Values returns: shorter values would
// mask ordinary text.
const MinRedactBytes = 8

const metaSuffix = ".meta.json"

// Meta describes a secret without its value.
type Meta struct {
	Name      string    `json:"name"`
	Bytes     int       `json:"bytes"`
	SetAt     time.Time `json:"set_at"`
	ExpiresAt time.Time `json:"expires_at,omitempty"` // zero: until the session ends
	By        string    `json:"by"`                   // "tui", "phone", "cli"
}

func (m Meta) expired(now time.Time) bool {
	return !m.ExpiresAt.IsZero() && !now.Before(m.ExpiresAt)
}

// Store is the on-disk secret store.
type Store struct {
	Root string           // ~/.aiman/secrets
	Now  func() time.Time // nil is time.Now
}

// New returns a store rooted at root.
func New(root string) *Store { return &Store{Root: root} }

var nameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

var reservedNames = map[string]bool{
	"PATH": true, "HOME": true, "SHELL": true, "USER": true, "LOGNAME": true,
	"TMPDIR": true, "PWD": true, "IFS": true,
}

// ValidName accepts an environment-style name that cannot change how a
// command runs: ^[A-Z][A-Z0-9_]{0,63}$ and none of PATH, HOME, SHELL, USER,
// LOGNAME, TMPDIR, PWD, IFS, LD_*, DYLD_*, AIMAN_*.
func ValidName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("%w: name %q must match [A-Z][A-Z0-9_]{0,63}", ErrInvalid, name)
	}
	if reservedNames[name] || strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "DYLD_") || strings.HasPrefix(name, "AIMAN_") {
		return fmt.Errorf("%w: name %q is reserved", ErrInvalid, name)
	}
	return nil
}

func validSession(id string) error {
	if id == "" || id == "." || strings.Contains(id, "..") || strings.ContainsAny(id, `/\`) || strings.ContainsRune(id, 0) {
		return fmt.Errorf("%w: session id %q", ErrInvalid, id)
	}
	return nil
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Store) dir(sessionID string) string { return filepath.Join(s.Root, sessionID) }

// Set stores value as the session's secret name. ttl 0 keeps it until the
// session ends.
func (s *Store) Set(sessionID, name string, value []byte, ttl time.Duration, by string) (Meta, error) {
	if err := validSession(sessionID); err != nil {
		return Meta{}, err
	}
	if err := ValidName(name); err != nil {
		return Meta{}, err
	}
	if len(value) == 0 {
		return Meta{}, fmt.Errorf("%w: empty value", ErrInvalid)
	}
	if len(value) > MaxValueBytes {
		return Meta{}, fmt.Errorf("%w: value over %d bytes", ErrInvalid, MaxValueBytes)
	}
	if ttl < 0 {
		return Meta{}, fmt.Errorf("%w: negative ttl", ErrInvalid)
	}
	if err := os.MkdirAll(s.Root, 0o700); err != nil {
		return Meta{}, err
	}
	dir := s.dir(sessionID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Meta{}, err
	}
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: a directory needs its search bit
		return Meta{}, err
	}
	now := s.now().UTC()
	m := Meta{Name: name, Bytes: len(value), SetAt: now, By: by}
	if ttl > 0 {
		m.ExpiresAt = now.Add(ttl)
	}
	meta, err := json.Marshal(m)
	if err != nil {
		return Meta{}, err
	}
	if err := writePrivate(filepath.Join(dir, name), value); err != nil {
		return Meta{}, err
	}
	if err := writePrivate(filepath.Join(dir, name+metaSuffix), meta); err != nil {
		return Meta{}, err
	}
	return m, nil
}

// writePrivate writes data to path through a 0600 temp file and a rename.
func writePrivate(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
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
	return os.Rename(tmp, path)
}

func (s *Store) readMeta(sessionID, name string) (Meta, error) {
	b, err := os.ReadFile(filepath.Join(s.dir(sessionID), name+metaSuffix))
	if errors.Is(err, os.ErrNotExist) {
		return Meta{}, ErrNotFound
	}
	if err != nil {
		return Meta{}, err
	}
	var m Meta
	if err := json.Unmarshal(b, &m); err != nil {
		return Meta{}, fmt.Errorf("secret %s meta: %w", name, err)
	}
	return m, nil
}

// Get returns a live secret; a missing or expired one is ErrNotFound.
func (s *Store) Get(sessionID, name string) ([]byte, Meta, error) {
	if err := validSession(sessionID); err != nil {
		return nil, Meta{}, err
	}
	if err := ValidName(name); err != nil {
		return nil, Meta{}, ErrNotFound
	}
	m, err := s.readMeta(sessionID, name)
	if err != nil {
		return nil, Meta{}, err
	}
	if m.expired(s.now()) {
		return nil, Meta{}, ErrNotFound
	}
	v, err := os.ReadFile(filepath.Join(s.dir(sessionID), name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, Meta{}, ErrNotFound
	}
	if err != nil {
		return nil, Meta{}, err
	}
	return v, m, nil
}

// List returns the session's live secrets sorted by name; a missing session is
// empty.
func (s *Store) List(sessionID string) ([]Meta, error) {
	if err := validSession(sessionID); err != nil {
		return nil, err
	}
	all, err := s.metas(sessionID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := make([]Meta, 0, len(all))
	for _, m := range all {
		if !m.expired(now) {
			out = append(out, m)
		}
	}
	return out, nil
}

// metas reads every meta file of the session, expired ones included, sorted by
// name.
func (s *Store) metas(sessionID string) ([]Meta, error) {
	entries, err := os.ReadDir(s.dir(sessionID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Meta
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), metaSuffix)
		if !ok || e.IsDir() || ValidName(name) != nil {
			continue
		}
		m, err := s.readMeta(sessionID, name)
		if err != nil {
			continue
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Delete removes a secret; ErrNotFound when it is absent.
func (s *Store) Delete(sessionID, name string) error {
	if err := validSession(sessionID); err != nil {
		return err
	}
	if err := ValidName(name); err != nil {
		return ErrNotFound
	}
	return s.remove(sessionID, name)
}

func (s *Store) remove(sessionID, name string) error {
	dir := s.dir(sessionID)
	errMeta := os.Remove(filepath.Join(dir, name+metaSuffix))
	errValue := os.Remove(filepath.Join(dir, name))
	if errors.Is(errMeta, os.ErrNotExist) && errors.Is(errValue, os.ErrNotExist) {
		return ErrNotFound
	}
	for _, err := range []error{errMeta, errValue} {
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Drop removes the session's directory and every secret in it.
func (s *Store) Drop(sessionID string) error {
	if err := validSession(sessionID); err != nil {
		return err
	}
	return os.RemoveAll(s.dir(sessionID))
}

// sessions lists the session directories under Root.
func (s *Store) sessions() ([]string, error) {
	entries, err := os.ReadDir(s.Root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && validSession(e.Name()) == nil {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// Sweep removes expired secrets and returns how many went.
func (s *Store) Sweep() (int, error) {
	ids, err := s.sessions()
	if err != nil {
		return 0, err
	}
	now := s.now()
	n := 0
	var first error
	for _, id := range ids {
		all, err := s.metas(id)
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		for _, m := range all {
			if !m.expired(now) {
				continue
			}
			if err := s.remove(id, m.Name); err != nil && !errors.Is(err, ErrNotFound) {
				if first == nil {
					first = err
				}
				continue
			}
			n++
		}
	}
	return n, first
}

// Values returns every live value of MinRedactBytes or more, for redaction.
func (s *Store) Values() []string {
	ids, _ := s.sessions()
	now := s.now()
	var out []string
	for _, id := range ids {
		all, _ := s.metas(id)
		for _, m := range all {
			if m.expired(now) || m.Bytes < MinRedactBytes {
				continue
			}
			v, err := os.ReadFile(filepath.Join(s.dir(id), m.Name))
			if err == nil && len(v) >= MinRedactBytes {
				out = append(out, string(v))
			}
		}
	}
	return out
}
