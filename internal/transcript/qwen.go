package transcript

import (
	"encoding/json"
	"strconv"
	"time"
)

// qwenNormaliser reads Qwen Code chat lines (docs/specs/local-agents.md §5).
// Positions are byte offsets. Lines are a flat list; a tool_result line sets
// the result of the call with the same id.
type qwenNormaliser struct {
	calls map[string]*Item
}

type qwenLine struct {
	UUID      string `json:"uuid"`
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Message   struct {
		Parts []qwenPart `json:"parts"`
	} `json:"message"`
	ToolCallResult struct {
		Status string `json:"status"`
	} `json:"toolCallResult"`
}

type qwenPart struct {
	Text             string        `json:"text"`
	Thought          bool          `json:"thought"`
	FunctionCall     *qwenCall     `json:"functionCall"`
	FunctionResponse *qwenResponse `json:"functionResponse"`
}

type qwenCall struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type qwenResponse struct {
	ID       string          `json:"id"`
	Response json.RawMessage `json:"response"`
}

// NewQwen returns the Qwen Code session normaliser.
func NewQwen() Normaliser {
	n := &qwenNormaliser{}
	n.Reset()
	return n
}

func (n *qwenNormaliser) Kind() string { return "qwen" }

func (n *qwenNormaliser) Capabilities() Capabilities {
	return Capabilities{
		Agent:       "qwen",
		Scrollback:  ScrollbackTranscript,
		ToolResults: true,
		Thinking:    ThinkingFull,
		Processes:   ProcessesNone,
	}
}

func (n *qwenNormaliser) PositionKind() string { return PositionOffset }
func (n *qwenNormaliser) Flush() []Delta       { return nil }
func (n *qwenNormaliser) Reset()               { n.calls = map[string]*Item{} }

func (n *qwenNormaliser) Feed(pos int64, line []byte) []Delta {
	var l qwenLine
	if json.Unmarshal(line, &l) != nil || l.UUID == "" {
		return nil
	}
	at, _ := time.Parse(time.RFC3339Nano, l.Timestamp)
	var deltas []Delta
	for i, p := range l.Message.Parts {
		id := l.UUID + ":" + strconv.Itoa(i)
		switch l.Type {
		case "user":
			if p.Text != "" {
				deltas = append(deltas, Delta{Add: &Item{ID: id, Kind: KindUser, At: at, Rev: pos, Text: p.Text}})
			}
		case "assistant":
			if d, ok := n.assistantPart(id, at, pos, p); ok {
				deltas = append(deltas, d)
			}
		case "tool_result":
			if d, ok := n.result(pos, p, l.ToolCallResult.Status); ok {
				deltas = append(deltas, d)
			}
		}
	}
	return deltas
}

func (n *qwenNormaliser) assistantPart(id string, at time.Time, pos int64, p qwenPart) (Delta, bool) {
	it := &Item{ID: id, At: at, Rev: pos}
	switch {
	case p.FunctionCall != nil && p.FunctionCall.ID != "":
		args := string(p.FunctionCall.Args)
		it.Kind = KindToolCall
		it.ToolCall = &ToolCall{
			ToolID:  p.FunctionCall.ID,
			Name:    p.FunctionCall.Name,
			Summary: summariseToolInput(args),
			Input:   args,
			Status:  ToolRunning,
		}
		n.calls[p.FunctionCall.ID] = it
	case p.Text != "" && p.Thought:
		it.Kind, it.Text = KindThinking, p.Text
	case p.Text != "":
		it.Kind, it.Text = KindAssistant, p.Text
	default:
		return Delta{}, false
	}
	return Delta{Add: qwenClone(it)}, true
}

func (n *qwenNormaliser) result(pos int64, p qwenPart, status string) (Delta, bool) {
	if p.FunctionResponse == nil {
		return Delta{}, false
	}
	call := n.calls[p.FunctionResponse.ID]
	if call == nil {
		return Delta{}, false
	}
	tc := call.ToolCall
	tc.Result = qwenResultText(p.FunctionResponse.Response)
	tc.Status = ToolOK
	if status != "" && status != "success" {
		tc.Status = ToolError
	}
	call.Rev = pos
	return Delta{Update: qwenClone(call)}, true
}

// qwenResultText is response.output when it is a string, else the response JSON.
func qwenResultText(raw json.RawMessage) string {
	var r struct {
		Output *string `json:"output"`
	}
	if json.Unmarshal(raw, &r) == nil && r.Output != nil {
		return *r.Output
	}
	return string(raw)
}

func qwenClone(it *Item) *Item {
	c := *it
	if it.ToolCall != nil {
		tc := *it.ToolCall
		c.ToolCall = &tc
	}
	return &c
}
