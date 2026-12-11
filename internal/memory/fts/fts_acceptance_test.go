// Acceptance tests for B2. Do not edit.
//
// Spec: docs/specs/shared-memory.md 13.2. An FTS5 memory engine in one SQLite
// file: chunks of at most ChunkTokens tokens, BM25 with a recency boost, the
// Hindsight tags_match meanings, a token budget, synchronous retain.
//
// Contract assumed:
//
//	const ChunkTokens = 256
//	const Version = "fts5-1"
//	const MaxHits = 100
//	type Options struct{ Now func() time.Time }
//	func Open(path string) (*Store, error)
//	func OpenWith(path string, o Options) (*Store, error)
//	func (s *Store) Close() error
//	// *Store implements memory.Engine (13.1)
//	func Tokens(s string) int // ceil(runes / 4)
//	func Chunk(text string, maxTokens int) []string
//	func Query(q string) string
//
// Run: go test ./internal/memory/fts

package fts_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/memory"
	"github.com/bouwerp/aiman/internal/memory/fts"
)

var _ memory.Engine = (*fts.Store)(nil)

const (
	ftsApp = "repo:owner__app"
	ftsLib = "repo:owner__lib"
)

type ftsClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *ftsClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *ftsClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func ftsOpen(t *testing.T) (*fts.Store, *ftsClock, string) {
	t.Helper()
	clock := &ftsClock{t: time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)}
	path := filepath.Join(t.TempDir(), "memory.db")
	s, err := fts.OpenWith(path, fts.Options{Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, clock, path
}

var ftsOp int

func ftsRetain(t *testing.T, s *fts.Store, bank, doc, text string, tags ...string) string {
	t.Helper()
	ftsOp++
	op := fmt.Sprintf("op%d", ftsOp)
	if err := s.Retain(context.Background(), bank, op, memory.RetainItem{Content: text, DocumentID: doc, Tags: tags}); err != nil {
		t.Fatalf("Retain %s: %v", doc, err)
	}
	return op
}

func ftsMustBank(t *testing.T, s *fts.Store, banks ...string) {
	t.Helper()
	for _, b := range banks {
		if err := s.CreateBank(context.Background(), b); err != nil {
			t.Fatal(err)
		}
	}
}

func ftsRecall(t *testing.T, s *fts.Store, bank string, q memory.RecallQuery) []memory.Hit {
	t.Helper()
	hits, err := s.Recall(context.Background(), bank, q)
	if err != nil {
		t.Fatalf("Recall %q: %v", q.Query, err)
	}
	return hits
}

func ftsTexts(hits []memory.Hit) []string {
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.Text)
	}
	return out
}

func TestFTSOpenCapsHealthVersion(t *testing.T) {
	s, _, _ := ftsOpen(t)
	ctx := context.Background()
	if got := s.Capabilities(); got != (memory.Caps{}) {
		t.Fatalf("caps = %+v, want all false", got)
	}
	if err := s.Health(ctx); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Version(ctx); err != nil || v != fts.Version {
		t.Fatalf("Version = %q, %v", v, err)
	}
	if fts.Version != "fts5-1" || fts.ChunkTokens != 256 || fts.MaxHits != 100 {
		t.Fatal("constants changed")
	}
	if n, err := s.LLMTokensSince(ctx, ftsApp, time.Time{}); n != 0 || err != nil {
		t.Fatalf("LLMTokensSince = %d, %v, want 0, nil", n, err)
	}
	if _, err := s.Reflect(ctx, ftsApp, "why", nil); !errors.Is(err, memory.ErrUnsupported) {
		t.Fatalf("Reflect = %v, want ErrUnsupported", err)
	}
	if _, err := s.PageTree(ctx, ftsApp); !errors.Is(err, memory.ErrUnsupported) {
		t.Fatalf("PageTree = %v, want ErrUnsupported", err)
	}
	if _, err := s.ReadPage(ctx, ftsApp, "p"); !errors.Is(err, memory.ErrUnsupported) {
		t.Fatalf("ReadPage = %v, want ErrUnsupported", err)
	}
}

