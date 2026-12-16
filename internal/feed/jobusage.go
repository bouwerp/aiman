package feed

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/usage"
)

// JobUsage is what one or more agent calls of a batch spent.
type JobUsage struct {
	Calls       int
	TokensIn    int64 // uncached input
	TokensOut   int64 // output, reasoning included
	TokensCache int64 // cache read plus cache write
	CostUSD     float64
	Duration    time.Duration
}

// Add returns the field-wise sum.
func (u JobUsage) Add(o JobUsage) JobUsage {
	return JobUsage{
		Calls:       u.Calls + o.Calls,
		TokensIn:    u.TokensIn + o.TokensIn,
		TokensOut:   u.TokensOut + o.TokensOut,
		TokensCache: u.TokensCache + o.TokensCache,
		CostUSD:     u.CostUSD + o.CostUSD,
		Duration:    u.Duration + o.Duration,
	}
}

// ParseJobOutput unwraps the agent's reply text from its JSON envelope and
// reads its usage. prices nil is usage.DefaultPrices(). Stdout with no
// envelope is the reply unchanged with zero usage. Errors never quote stdout.
func ParseJobOutput(agent, model, stdout string, prices usage.PriceTable) (string, JobUsage, error) {
	u := JobUsage{Calls: 1}
	if prices == nil {
		prices = usage.DefaultPrices()
	}
	switch agent {
	case "claude":
		return parseClaudeEnvelope(stdout, u)
	case "codex":
		return parseCodexEvents(model, stdout, u, prices)
	}
	return stdout, u, nil
}

func parseClaudeEnvelope(stdout string, u JobUsage) (string, JobUsage, error) {
	var env struct {
		Type    string          `json:"type"`
		IsError bool            `json:"is_error"`
		Result  json.RawMessage `json:"result"`
		Cost    float64         `json:"total_cost_usd"`
		Usage   struct {
			In         int64 `json:"input_tokens"`
			Out        int64 `json:"output_tokens"`
			CacheRead  int64 `json:"cache_read_input_tokens"`
			CacheWrite int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	}
	raw := lastResultObject(stdout)
	if raw == nil || json.Unmarshal(raw, &env) != nil {
		return stdout, u, nil
	}
	if env.IsError {
		return "", u, errors.New("the claude run reported an error")
	}
	var reply string
	if len(env.Result) == 0 || json.Unmarshal(env.Result, &reply) != nil {
		return "", u, errors.New("the claude envelope has no result")
	}
	u.TokensIn, u.TokensOut = env.Usage.In, env.Usage.Out
	u.TokensCache = env.Usage.CacheRead + env.Usage.CacheWrite
	u.CostUSD = env.Cost
	return reply, u, nil
}

// lastResultObject is the last top-level JSON object of s with type "result".
func lastResultObject(s string) json.RawMessage {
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
			var t struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(obj, &t) == nil && t.Type == "result" {
				last = obj
			}
			i += int(dec.InputOffset())
			continue
		}
		i++
	}
	return last
}

func parseCodexEvents(model, stdout string, u JobUsage, prices usage.PriceTable) (string, JobUsage, error) {
	var reply string
	var sawEvent, sawMessage bool
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev struct {
			Type string `json:"type"`
			Item struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
			Usage struct {
				In     int64 `json:"input_tokens"`
				Cached int64 `json:"cached_input_tokens"`
				Out    int64 `json:"output_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "item.completed":
			sawEvent = true
			if ev.Item.Type == "agent_message" {
				reply, sawMessage = ev.Item.Text, true
			}
		case "turn.completed":
			sawEvent = true
			u.TokensIn += max(ev.Usage.In-ev.Usage.Cached, 0)
			u.TokensCache += ev.Usage.Cached
			u.TokensOut += ev.Usage.Out
		case "thread.started", "turn.started":
			sawEvent = true
		}
	}
	if !sawEvent {
		return stdout, u, nil
	}
	if !sawMessage {
		return "", u, errors.New("the codex output has no agent message")
	}
	if p, ok := prices.Lookup(model); ok && p.Confirmed {
		u.CostUSD = p.Cost(domain.TokenCounts{Input: u.TokensIn, Output: u.TokensOut, CacheRead: u.TokensCache})
	}
	return reply, u, nil
}
