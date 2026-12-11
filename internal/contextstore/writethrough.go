package contextstore

import (
	"context"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/domain"
)

// maxNoteTextBytes is the most one retained note holds (the broker's retain limit).
const maxNoteTextBytes = 16 << 10

// NoteText is the verbatim text one note retains: the title, a blank line,
// the abstract (left out when empty or equal to the body), a blank line, the
// body (left out when empty). Trimmed; cut to 16 KiB on a rune boundary.
func NoteText(e domain.ContextEntry) string {
	parts := []string{strings.TrimSpace(e.Title)}
	abstract, body := strings.TrimSpace(e.Abstract), strings.TrimSpace(e.Body)
	if abstract != "" && abstract != body {
		parts = append(parts, abstract)
	}
	if body != "" {
		parts = append(parts, body)
	}
	text := strings.TrimSpace(strings.Join(parts, "\n\n"))
	if len(text) <= maxNoteTextBytes {
		return text
	}
	cut := maxNoteTextBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return strings.TrimSpace(text[:cut])
}

// WriteThrough puts e in store, then calls retain with the stored entry (its
// ID set). A Put error returns at once and retain is not called. A retain
// error is logged and never fails the put. nil retain is a plain Put.
func WriteThrough(ctx context.Context, store domain.ContextStore, e domain.ContextEntry,
	retain func(context.Context, domain.ContextEntry) error) (domain.ContextEntry, error) {
	stored, err := store.Put(ctx, e)
	if err != nil {
		return domain.ContextEntry{}, err
	}
	if retain != nil {
		if err := retain(ctx, stored); err != nil {
			log.Printf("context: retaining note %s into memory: %v", stored.ID, err)
		}
	}
	return stored, nil
}

// All is every live note (not superseded, not past valid_until) in every
// namespace, with no limit, in no particular order.
func (s *Files) All(_ context.Context) ([]domain.ContextEntry, error) {
	var all []domain.ContextEntry
	if err := s.walk(func(e domain.ContextEntry) error {
		all = append(all, e)
		return nil
	}); err != nil {
		return nil, err
	}
	superseded := Superseded(all)
	now := time.Now()
	out := make([]domain.ContextEntry, 0, len(all))
	for _, e := range all {
		if Live(e, superseded, now) {
			out = append(out, e)
		}
	}
	return out, nil
}

// EntryFromMemory is the note `aiman context import` writes for f, with no
// group or repo override (same ID, namespace, key, title, abstract, body).
func EntryFromMemory(f MemoryFile) domain.ContextEntry {
	return memoryEntry(f, "", "")
}
