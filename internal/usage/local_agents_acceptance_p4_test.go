//go:build acceptance_p4

package usage

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

// Acceptance tests for docs/specs/local-agents.md §5 (piece P4). Do not edit.

func TestP4KindForQwenPath(t *testing.T) {
	if KindQwen != "qwen" {
		t.Fatalf("KindQwen = %q", KindQwen)
	}
	if got := KindForPath("/home/u/.qwen/projects/-home-u-repo/chats/abc.jsonl"); got != KindQwen {
		t.Fatalf("KindForPath = %q", got)
	}
}

func TestP4ParseQwen(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "qwen_session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, _ := f.Stat()
	recs, consumed, err := ParseQwen(f)
	if err != nil {
		t.Fatal(err)
	}
	if consumed != st.Size() {
		t.Errorf("consumed %d of %d", consumed, st.Size())
	}
	if len(recs) != 2 {
		t.Fatalf("recs = %+v", recs)
	}
	want := []domain.TokenCounts{
		{Input: 14188, Output: 92, CacheRead: 0},
		{Input: 211, Output: 88, CacheRead: 14258},
	}
	for i, r := range recs {
		if r.Tokens != want[i] {
			t.Errorf("rec %d tokens = %+v, want %+v", i, r.Tokens, want[i])
		}
		if r.Model != "Qwen3.6-35B-A3B-UD-Q4_K_M.gguf" || r.ID == "" || r.At.IsZero() {
			t.Errorf("rec %d = %+v", i, r)
		}
	}
}
