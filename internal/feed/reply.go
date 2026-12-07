package feed

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Reply is the agent's answer to one batch: the last JSON object it printed.
// Keys the agent still writes for the removed actions and memory are ignored.
type Reply struct {
	Digest  []DigestLine `json:"digest"`
	Summary string       `json:"summary"`
}

// DigestLine is the agent's one line for an event it did not act on.
type DigestLine struct {
	Event int64  `json:"event"`
	Line  string `json:"line"`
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
