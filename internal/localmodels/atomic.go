package localmodels

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// editFunc turns a file's current bytes into the bytes to write. write false
// leaves the file alone.
type editFunc func(old []byte, exists bool) (data []byte, write bool, err error)

// updateFile writes path atomically with mode 0600 for a new file (an
// existing file keeps its mode): the new bytes go to a temp file in the
// same directory, the original is read again, and the rename happens only
// when it is unchanged since edit saw it. A change in between reruns edit
// once; a second change gives up with an error.
func updateFile(path string, edit editFunc) error {
	for attempt := 0; attempt < 2; attempt++ {
		old, exists, err := readMaybe(path)
		if err != nil {
			return err
		}
		data, write, err := edit(old, exists)
		if err != nil || !write {
			return err
		}
		mode := os.FileMode(0o600)
		if exists {
			if st, err := os.Stat(path); err == nil {
				mode = st.Mode().Perm()
			}
		}
		done, err := swapIn(path, data, mode, old, exists)
		if err != nil || done {
			return err
		}
	}
	return fmt.Errorf("%s changed while aiman was writing it; gave up", path)
}

func readMaybe(path string) ([]byte, bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return b, true, nil
}

// swapIn writes data beside path and renames it over path when path still
// holds old. It reports false when path changed.
func swapIn(path string, data []byte, mode os.FileMode, old []byte, exists bool) (bool, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return false, err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	cur, curExists, err := readMaybe(path)
	if err != nil {
		return false, err
	}
	if curExists != exists || !bytes.Equal(cur, old) {
		return false, nil
	}
	return true, os.Rename(name, path)
}