func TestFTSOpenPlain(t *testing.T) {
	s, err := fts.Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestFTSBanks(t *testing.T) {
	s, _, _ := ftsOpen(t)
	ctx := context.Background()
	ftsMustBank(t, s, ftsLib, ftsApp, ftsApp)
	banks, err := s.Banks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(banks, []string{ftsApp, ftsLib}) {
		t.Fatalf("Banks = %v, want sorted and distinct", banks)
	}
	err = s.Retain(ctx, "repo:owner__none", "op-x", memory.RetainItem{Content: "text"})
	if !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Retain into an unknown bank = %v, want ErrNotFound", err)
	}
	if _, err := s.Recall(ctx, "repo:owner__none", memory.RecallQuery{Query: "text"}); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Recall of an unknown bank = %v, want ErrNotFound", err)
	}
	if _, err := s.BankStats(ctx, "repo:owner__none"); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("BankStats of an unknown bank = %v, want ErrNotFound", err)
	}
}

func TestFTSRetainIsSynchronous(t *testing.T) {
	s, _, _ := ftsOpen(t)
	ctx := context.Background()
	ftsMustBank(t, s, ftsApp)
	op := ftsRetain(t, s, ftsApp, "note:1", "the deploy script retries three times")
	st, err := s.Operation(ctx, ftsApp, op)
	if err != nil || st != "completed" {
		t.Fatalf("Operation = %q, %v, want completed", st, err)
	}
	st, err = s.Operation(ctx, ftsApp, "never-sent")
	if err != nil || st != "not_found" {
		t.Fatalf("Operation of unknown op = %q, %v, want not_found, nil", st, err)
	}
	// The same op again is a no-op.
	if err := s.Retain(ctx, ftsApp, op, memory.RetainItem{Content: "other text", DocumentID: "note:2"}); err != nil {
		t.Fatal(err)
	}
	bs, err := s.BankStats(ctx, ftsApp)
	if err != nil {
		t.Fatal(err)
	}
	if bs.Documents != 1 || bs.Facts != 1 {
		t.Fatalf("stats after a repeated op = %+v, want 1 document 1 chunk", bs)
	}
}

func TestFTSRecallRanksRelevantFirst(t *testing.T) {
	s, clock, _ := ftsOpen(t)
	ftsMustBank(t, s, ftsApp)
	ftsRetain(t, s, ftsApp, "note:a", "the deploy script writes its logs to the journal")
	ftsRetain(t, s, ftsApp, "note:b", "the deploy script uses a retry loop with a timeout of thirty seconds")
	ftsRetain(t, s, ftsApp, "note:c", "the deploy script reads its config from yaml")
	hits := ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "deploy retry timeout"})
	if len(hits) != 3 {
		t.Fatalf("hits = %v, want 3", ftsTexts(hits))
	}
	if !strings.Contains(hits[0].Text, "retry loop") {
		t.Fatalf("first hit = %q, want the retry doc", hits[0].Text)
	}
	for i, h := range hits {
		if h.Score <= 0 || h.Type != "world" || h.ID == "" {
			t.Fatalf("hit %d = %+v", i, h)
		}
		if i > 0 && h.Score > hits[i-1].Score {
			t.Fatalf("hits not sorted by score: %+v", hits)
		}
		if !h.MentionedAt.Equal(clock.Now()) {
			t.Fatalf("MentionedAt = %v, want the retain time", h.MentionedAt)
		}
	}
	none := ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "kubernetes"})
	if len(none) != 0 {
		t.Fatalf("unrelated query hits = %v", ftsTexts(none))
	}
}

