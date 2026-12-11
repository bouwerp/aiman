package server

import (
	"context"
	"errors"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/agent"
	"github.com/bouwerp/aiman/internal/memory"
	"github.com/bouwerp/aiman/internal/transcript"
)

// memoryTurnAgents are the agents a TranscriptSource has a reader for.
var memoryTurnAgents = map[string]bool{"claude": true, "codex": true, "pi": true, "qwen": true, "grok": true, "opencode": true}

// memoryTurnPages bounds one Turns call, so a huge first read cannot run on.
const memoryTurnPages = 50

// NewMemoryTurns reads a session's new transcript items for the memory
// broker through src, sharing its located files and indexes.
//
// memory.Cursor.Path is the transcript file (an OpenCode session, which has
// no file of its own, uses its reader's file id). Offset is the reader's
// cursor position past the last line read: a byte offset, or a Codex ordinal.
// Only items that first appear past the cursor are returned; later edits to
// older items are not. A cursor for another path, or one the reader cannot
// answer (the file shrank or was replaced), starts again from the beginning.
func NewMemoryTurns(src TranscriptSource) memory.TurnReader {
	return memoryTurns{src: src}
}

type memoryTurns struct{ src TranscriptSource }

func (m memoryTurns) Turns(_ context.Context, s domain.Session, after memory.Cursor) ([]transcript.Item, memory.Cursor, error) {
	if !memoryTurnAgents[agent.BaseOf(s.AgentName)] {
		return nil, after, memory.ErrNoReader
	}
	r, err := m.src.Open(s, "")
	if errors.Is(err, transcript.ErrNoTranscript) {
		return nil, after, nil // no file yet
	}
	if err != nil {
		return nil, after, err
	}
	// A cursor no file can hold returns the newest page with the header,
	// which names the file id and position kind.
	head, err := r.After(transcript.Cursor{FileID: "\x00"}, 1)
	if err != nil {
		return nil, after, err
	}
	path := head.After.FileID
	if files := r.Files(); len(files) > 0 {
		path = files[0]
	}
	start := int64(0)
	if head.After.Kind == transcript.PositionOrdinal {
		start = -1
	}
	c := transcript.Cursor{FileID: head.After.FileID, Kind: head.After.Kind, Position: start}
	if after.Path == path && after.Offset > start {
		c.Position = after.Offset
	}
	var items []transcript.Item
	for range memoryTurnPages {
		page, err := r.After(c, transcript.MaxLimit)
		if err != nil {
			return nil, after, err
		}
		if page.Reset {
			// The file changed under the cursor: read it from the start.
			items = nil
			c = transcript.Cursor{FileID: page.After.FileID, Kind: page.After.Kind, Position: start}
			continue
		}
		if len(page.Items)+len(page.Changed)+len(page.Removed) == 0 {
			break
		}
		items = append(items, page.Items...)
		c = page.After
	}
	return items, memory.Cursor{Path: path, Offset: c.Position}, nil
}
