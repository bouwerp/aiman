package memory

import (
	"context"
	"testing"
)

func TestRecallParallelKeepsOrderAndBudget(t *testing.T) {
	e := &eiEngine{caps: eiAllCaps, hits: map[string][]Hit{
		HostBank:          {{ID: "h1", Text: "host fact", Type: "world", Score: 0.4}},
		"repo:owner__app": {{ID: "r1", Text: "repo fact", Type: "world", Score: 0.4}},
	}}
	b := eiBroker(t, e, nil, Config{})
	for i := 0; i < 20; i++ {
		res, err := b.Recall(context.Background(), Caller{Operator: true},
			RecallRequest{Query: "q", Repo: "owner/app", BudgetTokens: 123})
		if err != nil {
			t.Fatal(err)
		}
		// Equal scores: the stable sort keeps bank order, host first.
		if len(res.Items) != 2 || res.Items[0].ID != "h1" || res.Items[1].ID != "r1" {
			t.Fatalf("items = %+v, want h1 then r1", res.Items)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, q := range e.queries {
		if q.MaxTokens != 123 {
			t.Fatalf("budget %d, want 123 for each bank", q.MaxTokens)
		}
	}
}
