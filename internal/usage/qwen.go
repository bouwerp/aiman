package usage

import (
	"bytes"
	"encoding/json"
	"io"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

// ParseQwen reads a Qwen Code chat JSONL file (~/.qwen/projects/<slug>/chats).
// Each assistant line with usageMetadata is one record. consumed counts bytes
// through the last complete line.
func ParseQwen(r io.Reader) ([]domain.UsageRecord, int64, error) {
	recs, n, _, err := parseQwen(r)
	return recs, n, err
}

// parseQwen also returns the last turn's occupancy: the whole prompt.
func parseQwen(r io.Reader) ([]domain.UsageRecord, int64, contextSample, error) {
	var recs []domain.UsageRecord
	var sample contextSample
	seen := make(map[string]struct{})
	consumed, err := readLines(r, func(line []byte) error {
		rec, prompt, ok := parseQwenLine(line)
		if !ok {
			return nil
		}
		if _, dup := seen[rec.ID]; dup {
			return nil
		}
		seen[rec.ID] = struct{}{}
		recs = append(recs, rec)
		sample = contextSample{Tokens: prompt, Model: rec.Model, OK: true}
		return nil
	})
	return recs, consumed, sample, err
}

type qwenUsageLine struct {
	UUID          string `json:"uuid"`
	Timestamp     string `json:"timestamp"`
	Type          string `json:"type"`
	Model         string `json:"model"`
	UsageMetadata *struct {
		Prompt   int64 `json:"promptTokenCount"`
		Output   int64 `json:"candidatesTokenCount"`
		Thoughts int64 `json:"thoughtsTokenCount"`
		Cached   int64 `json:"cachedContentTokenCount"`
	} `json:"usageMetadata"`
}

func parseQwenLine(line []byte) (domain.UsageRecord, int64, bool) {
	if !bytes.Contains(line, []byte(`"usageMetadata"`)) {
		return domain.UsageRecord{}, 0, false
	}
	var row qwenUsageLine
	if json.Unmarshal(line, &row) != nil || row.Type != "assistant" || row.UsageMetadata == nil || row.UUID == "" {
		return domain.UsageRecord{}, 0, false
	}
	u := row.UsageMetadata
	tokens := domain.TokenCounts{
		Input:     max(u.Prompt-u.Cached, 0),
		Output:    u.Output + u.Thoughts,
		CacheRead: u.Cached,
	}
	if tokens.IsZero() {
		return domain.UsageRecord{}, 0, false
	}
	at, err := time.Parse(time.RFC3339Nano, row.Timestamp)
	if err != nil {
		return domain.UsageRecord{}, 0, false
	}
	return domain.UsageRecord{ID: row.UUID, Model: row.Model, At: at, Tokens: tokens}, u.Prompt, true
}