func TestFTSRecencyBoost(t *testing.T) {
	s, clock, _ := ftsOpen(t)
	ftsMustBank(t, s, ftsApp)
	ftsRetain(t, s, ftsApp, "note:old", "flaky test in the parser package")
	clock.Add(60 * 24 * time.Hour)
	ftsRetain(t, s, ftsApp, "note:new", "flaky test in the parser package")
	hits := ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "flaky parser"})
	if len(hits) != 2 {
		t.Fatalf("hits = %d, want 2", len(hits))
	}
	if !hits[0].MentionedAt.After(hits[1].MentionedAt) {
		t.Fatalf("older chunk ranked first: %+v", hits)
	}
	if hits[0].Score <= hits[1].Score {
		t.Fatalf("scores = %v, %v, want the newer higher", hits[0].Score, hits[1].Score)
	}
	// rel * (1 + 0.5*2^0) vs rel * (1 + 0.5*2^-2): ratio 1.5 / 1.125.
	ratio := hits[0].Score / hits[1].Score
	if ratio < 1.33 || ratio > 1.34 {
		t.Fatalf("score ratio = %v, want 1.5/1.125", ratio)
	}
}

func TestFTSTagsMatch(t *testing.T) {
	s, _, _ := ftsOpen(t)
	ftsMustBank(t, s, ftsApp)
	ftsRetain(t, s, ftsApp, "note:a", "alpha shared word marker", "group:g1", "issue:X-1")
	ftsRetain(t, s, ftsApp, "note:b", "bravo shared word marker", "group:g1")
	ftsRetain(t, s, ftsApp, "note:c", "charlie shared word marker", "group:g2")
	ftsRetain(t, s, ftsApp, "note:d", "delta shared word marker")
	first := func(hits []memory.Hit) []string {
		var out []string
		for _, h := range hits {
			out = append(out, strings.Fields(h.Text)[0])
		}
		slices.Sort(out)
		return out
	}
	cases := []struct {
		match string
		tags  []string
		want  []string
	}{
		{"", nil, []string{"alpha", "bravo", "charlie", "delta"}},
		{"all", []string{"group:g1", "issue:X-1"}, []string{"alpha", "delta"}},
		{"all_strict", []string{"group:g1", "issue:X-1"}, []string{"alpha"}},
		{"any", []string{"issue:X-1", "group:g2"}, []string{"alpha", "charlie", "delta"}},
		{"any_strict", []string{"issue:X-1", "group:g2"}, []string{"alpha", "charlie"}},
		{"", []string{"group:g2"}, []string{"charlie", "delta"}}, // "" is any
		{"exact", []string{"group:g1"}, []string{"bravo"}},
	}
	for _, c := range cases {
		got := first(ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "shared marker", Tags: c.tags, TagsMatch: c.match}))
		if !slices.Equal(got, c.want) {
			t.Errorf("tags %v match %q = %v, want %v", c.tags, c.match, got, c.want)
		}
	}
	_, err := s.Recall(context.Background(), ftsApp, memory.RecallQuery{Query: "shared", Tags: []string{"group:g1"}, TagsMatch: "some"})
	if !errors.Is(err, memory.ErrInvalid) {
		t.Fatalf("bad tags_match = %v, want ErrInvalid", err)
	}
	hits := ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "alpha"})
	if len(hits) != 1 || !slices.Equal(hits[0].Tags, []string{"group:g1", "issue:X-1"}) {
		t.Fatalf("stored tags = %+v", hits)
	}
}

func TestFTSTagWithPipeIsInvalid(t *testing.T) {
	s, _, _ := ftsOpen(t)
	ftsMustBank(t, s, ftsApp)
	err := s.Retain(context.Background(), ftsApp, "op-pipe", memory.RetainItem{Content: "text here", Tags: []string{"a|b"}})
	if !errors.Is(err, memory.ErrInvalid) {
		t.Fatalf("tag with | = %v, want ErrInvalid", err)
	}
}

