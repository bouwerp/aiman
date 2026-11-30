package localmodels

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"

	"github.com/bouwerp/aiman/internal/infra/config"
)

// Ledger is ~/.aiman/local-models.json: the hash of each Qwen entry aiman
// wrote, the last good discovery of each block, and the blocks whose
// discovery has failed with no last good list (their entries are held).
type Ledger struct {
	Qwen        map[string]string                   `json:"qwen"`
	Discovered  map[string][]config.LocalModelEntry `json:"discovered"`
	Unavailable []string                            `json:"unavailable,omitempty"`

	dirtyQwen        map[string]bool
	dirtyDiscovered  map[string]bool
	dirtyUnavailable bool
}

// LedgerPath is where the ledger lives under home.
func LedgerPath(home string) string {
	return filepath.Join(home, ".aiman", "local-models.json")
}

// LoadLedger reads the ledger; a missing file is an empty ledger.
func LoadLedger(home string) (*Ledger, error) {
	b, _, err := readMaybe(LedgerPath(home))
	if err != nil {
		return nil, err
	}
	l, err := parseLedger(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", LedgerPath(home), err)
	}
	return l, nil
}

func parseLedger(b []byte) (*Ledger, error) {
	l := &Ledger{}
	if len(b) > 0 {
		if err := json.Unmarshal(b, l); err != nil {
			return nil, err
		}
	}
	if l.Qwen == nil {
		l.Qwen = map[string]string{}
	}
	if l.Discovered == nil {
		l.Discovered = map[string][]config.LocalModelEntry{}
	}
	return l, nil
}

func (l *Ledger) setQwen(id, hash string) {
	if l.Qwen[id] == hash {
		return
	}
	l.Qwen[id] = hash
	l.markQwen(id)
}

func (l *Ledger) dropQwen(id string) {
	if _, ok := l.Qwen[id]; !ok {
		return
	}
	delete(l.Qwen, id)
	l.markQwen(id)
}

func (l *Ledger) markQwen(id string) {
	if l.dirtyQwen == nil {
		l.dirtyQwen = map[string]bool{}
	}
	l.dirtyQwen[id] = true
}

func (l *Ledger) setDiscovered(block string, entries []config.LocalModelEntry) {
	if bytes.Equal(canonical(l.Discovered[block]), canonical(entries)) {
		return
	}
	if entries == nil {
		delete(l.Discovered, block)
	} else {
		l.Discovered[block] = entries
	}
	if l.dirtyDiscovered == nil {
		l.dirtyDiscovered = map[string]bool{}
	}
	l.dirtyDiscovered[block] = true
}

func (l *Ledger) setUnavailable(blocks []string) {
	blocks = append([]string(nil), blocks...)
	sort.Strings(blocks)
	if bytes.Equal(canonical(blocks), canonical(l.Unavailable)) || (len(blocks) == 0 && len(l.Unavailable) == 0) {
		return
	}
	l.Unavailable = blocks
	l.dirtyUnavailable = true
}

func (l *Ledger) held(block string) bool {
	for _, b := range l.Unavailable {
		if b == block {
			return true
		}
	}
	return false
}

// Save writes the ledger atomically with mode 0600. When another process
// changed the file since it was read, only the parts this ledger changed are
// laid over the file's current content.
func (l *Ledger) Save(home string) error {
	err := updateFile(LedgerPath(home), func(old []byte, _ bool) ([]byte, bool, error) {
		cur, err := parseLedger(old)
		if err != nil {
			cur, _ = parseLedger(nil)
		}
		for id := range l.dirtyQwen {
			if h, ok := l.Qwen[id]; ok {
				cur.Qwen[id] = h
			} else {
				delete(cur.Qwen, id)
			}
		}
		for b := range l.dirtyDiscovered {
			if e, ok := l.Discovered[b]; ok {
				cur.Discovered[b] = e
			} else {
				delete(cur.Discovered, b)
			}
		}
		if l.dirtyUnavailable {
			cur.Unavailable = l.Unavailable
		}
		data, err := encodeIndented(cur)
		if err != nil {
			return nil, false, err
		}
		return data, !bytes.Equal(data, old), nil
	})
	if err == nil {
		l.dirtyQwen, l.dirtyDiscovered, l.dirtyUnavailable = nil, nil, false
	}
	return err
}

func (l *Ledger) dirty() bool {
	return len(l.dirtyQwen) > 0 || len(l.dirtyDiscovered) > 0 || l.dirtyUnavailable
}
