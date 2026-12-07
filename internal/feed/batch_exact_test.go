package feed

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

func TestWriteBatchDirMasksExact(t *testing.T) {
	const val = "session-secret-123"
	dir := t.TempDir()
	in := BatchInput{
		Batch:     domain.FeedBatch{ID: 1},
		Events:    []domain.FeedEvent{{ID: 1, Body: "pasted " + val}},
		Context:   []SessionFacts{{ID: "s1", Name: "n", Todos: []string{"use " + val}}},
		Memory:    []MemoryBullet{{ID: "m1", Text: val}},
		Summaries: []string{val},
		Nonce:     "abcdef0123456789",
		Now:       time.Now(),
		Exact:     []string{val},
	}
	if err := WriteBatchDir(dir, in); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		if strings.Contains(string(b), val) {
			t.Fatalf("%s holds the value", e.Name())
		}
	}
}