func TestFTSTypes(t *testing.T) {
	s, _, _ := ftsOpen(t)
	ftsMustBank(t, s, ftsApp)
	ftsRetain(t, s, ftsApp, "note:a", "make ci runs fmt vet test and lint")
	if n := len(ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "lint", Types: []string{"observation"}})); n != 0 {
		t.Fatalf("observation-only hits = %d, want 0", n)
	}
	if n := len(ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "lint", Types: []string{"world"}})); n != 1 {
		t.Fatalf("world hits = %d, want 1", n)
	}
	if n := len(ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "lint", Types: []string{"experience", "observation"}})); n != 1 {
		t.Fatalf("experience hits = %d, want 1", n)
	}
}

func TestFTSBankIsolation(t *testing.T) {
	s, _, _ := ftsOpen(t)
	ctx := context.Background()
	ftsMustBank(t, s, ftsApp, ftsLib)
	ftsRetain(t, s, ftsApp, "note:a", "release tags are pushed after main is green")
	ftsRetain(t, s, ftsLib, "note:b", "release tags are pushed after main is green")
	app := ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "release tags"})
	lib := ftsRecall(t, s, ftsLib, memory.RecallQuery{Query: "release tags"})
	if len(app) != 1 || len(lib) != 1 || app[0].ID == lib[0].ID {
		t.Fatalf("app %+v lib %+v, want one hit each with distinct ids", app, lib)
	}
	if err := s.Forget(ctx, ftsLib, app[0].ID); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Forget of app's chunk in lib = %v, want ErrNotFound", err)
	}
	if n := len(ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "release tags"})); n != 1 {
		t.Fatal("a forget in another bank removed the chunk")
	}
}

func TestFTSForget(t *testing.T) {
	s, _, _ := ftsOpen(t)
	ctx := context.Background()
	ftsMustBank(t, s, ftsApp)
	ftsRetain(t, s, ftsApp, "note:a", "never run tests that bind sockets under a long tmpdir")
	ftsRetain(t, s, ftsApp, "note:b", "sockets need short paths on macos")
	hits := ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "sockets"})
	if len(hits) != 2 {
		t.Fatalf("hits = %d", len(hits))
	}
	if err := s.Forget(ctx, ftsApp, hits[0].ID); err != nil {
		t.Fatal(err)
	}
	after := ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "sockets"})
	if len(after) != 1 || after[0].ID == hits[0].ID {
		t.Fatalf("after forget = %+v", after)
	}
	if err := s.Forget(ctx, ftsApp, hits[0].ID); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("second forget = %v, want ErrNotFound", err)
	}
	bs, err := s.BankStats(ctx, ftsApp)
	if err != nil {
		t.Fatal(err)
	}
	if bs.Documents != 1 || bs.Facts != 1 || bs.ID != ftsApp {
		t.Fatalf("stats = %+v, want 1 document 1 chunk", bs)
	}
}

func ftsLong(words int) string {
	var sb strings.Builder
	for i := 0; i < words; i++ {
		if i > 0 {
			if i%12 == 0 {
				sb.WriteString("\n")
			} else {
				sb.WriteString(" ")
			}
		}
		fmt.Fprintf(&sb, "word%d", i)
	}
	return sb.String()
}

