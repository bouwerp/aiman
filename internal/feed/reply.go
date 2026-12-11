package feed

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Reply is the agent's answer to one batch: the last JSON object it printed.
// Keys of the removed actions, memory and digest lines are ignored.
type Reply struct {
	Topics  []TopicUpdate `json:"topics"`
	Daily   []DailyUpdate `json:"daily"`
	Summary string        `json:"summary"`
}

// TopicUpdate is the full current state of one entity's topic; it becomes
// that topic's next insight version.
type TopicUpdate struct {
	Topic  string  `json:"topic"`
	Text   string  `json:"text"`
	Events []int64 `json:"events"`
	Group  string  `json:"group,omitempty"`
}

// DailyUpdate is today's line for one group; "" is all groups.
type DailyUpdate struct {
	Group  string  `json:"group"`
	Text   string  `json:"text"`
	Events []int64 `json:"events"`
}

// ParseReply reads the last JSON object in stdout. It fails only when stdout
// holds no JSON object or that object does not have the reply's shape.
func ParseReply(stdout string) (Reply, error) {
	raw := lastObject(stdout)
	if raw == nil {
		return Reply{}, errors.New("the reply holds no JSON object")
	}
	var r Reply
	if err := json.Unmarshal(raw, &r); err != nil {
		return Reply{}, fmt.Errorf("the reply does not parse: %w", err)
	}
	return r, nil
}

// lastObject returns the last top-level JSON object in s: it scans forward,
// and each '{' that starts a complete object is taken whole and skipped, so
// objects nested inside it are never candidates.
func lastObject(s string) json.RawMessage {
	var last json.RawMessage
	for i := 0; i < len(s); {
		j := strings.IndexByte(s[i:], '{')
		if j < 0 {
			break
		}
		i += j
		dec := json.NewDecoder(strings.NewReader(s[i:]))
		var obj json.RawMessage
		if err := dec.Decode(&obj); err == nil && len(obj) > 0 && obj[0] == '{' {
			last = obj
			i += int(dec.InputOffset())
			continue
		}
		i++
	}
	return last
}
