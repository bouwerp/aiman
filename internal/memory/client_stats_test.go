package memory

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/memory/memorytest"
)

// llm_stats_1d.json is a real Hindsight 1.3.2 answer to
// GET /v1/default/banks/{bank}/llm-requests/stats?call_type=llm&period=1d,
// captured from a throwaway engine; it holds no credential.
func readStatsFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/llm_stats_1d.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestLLMStatsRealShapeCountsOverlappingBuckets(t *testing.T) {
	var s llmStats
	if err := json.Unmarshal(readStatsFixture(t), &s); err != nil {
		t.Fatal(err)
	}
	const spent = 1777351
	for _, tc := range []struct {
		since string
		want  int
	}{
		{"2026-12-11T07:00:00Z", spent}, // before the bucket
		{"2026-12-11T08:00:00Z", spent}, // at its start
		{"2026-12-11T08:37:12Z", spent}, // inside it: the eval's run start
		{"2026-12-11T09:00:00Z", 0},     // at its end
	} {
		since, _ := time.Parse(time.RFC3339, tc.since)
		if got := s.tokensSince(since); got != tc.want {
			t.Errorf("since %s: %d, want %d", tc.since, got, tc.want)
		}
	}
}

func TestLLMStatsCountsThoughtsAndDayBuckets(t *testing.T) {
	var s llmStats
	raw := `{"trunc":"day","buckets":[{"time":"2026-12-10T00:00:00+00:00","tokens":{"total":100,"thoughts":20}}]}`
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 12, 10, 18, 0, 0, 0, time.UTC)
	if got := s.tokensSince(since); got != 120 {
		t.Fatalf("day bucket: %d, want 120", got)
	}
}

func TestClientLLMTokensSinceReadsRealAnswer(t *testing.T) {
	body := readStatsFixture(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/default/banks/b4test/llm-requests/stats" ||
			r.URL.Query().Get("call_type") != "llm" || r.URL.Query().Get("period") != "1d" {
			http.Error(w, "unexpected "+r.URL.String(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "k", nil)
	since := time.Date(2026, 12, 11, 8, 37, 0, 0, time.UTC)
	n, err := c.LLMTokensSince(context.Background(), "b4test", since)
	if err != nil || n != 1777351 {
		t.Fatalf("LLMTokensSince = %d, %v; want 1777351", n, err)
	}
}

// The spend Hindsight reports for the current hour trips the cap even though
// its bucket starts before the broker's clock.
func TestBrokerCapTripsOnCurrentHourSpend(t *testing.T) {
	r := accRig(t, Config{DailyRetainTokens: 1000})
	ctx := context.Background()
	r.h.AddBank(accBankApp)
	r.h.SetLLM(accBankApp, memorytest.Bucket{Time: r.clock.Now().Add(-10 * time.Minute), Tokens: 1500})
	if _, err := r.b.Reflect(ctx, accAs(accSessA()), "why?", ""); !errors.Is(err, ErrBudget) {
		t.Fatalf("reflect over the cap: %v", err)
	}
	st, err := r.b.Status(ctx)
	if err != nil || st.Today.Tokens != 1500 {
		t.Fatalf("status %+v %v", st, err)
	}
}
