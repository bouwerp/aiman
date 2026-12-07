package feedsources

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"
)

// Store reads and writes the subscription file. Only serve calls Update; the
// collector calls Load and ModTime.
type Store struct{ Path string }

// Load reads the file. A missing file is the zero File with Version 1. Load
// does not validate: the collector runs what it finds.
func (s Store) Load() (File, error) {
	f := File{Version: FileVersion}
	data, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	if err := yaml.Unmarshal(data, &f); err != nil {
		return File{Version: FileVersion}, fmt.Errorf("%s: %w", s.Path, err)
	}
	if f.Version == 0 {
		f.Version = FileVersion
	}
	return f, nil
}

// ModTime is the file's modification time; zero for a missing file.
func (s Store) ModTime() (time.Time, error) {
	info, err := os.Stat(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return info.ModTime(), nil
}

// Update takes the file's lock, loads it, runs fn, validates every
// subscription and request, refuses duplicate ids and writes the result
// through a temporary file and a rename. Any error leaves the file as it was.
func (s Store) Update(fn func(*File) error) error {
	unlock, err := lockFile(s.Path + ".lock")
	if err != nil {
		return fmt.Errorf("lock %s: %w", s.Path, err)
	}
	defer unlock()
	f, err := s.Load()
	if err != nil {
		return err
	}
	if err := fn(&f); err != nil {
		return err
	}
	f.Version = FileVersion
	if err := f.validate(); err != nil {
		return err
	}
	data, err := yaml.Marshal(f)
	if err != nil {
		return err
	}
	return writeAtomic(s.Path, data)
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
