//go:build acceptance_fs1

// Acceptance tests for feed-stats P1 (docs/specs/feed-stats.md §2.2, §2.3). Do not edit: the piece's child must make them pass.

package feed

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/agentjob"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/usage"
)

const fs1Secret = "SECRET-TRANSCRIPT-WORDS"

func fs1Claude(t *testing.T, result string, cost float64, in, out, cacheRead, cacheWrite int64, isErr bool) string {
	t.Helper()
	env := map[string]any{
		"type": "result", "subtype": "success", "is_error": isErr, "result": result,
		"total_cost_usd": cost, "session_id": "abc", "num_turns": 1,
		"usage": map[string]any{"input_tokens": in, "output_tokens": out,
			"cache_read_input_tokens": cacheRead, "cache_creation_input_tokens": cacheWrite},
	}
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

const fs1Reply = `{"topics":[],"daily":[],"summary":"two PRs merged"}`

func TestFeedJobUsageClaudeEnvelope(t *testing.T) {
	stdout := "warming up {\"not\":\"this\"}\n" + fs1Claude(t, "Here you go:\n"+fs1Reply, 0.0123, 1200, 300, 5000, 700, false)
	reply, u, err := ParseJobOutput("claude", "claude-opus-5-5", stdout, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reply != "Here you go:\n"+fs1Reply {
		t.Errorf("reply = %q, want the envelope's result", reply)
	}
	if u.Calls != 1 || u.TokensIn != 1200 || u.TokensOut != 300 || u.TokensCache != 5700 || !near(u.CostUSD, 0.0123) {
		t.Errorf("usage = %+v", u)
	}
	r, err := ParseReply(reply)
	if err != nil || r.Summary != "two PRs merged" {
		t.Errorf("ParseReply(reply) = %+v, %v; the reply, not the envelope, must parse", r, err)
	}
}

func TestFeedJobUsageClaudeErrorNeverQuotesStdout(t *testing.T) {
	for name, stdout := range map[string]string{
		"is_error":  fs1Claude(t, fs1Secret, 0.01, 10, 10, 0, 0, true),
		"no result": `{"type":"result","is_error":false,"total_cost_usd":0.01,"usage":{"input_tokens":1},"note":"` + fs1Secret + `"}`,
	} {
		_, u, err := ParseJobOutput("claude", "claude-opus-5-5", stdout, nil)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		if strings.Contains(err.Error(), fs1Secret) {
			t.Errorf("%s: error quotes stdout: %v", name, err)
		}
		if u.Calls != 1 {
			t.Errorf("%s: calls = %d, want 1 (the agent ran)", name, u.Calls)
		}
	}
}

func fs1Codex(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

func TestFeedJobUsageCodexJSONL(t *testing.T) {
	stdout := fs1Codex(
		`{"type":"thread.started","thread_id":"t1"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"id":"i0","type":"reasoning","text":"thinking"}}`,
		`{"type":"item.completed","item":{"id":"i1","type":"agent_message","text":"draft"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":1000,"cached_input_tokens":400,"output_tokens":200}}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"id":"i2","type":"agent_message","text":`+jsonString(fs1Reply)+`}}`,
		`{"type":"turn.completed","usage":{"input_tokens":500,"cached_input_tokens":100,"output_tokens":50}}`,
	)
	reply, u, err := ParseJobOutput("codex", "gpt-5.6-luna", stdout, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reply != fs1Reply {
		t.Errorf("reply = %q, want the last agent message", reply)
	}
	if u.Calls != 1 || u.TokensIn != 1000 || u.TokensCache != 500 || u.TokensOut != 250 {
		t.Errorf("usage = %+v, want in 1000 (uncached), cache 500, out 250", u)
	}
	p, _ := usage.DefaultPrices().Lookup("gpt-5.6-luna")
	want := p.Cost(domain.TokenCounts{Input: 1000, Output: 250, CacheRead: 500})
	if want <= 0 || !near(u.CostUSD, want) {
		t.Errorf("cost = %v, want %v from the price table", u.CostUSD, want)
	}

	_, u, err = ParseJobOutput("codex", "no-such-model", stdout, nil)
	if err != nil || u.CostUSD != 0 || u.TokensOut != 250 {
		t.Errorf("unknown model: usage %+v, err %v; want tokens kept and cost 0", u, err)
	}

	_, _, err = ParseJobOutput("codex", "gpt-5.6-luna", fs1Codex(`{"type":"thread.started","thread_id":"t1"}`,
		`{"type":"turn.completed","usage":{"input_tokens":5,"cached_input_tokens":0,"output_tokens":1}}`), nil)
	if err == nil {
		t.Error("a codex run with no agent message parsed")
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// Stdout with no envelope is the reply as it is, with zero usage.
func TestFeedJobUsageNoEnvelope(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		reply, u, err := ParseJobOutput(agent, "", fs1Reply, nil)
		if err != nil || reply != fs1Reply {
			t.Errorf("%s: reply %q, err %v", agent, reply, err)
		}
		if u.TokensIn != 0 || u.CostUSD != 0 || u.Calls != 1 {
			t.Errorf("%s: usage = %+v, want zero tokens and one call", agent, u)
		}
	}
	if got := (JobUsage{Calls: 1, TokensIn: 2, CostUSD: 0.5, Duration: time.Second}).Add(JobUsage{Calls: 1, TokensIn: 3, CostUSD: 0.25, Duration: 2 * time.Second}); got.Calls != 2 || got.TokensIn != 5 || !near(got.CostUSD, 0.75) || got.Duration != 3*time.Second {
		t.Errorf("Add = %+v", got)
	}
}

// A batch sums what every run spent, the retry included, and stores no
// stdout; the job asks for JSON output.
func TestBatchCostSumsRuns(t *testing.T) {
	repo := repoFor(t)
	ev := &stubEvents{events: []domain.FeedEvent{slackEv(1, "direct", "D1")}}
	var outputs []string
	runs := 0
	m, err := NewManager(ManagerOptions{
		Events: ev, Store: repo, Now: func() time.Time { return t0 }, Dir: t.TempDir(), Agent: "claude", Model: "claude-opus-5-5",
		RunJob: func(_ context.Context, j agentjob.Job) (agentjob.JobResult, error) {
			outputs = append(outputs, j.Output)
			runs++
			if runs == 1 {
				return agentjob.JobResult{Stdout: fs1Claude(t, "no object here "+fs1Secret, 0.01, 100, 10, 0, 0, false), Duration: 3 * time.Second}, nil
			}
			return agentjob.JobResult{Stdout: fs1Claude(t, fs1Reply, 0.02, 200, 20, 50, 0, false), Duration: 4 * time.Second}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, o := range outputs {
		if o != agentjob.OutputJSON {
			t.Errorf("job output = %q, want %q", o, agentjob.OutputJSON)
		}
	}
	b, err := repo.GetFeedBatch(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if b.State != BatchDone || b.Summary != "two PRs merged" {
		t.Fatalf("batch = %+v", b)
	}
	if b.Calls != 2 || b.TokensIn != 300 || b.TokensOut != 30 || b.TokensCache != 50 || !near(b.CostUSD, 0.03) || b.DurationMS != 7000 {
		t.Errorf("batch cost = calls %d in %d out %d cache %d cost %v ms %d", b.Calls, b.TokensIn, b.TokensOut, b.TokensCache, b.CostUSD, b.DurationMS)
	}
	raw, _ := json.Marshal(b)
	if strings.Contains(string(raw), fs1Secret) || strings.Contains(string(raw), "total_cost_usd") {
		t.Errorf("batch stores stdout: %s", raw)
	}
}

// A failed batch keeps what its runs spent and never quotes stdout.
func TestBatchCostFailedKeepsSpend(t *testing.T) {
	repo := repoFor(t)
	ev := &stubEvents{events: []domain.FeedEvent{slackEv(1, "direct", "D1")}}
	m, err := NewManager(ManagerOptions{
		Events: ev, Store: repo, Now: func() time.Time { return t0 }, Dir: t.TempDir(), Agent: "claude",
		RunJob: func(context.Context, agentjob.Job) (agentjob.JobResult, error) {
			return agentjob.JobResult{Stdout: fs1Claude(t, fs1Secret, 0.04, 10, 1, 0, 0, false), Duration: time.Second}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = m.Tick(context.Background())
	b, err := repo.GetFeedBatch(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if b.State != BatchFailed || b.Calls != 2 || !near(b.CostUSD, 0.08) || b.DurationMS != 2000 {
		t.Errorf("failed batch = %+v, want two calls and their cost kept", b)
	}
	if strings.Contains(b.Error, fs1Secret) {
		t.Errorf("batch error quotes stdout: %q", b.Error)
	}
}