func TestFTSStatsAppendReplace(t *testing.T) {
	s, _, _ := ftsOpen(t)
	ctx := context.Background()
	ftsMustBank(t, s, ftsApp)
	long := ftsLong(600) // about 1000 tokens
	want := len(fts.Chunk(long, fts.ChunkTokens))
	if want < 2 {
		t.Fatalf("Chunk gave %d chunks for a long text", want)
	}
	if err := s.Retain(ctx, ftsApp, "s-1", memory.RetainItem{Content: long, DocumentID: "session:s", UpdateMode: "append"}); err != nil {
		t.Fatal(err)
	}
	bs, _ := s.BankStats(ctx, ftsApp)
	if bs.Documents != 1 || bs.Facts != want {
		t.Fatalf("stats = %+v, want 1 document %d chunks", bs, want)
	}
	if err := s.Retain(ctx, ftsApp, "s-2", memory.RetainItem{Content: "more turns about the parser", DocumentID: "session:s", UpdateMode: "append"}); err != nil {
		t.Fatal(err)
	}
	bs, _ = s.BankStats(ctx, ftsApp)
	if bs.Documents != 1 || bs.Facts != want+1 {
		t.Fatalf("after append = %+v, want 1 document %d chunks", bs, want+1)
	}
	if err := s.Retain(ctx, ftsApp, "s-3", memory.RetainItem{Content: "replaced text", DocumentID: "session:s"}); err != nil {
		t.Fatal(err)
	}
	bs, _ = s.BankStats(ctx, ftsApp)
	if bs.Documents != 1 || bs.Facts != 1 {
		t.Fatalf("after replace = %+v, want 1 document 1 chunk", bs)
	}
	if n := len(ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "parser"})); n != 0 {
		t.Fatalf("replaced chunks still recalled: %d", n)
	}
	ftsRetain(t, s, ftsApp, "note:other", "another document")
	bs, _ = s.BankStats(ctx, ftsApp)
	if bs.Documents != 2 || bs.Facts != 2 {
		t.Fatalf("stats = %+v, want 2 documents 2 chunks", bs)
	}
	hits := ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "replaced"})
	if len(hits) != 1 || hits[0].ID != "s-3-0" {
		t.Fatalf("chunk id = %+v, want s-3-0", hits)
	}
}

func TestFTSChunk(t *testing.T) {
	if got := fts.Tokens("abcd"); got != 1 {
		t.Fatalf("Tokens(4 runes) = %d", got)
	}
	if got := fts.Tokens("abcde"); got != 2 {
		t.Fatalf("Tokens(5 runes) = %d", got)
	}
	if got := fts.Tokens("ééé"); got != 1 {
		t.Fatalf("Tokens counts runes, got %d", got)
	}
	if got := fts.Chunk("  \n\n ", 10); len(got) != 0 {
		t.Fatalf("Chunk of blank = %q", got)
	}
	text := ftsLong(500)
	chunks := fts.Chunk(text, 64)
	if len(chunks) < 2 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	for i, c := range chunks {
		if fts.Tokens(c) > 64 || strings.TrimSpace(c) != c || c == "" {
			t.Fatalf("chunk %d (%d tokens) = %q", i, fts.Tokens(c), c)
		}
	}
	if !slices.Equal(strings.Fields(strings.Join(chunks, " ")), strings.Fields(text)) {
		t.Fatal("chunks lost or reordered words")
	}
	// One line far over the limit splits at words.
	line := strings.Repeat("abc ", 200)
	for _, c := range fts.Chunk(line, 16) {
		if fts.Tokens(c) > 16 {
			t.Fatalf("chunk over limit: %q", c)
		}
	}
	// One word over the limit is cut.
	word := strings.Repeat("x", 300)
	parts := fts.Chunk(word, 10)
	if strings.Join(parts, "") != word {
		t.Fatal("a long word lost runes")
	}
	for _, c := range parts {
		if fts.Tokens(c) > 10 {
			t.Fatalf("cut piece over limit: %d tokens", fts.Tokens(c))
		}
	}
}

func TestFTSRecallBudget(t *testing.T) {
	s, _, _ := ftsOpen(t)
	ftsMustBank(t, s, ftsApp)
	for i := 0; i < 10; i++ {
		// about 100 tokens each
		ftsRetain(t, s, ftsApp, fmt.Sprintf("note:%d", i), "budget "+strings.Repeat(fmt.Sprintf("filler%d ", i), 50))
	}
	all := ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "budget"})
	if len(all) != 10 {
		t.Fatalf("no budget: %d hits, want 10", len(all))
	}
	cut := ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "budget", MaxTokens: 250})
	if len(cut) == 0 || len(cut) >= 10 {
		t.Fatalf("budget 250: %d hits", len(cut))
	}
	sum := 0
	for _, h := range cut {
		sum += fts.Tokens(h.Text)
	}
	if sum > 250 {
		t.Fatalf("hits hold %d tokens, budget 250", sum)
	}
	if next := fts.Tokens(all[len(cut)].Text); sum+next <= 250 {
		t.Fatalf("stopped early: %d + %d fits 250", sum, next)
	}
	for i := range cut {
		if cut[i].ID != all[i].ID {
			t.Fatal("budget cut changed the order")
		}
	}
}

