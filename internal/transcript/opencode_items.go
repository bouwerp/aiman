package transcript

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// ocPart is one OpenCode content element: a session_part row's data, or one
// entry of an assistant message's inline content (the older shape, still in
// databases OpenCode migrated).
type ocPart struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	ID    string `json:"id"`
	Name  string `json:"name"`
	State struct {
		Status  string          `json:"status"`
		Input   json.RawMessage `json:"input"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Output string `json:"output"`
		Error  *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"state"`
	Time ocTime `json:"time"`
}

type ocTime struct {
	Created   int64 `json:"created"`
	Ran       int64 `json:"ran"`
	Completed int64 `json:"completed"`
}

// ocMessageData is the part of session_message.data the reader uses.
type ocMessageData struct {
	Time    ocTime          `json:"time"`
	Text    string          `json:"text"`
	Summary string          `json:"summary"`
	Content json.RawMessage `json:"content"`
	Error   *struct {
		Name    string `json:"name"`
		Message string `json:"message"`
		Data    struct {
			Message string `json:"message"`
		} `json:"data"`
	} `json:"error"`
}

func msTime(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// buildOpenCodeItems turns one message into items, in OpenCode's order: a
// user, system, synthetic or compaction message is one item; an assistant
// message is its parts by ordinal, then its inline content, then its error.
// Item ids are the message id, or <message id>/p<ordinal>, /c<index>, /error.
func buildOpenCodeItems(m *ocMessage) []Item {
	var d ocMessageData
	if json.Unmarshal(m.data, &d) != nil {
		return nil
	}
	at := msTime(d.Time.Created)
	if at.IsZero() {
		at = msTime(m.created)
	}
	one := func(kind ItemKind, text string) []Item {
		if text == "" {
			return nil
		}
		return []Item{{ID: m.id, Kind: kind, At: at, Text: text}}
	}
	switch m.typ {
	case "user":
		return one(KindUser, d.Text)
	case "system", "synthetic":
		return one(KindSystem, d.Text)
	case "compaction":
		if d.Summary == "" {
			return one(KindSystem, "Conversation compacted.")
		}
		return one(KindSystem, "Conversation compacted.\n\n"+d.Summary)
	case "assistant":
	default:
		return nil
	}
	var items []Item
	for i, raw := range m.parts {
		partAt := msTime(m.partTime[i])
		if it, ok := ocPartItem(m.id+"/p"+strconv.Itoa(i), raw, partAt, at); ok {
			items = append(items, it)
		}
	}
	var inline []json.RawMessage
	if json.Unmarshal(d.Content, &inline) == nil {
		for i, raw := range inline {
			if it, ok := ocPartItem(m.id+"/c"+strconv.Itoa(i), raw, time.Time{}, at); ok {
				items = append(items, it)
			}
		}
	}
	if d.Error != nil {
		msg := d.Error.Data.Message
		if msg == "" {
			msg = d.Error.Message
		}
		if msg == "" {
			msg = d.Error.Name
		}
		var unquoted string
		if strings.HasPrefix(msg, `"`) && json.Unmarshal([]byte(msg), &unquoted) == nil {
			msg = unquoted // OpenCode stores some provider errors JSON-quoted
		}
		if msg != "" {
			items = append(items, Item{ID: m.id + "/error", Kind: KindSystem, At: at, Text: msg})
		}
	}
	return items
}

// ocPartItem builds the item for one content element. rowAt is the part row's
// creation time (zero for inline content), msgAt the message's.
func ocPartItem(id string, raw []byte, rowAt, msgAt time.Time) (Item, bool) {
	var p ocPart
	if json.Unmarshal(raw, &p) != nil {
		return Item{}, false
	}
	at := msTime(p.Time.Created)
	if at.IsZero() {
		at = rowAt
	}
	if at.IsZero() {
		at = msgAt
	}
	it := Item{ID: id, At: at}
	switch p.Type {
	case "text":
		if p.Text == "" {
			return Item{}, false
		}
		it.Kind, it.Text = KindAssistant, p.Text
	case "reasoning":
		if p.Text == "" {
			return Item{}, false
		}
		it.Kind, it.Text, it.Hidden = KindThinking, p.Text, true
	case "tool":
		it.Kind = KindToolCall
		it.ToolCall = ocToolCall(&p)
	default:
		return Item{}, false
	}
	return it, true
}

func ocToolCall(p *ocPart) *ToolCall {
	input := ""
	if len(p.State.Input) > 0 && string(p.State.Input) != "null" {
		input = string(p.State.Input)
	}
	tc := &ToolCall{
		ToolID:  p.ID,
		Name:    p.Name,
		Summary: ocToolSummary(input),
		Input:   input,
		Status:  ToolRunning,
	}
	var out []string
	for _, c := range p.State.Content {
		if c.Type == "text" && c.Text != "" {
			out = append(out, c.Text)
		}
	}
	tc.Result = strings.Join(out, "\n")
	if tc.Result == "" {
		tc.Result = p.State.Output
	}
	switch p.State.Status {
	case "completed":
		tc.Status = ToolOK
	case "error":
		tc.Status = ToolError
		if p.State.Error != nil {
			if strings.Contains(strings.ToLower(p.State.Error.Type), "permission") ||
				strings.Contains(strings.ToLower(p.State.Error.Type), "reject") {
				tc.Status = ToolDenied
			}
			if tc.Result == "" {
				tc.Result = p.State.Error.Message
			}
		}
	}
	start := p.Time.Ran
	if start == 0 {
		start = p.Time.Created
	}
	if p.Time.Completed > 0 && start > 0 && p.Time.Completed > start {
		tc.DurationMS = p.Time.Completed - start
	}
	return tc
}

// ocToolSummary names a call by its command, path, pattern or url, else its
// description.
func ocToolSummary(input string) string {
	if s := summariseToolInput(input); s != "" && s != strings.TrimSpace(input) {
		return s
	}
	var args map[string]json.RawMessage
	if json.Unmarshal([]byte(input), &args) == nil {
		for _, k := range []string{"filePath", "description"} {
			var v string
			if json.Unmarshal(args[k], &v) == nil && v != "" {
				first, _, _ := strings.Cut(strings.TrimSpace(v), "\n")
				cut, _ := Truncate(first, toolSummaryMax)
				return cut
			}
		}
		return ""
	}
	return summariseToolInput(input)
}

// ocCapItem returns the stored copy of it with its text fields capped at
// maxBytes, as Index.capItem does.
func ocCapItem(it Item, maxBytes int) Item {
	var cut bool
	it.Text, cut = Truncate(it.Text, maxBytes)
	it.Truncated = it.Truncated || cut
	if it.ToolCall != nil {
		tc := *it.ToolCall
		var inCut, resCut bool
		tc.Input, inCut = Truncate(tc.Input, maxBytes)
		tc.Result, resCut = Truncate(tc.Result, maxBytes)
		it.Truncated = it.Truncated || inCut || resCut
		it.ToolCall = &tc
	}
	return it
}
