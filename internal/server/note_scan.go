package server

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/agent"
	"github.com/bouwerp/aiman/internal/transcript"
)

// noteScanMaxBytes bounds one scan; the cursor picks up the rest next time.
const noteScanMaxBytes = 32 << 20

// transcriptTaintScanner is the NoteTaintScanner over the agents' own
// transcript files. Only byte-offset readers are scanned; an agent without
// one (Grok, whose positions are ordinals) answers Supported false.
type transcriptTaintScanner struct{ home string }

// NewTranscriptTaintScanner scans transcripts under home.
func NewTranscriptTaintScanner(home string) NoteTaintScanner {
	return transcriptTaintScanner{home: home}
}

func (t transcriptTaintScanner) Scan(ctx context.Context, sess domain.Session, path string, offset int64) (TaintScan, error) {
	kind := agent.BaseOf(sess.AgentName)
	located, kind, err := transcript.Locate(t.home, kind, sess.AgentSessionID, sess.AgentSessionPath, sess.WorkingDirectory)
	if errors.Is(err, transcript.ErrNoTranscript) {
		return TaintScan{}, nil
	}
	if err != nil {
		return TaintScan{}, err
	}
	norm, err := normaliserFor(located, kind, strings.TrimSuffix(located, ".jsonl"))
	if errors.Is(err, transcript.ErrNoTranscript) || (err == nil && norm.PositionKind() != transcript.PositionOffset) {
		return TaintScan{}, nil
	}
	if err != nil {
		return TaintScan{}, err
	}
	if located != path {
		offset = 0
	}
	f, err := os.Open(located)
	if err != nil {
		return TaintScan{}, err
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return TaintScan{}, err
	}
	out := TaintScan{Supported: true, Path: located, Offset: offset}
	r := bufio.NewReaderSize(f, 64<<10)
	pos := offset
	for pos-offset < noteScanMaxBytes {
		if ctx.Err() != nil {
			break
		}
		line, err := r.ReadBytes('\n')
		if err != nil {
			// A partial last line waits for the next scan.
			break
		}
		pos += int64(len(line))
		out.Offset = pos
		for _, d := range norm.Feed(pos, line) {
			out.Tools = appendTool(out.Tools, d.Add)
			out.Tools = appendTool(out.Tools, d.Update)
		}
	}
	for _, d := range norm.Flush() {
		out.Tools = appendTool(out.Tools, d.Add)
		out.Tools = appendTool(out.Tools, d.Update)
	}
	return out, nil
}

func appendTool(tools []TaintTool, it *transcript.Item) []TaintTool {
	if it == nil || it.ToolCall == nil || it.ToolCall.Name == "" {
		return tools
	}
	return append(tools, TaintTool{Name: it.ToolCall.Name, Command: it.ToolCall.Input})
}