func TestFTSMaxHits(t *testing.T) {
	s, _, _ := ftsOpen(t)
	ftsMustBank(t, s, ftsApp)
	for i := 0; i < fts.MaxHits+5; i++ {
		ftsRetain(t, s, ftsApp, fmt.Sprintf("note:%d", i), fmt.Sprintf("common item %d", i))
	}
	if n := len(ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "common"})); n != fts.MaxHits {
		t.Fatalf("hits = %d, want MaxHits", n)
	}
}

func TestFTSQuerySanitising(t *testing.T) {
	if got := fts.Query(`he said "Hi" to-day`); got != `"he" OR "said" OR "hi" OR "to" OR "day"` {
		t.Fatalf("Query = %s", got)
	}
	if got := fts.Query("Deploy deploy DEPLOY"); got != `"deploy"` {
		t.Fatalf("Query keeps distinct tokens: %s", got)
	}
	if got := fts.Query("  !!! ** "); got != "" {
		t.Fatalf("Query of no tokens = %q", got)
	}
	var many []string
	for i := 0; i < 40; i++ {
		many = append(many, fmt.Sprintf("t%d", i))
	}
	if got := strings.Count(fts.Query(strings.Join(many, " ")), " OR "); got != 31 {
		t.Fatalf("Query keeps %d tokens, want 32", got+1)
	}

	s, _, _ := ftsOpen(t)
	ftsMustBank(t, s, ftsApp)
	ftsRetain(t, s, ftsApp, "note:a", "column value with near and not operators")
	for _, q := range []string{`"unbalanced`, `a OR b AND NOT c`, `text:value`, `*`, `NEAR(x y)`, `-foo ^bar`,
		`(((`, `'single'`, `col:"x" OR`, "", "   ", "!!!"} {
		if _, err := s.Recall(context.Background(), ftsApp, memory.RecallQuery{Query: q}); err != nil {
			t.Errorf("Recall(%q) = %v, want no error", q, err)
		}
	}
	if n := len(ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: `NOT value`})); n != 1 {
		t.Fatalf("operator words are plain terms: %d hits, want 1", n)
	}
}

func TestFTSPersists(t *testing.T) {
	clock := &ftsClock{t: time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)}
	path := filepath.Join(t.TempDir(), "memory.db")
	s, err := fts.OpenWith(path, fts.Options{Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	ftsMustBank(t, s, ftsApp)
	ftsRetain(t, s, ftsApp, "note:a", "kept across a reopen")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := fts.OpenWith(path, fts.Options{Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s2.Close() })
	if n := len(ftsRecall(t, s2, ftsApp, memory.RecallQuery{Query: "reopen"})); n != 1 {
		t.Fatalf("after reopen: %d hits", n)
	}
}

func TestFTSConcurrent(t *testing.T) {
	s, _, _ := ftsOpen(t)
	ftsMustBank(t, s, ftsApp)
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			errs <- s.Retain(context.Background(), ftsApp, fmt.Sprintf("c%d", i),
				memory.RetainItem{Content: fmt.Sprintf("concurrent item %d", i), DocumentID: fmt.Sprintf("note:%d", i)})
		}(i)
		go func() {
			defer wg.Done()
			_, err := s.Recall(context.Background(), ftsApp, memory.RecallQuery{Query: "concurrent"})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := len(ftsRecall(t, s, ftsApp, memory.RecallQuery{Query: "concurrent"})); n != 20 {
		t.Fatalf("hits = %d, want 20", n)
	}
}
