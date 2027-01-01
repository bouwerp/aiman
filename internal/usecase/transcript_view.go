package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/bouwerp/aiman/internal/transcript"
)

const (
	transcriptFirstLimit   = 80
	transcriptRefreshCalls = 20
	transcriptSourcePane   = "pane"
	transcriptSourceFile   = "transcript"
)

// TranscriptCall sends one RPC to the session's serve and returns its result.
type TranscriptCall func(ctx context.Context, method string, params any) (json.RawMessage, error)

// TranscriptView pages session.transcript for one session or sub-agent and
// keeps the loaded items oldest first. It is not safe for concurrent use:
// run a fetch on a Clone.
type TranscriptView struct {
	Session  string
	Subagent string
	// Source is "transcript" or "pane"; empty before Open.
	Source string
	// Unsupported is set when the host has no session.transcript method.
	Unsupported bool
	Items       []transcript.Item

	before *transcript.Cursor
	after  *transcript.Cursor
}

// ProcessOutput is the session.process_output reply.
type ProcessOutput struct {
	Type      string `json:"type"`
	Data      string `json:"data"`
	Offset    int64  `json:"offset"`
	Size      int64  `json:"size"`
	State     string `json:"state"`
	ExitCode  *int   `json:"exit_code"`
	Truncated bool   `json:"truncated"`
}

// NewTranscriptView returns an empty view of session (and sub-agent, if set).
func NewTranscriptView(session, subagent string) *TranscriptView {
	return &TranscriptView{Session: session, Subagent: subagent}
}

// Clone returns a deep copy.
func (v *TranscriptView) Clone() *TranscriptView {
	c := *v
	c.Items = slices.Clone(v.Items)
	if v.before != nil {
		b := *v.before
		c.before = &b
	}
	if v.after != nil {
		a := *v.after
		c.after = &a
	}
	return &c
}

// HasOlder reports whether an earlier page exists.
func (v *TranscriptView) HasOlder() bool { return v.before != nil }

type transcriptParams struct {
	Session  string `json:"session"`
	Subagent string `json:"subagent,omitempty"`
	Before   string `json:"before,omitempty"`
	After    string `json:"after,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}

func (v *TranscriptView) fetch(ctx context.Context, call TranscriptCall, p transcriptParams) (transcript.Page, bool, error) {
	p.Session, p.Subagent = v.Session, v.Subagent
	raw, err := call(ctx, "session.transcript", p)
	if err != nil {
		if errors.Is(err, ErrRPCUnsupported) {
			v.Unsupported = true
			v.Source = transcriptSourcePane
			return transcript.Page{}, true, nil
		}
		return transcript.Page{}, false, err
	}
	var page transcript.Page
	if err := json.Unmarshal(raw, &page); err != nil {
		return transcript.Page{}, false, err
	}
	return page, false, nil
}

// Open loads the newest page, replacing whatever was loaded.
func (v *TranscriptView) Open(ctx context.Context, call TranscriptCall) error {
	return v.loadNewest(ctx, call)
}

func (v *TranscriptView) loadNewest(ctx context.Context, call TranscriptCall) error {
	page, unsupported, err := v.fetch(ctx, call, transcriptParams{Limit: transcriptFirstLimit})
	if err != nil || unsupported {
		return err
	}
	v.Source = page.Source
	v.Items = slices.Clone(page.Items)
	v.before = page.Before
	v.setAfter(page)
	return nil
}

func (v *TranscriptView) setAfter(page transcript.Page) {
	if page.Source == transcriptSourcePane || page.After.FileID == transcriptSourcePane {
		v.after = nil
		return
	}
	a := page.After
	v.after = &a
}

// Refresh brings the view up to date: it calls after until a reply has no
// items (at most 20 calls). A pane source rereads the newest page.
func (v *TranscriptView) Refresh(ctx context.Context, call TranscriptCall) error {
	if v.Unsupported {
		return nil
	}
	if v.Source == transcriptSourcePane || v.after == nil {
		return v.loadNewest(ctx, call)
	}
	for range transcriptRefreshCalls {
		page, unsupported, err := v.fetch(ctx, call, transcriptParams{After: transcript.EncodeCursor(*v.after)})
		if err != nil || unsupported {
			return err
		}
		if page.Source == transcriptSourcePane {
			v.Source = page.Source
			v.Items = slices.Clone(page.Items)
			v.before, v.after = nil, nil
			return nil
		}
		v.Source = page.Source
		v.apply(page)
		v.setAfter(page)
		if len(page.Items) == 0 {
			break
		}
	}
	return nil
}

func (v *TranscriptView) apply(page transcript.Page) {
	if page.Reset {
		v.Items = slices.Clone(page.Items)
		v.before = page.Before
		return
	}
	if len(page.Removed) > 0 {
		v.Items = slices.DeleteFunc(v.Items, func(it transcript.Item) bool {
			return slices.Contains(page.Removed, it.ID)
		})
	}
	for _, ch := range page.Changed {
		for i := range v.Items {
			if v.Items[i].ID == ch.ID {
				v.Items[i] = ch
			}
		}
	}
	have := make(map[string]bool, len(v.Items))
	for _, it := range v.Items {
		have[it.ID] = true
	}
	for _, it := range page.Items {
		if !have[it.ID] {
			v.Items = append(v.Items, it)
			have[it.ID] = true
		}
	}
}

// Older loads the page before the oldest loaded item and returns how many new
// items it added. The after cursor is kept as it was.
func (v *TranscriptView) Older(ctx context.Context, call TranscriptCall) (int, error) {
	if v.before == nil || v.Source == transcriptSourcePane {
		return 0, nil
	}
	page, unsupported, err := v.fetch(ctx, call, transcriptParams{Before: transcript.EncodeCursor(*v.before), Limit: transcriptFirstLimit})
	if err != nil || unsupported {
		return 0, err
	}
	have := make(map[string]bool, len(v.Items))
	for _, it := range v.Items {
		have[it.ID] = true
	}
	var add []transcript.Item
	for _, it := range page.Items {
		if !have[it.ID] {
			add = append(add, it)
		}
	}
	v.Items = append(add, v.Items...)
	v.before = page.Before
	return len(add), nil
}

// FetchTranscriptItem reads one item in full.
func FetchTranscriptItem(ctx context.Context, call TranscriptCall, session, subagent, id string) (transcript.Item, error) {
	raw, err := call(ctx, "session.transcript_item", map[string]any{"session": session, "subagent": subagent, "id": id})
	if err != nil {
		return transcript.Item{}, err
	}
	var res struct {
		Item transcript.Item `json:"item"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return transcript.Item{}, err
	}
	return res.Item, nil
}

// FetchProcessOutput reads a background process's output from offset since.
func FetchProcessOutput(ctx context.Context, call TranscriptCall, session, subagent, id string, since int64) (ProcessOutput, error) {
	raw, err := call(ctx, "session.process_output", map[string]any{"session": session, "subagent": subagent, "id": id, "since": since})
	if err != nil {
		return ProcessOutput{}, err
	}
	var out ProcessOutput
	err = json.Unmarshal(raw, &out)
	return out, err
}
