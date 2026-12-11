// Acceptance tests for B3. Do not edit.
//
// Spec: docs/specs/shared-memory.md 13.3. Run retains sessions before the
// split into each engine's repo bank, recalls for sessions at or after it,
// gives the top K items to a judge and reports per engine.
//
// Contract assumed:
//
//	type Turn = transcript.Item
//	type Session struct{ ID, Repo, Agent string; Start time.Time; Task string; Turns []Turn }
//	type Source interface{ Sessions(ctx, since time.Time, repos []string) ([]Session, error) }
//	type Recalled struct{ ID, Text string; Score float64 }
//	type Judge interface{ Score(ctx, later Session, items []Recalled) ([]int, error) }
//	type Config struct{ Since, Split time.Time; Repos []string; K, JudgeBudget, RecallBudget, RetainItems int;
//		Redactions []string; Now func() time.Time; Poll, RetainTimeout time.Duration }
//	type Report struct{ Since, Split time.Time; Train, Queries, Skipped, JudgeCalls int; Stopped string;
//		Engines []EngineReport }
//	type EngineReport struct{ Name string; Sessions int; MeanScore, HitRate float64;
//		RecallP50, RecallP95 time.Duration; Retains, RetainFailed int; HasSpend bool; RetainTokens int }
//	func Run(ctx, Config, Source, map[string]memory.Engine, Judge) (Report, error)
//	func Query(s Session) string
//	func ParseScores(out string, n int) ([]int, error)
//
// Run: go test ./internal/memory/eval

package eval_test

import (
	"context"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/memory"
	"github.com/bouwerp/aiman/internal/memory/eval"
	"github.com/bouwerp/aiman/internal/transcript"
)

const (
	evSecret = "s3cr3t-token-value-zz"
	evApp    = "repo:owner__app"
	evLib    = "repo:owner__lib"
)

var (
	evSince = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	evSplit = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
)

type evClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *evClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *evClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func evProse(seed string) string {
	return strings.Repeat(seed+" because the remote drops requests under load and we keep the retry loop ", 4)
}

func evTurns(user string, extra ...string) []eval.Turn {
	out := []eval.Turn{{ID: "u1", Kind: transcript.KindUser, Text: user}}
	for i, x := range extra {
		out = append(out, eval.Turn{ID: "a" + string(rune('0'+i)), Kind: transcript.KindAssistant, Text: x})
	}
	return out
}

func evSessions() []eval.Session {
	return []eval.Session{
		{ID: "old", Repo: "owner/app", Agent: "claude", Start: evSince.Add(-time.Hour),
			Turns: evTurns("old work", evProse("ancient"))},
		{ID: "pre1", Repo: "Owner/App", Agent: "claude", Start: evSince.Add(24 * time.Hour),
			Turns: evTurns("how do we deploy", evProse("use make deploy "+evSecret))},
		{ID: "pre2", Repo: "owner/lib", Agent: "codex", Start: evSince.Add(48 * time.Hour),
			Turns: evTurns("where is the parser", evProse("the parser lives in internal/parse"))},
		{ID: "post1", Repo: "owner/app", Agent: "claude", Start: evSplit, Task: "  fix the deploy retry  ",
			Turns: evTurns("please fix it", evProse("fixed"))},
		{ID: "post2", Repo: "owner/lib", Agent: "pi", Start: evSplit.Add(time.Hour),
			Turns: evTurns("  add a parser test  ", evProse("added"))},
		{ID: "post3", Repo: "other/x", Agent: "pi", Start: evSplit.Add(2 * time.Hour),
			Turns: evTurns("no train session in this repo", evProse("x"))},
	}
}

type evSource struct {
	sessions []eval.Session
	since    time.Time
	repos    []string
	reverse  bool
}

func (s *evSource) Sessions(_ context.Context, since time.Time, repos []string) ([]eval.Session, error) {
	s.since, s.repos = since, repos
	out := slices.Clone(s.sessions)
	if s.reverse {
		slices.Reverse(out)
	}
	return out, nil
}

type evCall struct {
	Method, Bank, Arg string
}

type evEngine struct {
	mu      sync.Mutex
	clock   *evClock
	latency time.Duration
	spend   bool
	hits    map[string][]memory.Hit
	calls   []evCall
	items   []memory.RetainItem
	queries []memory.RecallQuery
	opState string
}

func (e *evEngine) note(m, bank, arg string) {
	e.mu.Lock()
	e.calls = append(e.calls, evCall{m, bank, arg})
	e.mu.Unlock()
}

func (e *evEngine) of(m string) []evCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []evCall
	for _, c := range e.calls {
		if c.Method == m {
			out = append(out, c)
		}
	}
	return out
}

func (e *evEngine) Capabilities() memory.Caps               { return memory.Caps{Spend: e.spend} }
func (e *evEngine) Health(context.Context) error            { return nil }
func (e *evEngine) Version(context.Context) (string, error) { return "fake", nil }
func (e *evEngine) Banks(context.Context) ([]string, error) { return nil, nil }
func (e *evEngine) CreateBank(_ context.Context, bank string) error {
	e.note("CreateBank", bank, "")
	return nil
}
func (e *evEngine) Retain(_ context.Context, bank, op string, item memory.RetainItem) error {
	e.note("Retain", bank, op)
	e.mu.Lock()
	e.items = append(e.items, item)
	e.mu.Unlock()
	return nil
}
func (e *evEngine) Operation(_ context.Context, bank, op string) (string, error) {
	e.note("Operation", bank, op)
	if e.opState != "" {
		return e.opState, nil
	}
	return "completed", nil
}
func (e *evEngine) Recall(_ context.Context, bank string, q memory.RecallQuery) ([]memory.Hit, error) {
	e.note("Recall", bank, q.Query)
	e.clock.Add(e.latency)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.queries = append(e.queries, q)
	hits, ok := e.hits[bank]
	if !ok {
		return nil, memory.ErrNotFound
	}
	return slices.Clone(hits), nil
}
func (e *evEngine) Reflect(context.Context, string, string, []string) (memory.ReflectResult, error) {
	return memory.ReflectResult{}, memory.ErrUnsupported
}
func (e *evEngine) PageTree(context.Context, string) ([]memory.Page, error) {
	return nil, memory.ErrUnsupported
}
func (e *evEngine) ReadPage(context.Context, string, string) (memory.Page, error) {
	return memory.Page{}, memory.ErrUnsupported
}
func (e *evEngine) Forget(context.Context, string, string) error { return memory.ErrUnsupported }
func (e *evEngine) BankStats(_ context.Context, bank string) (memory.BankStatus, error) {
	return memory.BankStatus{ID: bank}, nil
}
func (e *evEngine) LLMTokensSince(_ context.Context, bank string, _ time.Time) (int, error) {
	e.note("LLMTokensSince", bank, "")
	return 500, nil
}

type evJudgeCall struct {
	Session string
	Items   []string
}

type evJudge struct {
	mu    sync.Mutex
	calls []evJudgeCall
	err   error
	bad   []int
}

func (j *evJudge) Score(_ context.Context, later eval.Session, items []eval.Recalled) ([]int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	var ids []string
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	j.calls = append(j.calls, evJudgeCall{later.ID, ids})
	if j.err != nil {
		return nil, j.err
	}
	if j.bad != nil {
		return j.bad, nil
	}
	out := make([]int, len(items))
	for i, it := range items {
		switch {
		case strings.Contains(it.Text, "retry"):
			out[i] = 3
		case strings.Contains(it.Text, "parser"):
			out[i] = 2
		}
	}
	return out, nil
}

type evRig struct {
	clock       *evClock
	alpha, beta *evEngine
	judge       *evJudge
	src         *evSource
	cfg         eval.Config
}

func newEvRig() *evRig {
	clock := &evClock{t: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)}
	alpha := &evEngine{clock: clock, latency: 10 * time.Millisecond, spend: true, hits: map[string][]memory.Hit{
		evApp: {
			{ID: "a1", Text: "use the retry loop", Score: 0.9},
			{ID: "a2", Text: "unrelated chatter", Score: 0.5},
			{ID: "a3", Text: "third item", Score: 0.1},
		},
		evLib: {{ID: "l1", Text: "the parser lives in internal/parse", Score: 0.8}},
	}}
	beta := &evEngine{clock: clock, latency: 30 * time.Millisecond, hits: map[string][]memory.Hit{
		evApp: {{ID: "b1", Text: "unrelated chatter", Score: 0.7}},
		evLib: {},
	}}
	return &evRig{clock: clock, alpha: alpha, beta: beta, judge: &evJudge{}, src: &evSource{sessions: evSessions()},
		cfg: eval.Config{Since: evSince, Split: evSplit, K: 2, Redactions: []string{evSecret}, Now: clock.Now,
			Poll: time.Millisecond, RetainTimeout: time.Second}}
}

func (r *evRig) run(t *testing.T) eval.Report {
	t.Helper()
	rep, err := eval.Run(context.Background(), r.cfg, r.src,
		map[string]memory.Engine{"beta": r.beta, "alpha": r.alpha}, r.judge)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func evNear(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestEvalRetainsOnlyTrainSessions(t *testing.T) {
	r := newEvRig()
	rep := r.run(t)
	if !r.src.since.Equal(evSince) {
		t.Fatalf("source since = %v", r.src.since)
	}
	for name, e := range map[string]*evEngine{"alpha": r.alpha, "beta": r.beta} {
		banks := map[string]bool{}
		for _, c := range e.of("CreateBank") {
			if banks[c.Bank] {
				t.Fatalf("%s: bank %s created twice", name, c.Bank)
			}
			banks[c.Bank] = true
		}
		if len(banks) != 2 || !banks[evApp] || !banks[evLib] {
			t.Fatalf("%s: banks %v, want app and lib", name, banks)
		}
		rc := e.of("Retain")
		if len(rc) != 2 || rc[0].Bank != evApp || rc[1].Bank != evLib {
			t.Fatalf("%s: retains %+v, want pre1 into app then pre2 into lib", name, rc)
		}
		e.mu.Lock()
		items := slices.Clone(e.items)
		e.mu.Unlock()
		for i, id := range []string{"pre1", "pre2"} {
			it := items[i]
			if it.DocumentID != "session:"+id || it.UpdateMode != "append" ||
				!slices.Contains(it.Tags, "session:"+id) || !slices.Contains(it.Tags, "kind:turns") {
				t.Fatalf("%s: item %d = %+v", name, i, it)
			}
			want := memory.NormaliseTurns(evSessions()[i+1].Turns, []string{evSecret}).Text
			if it.Content != want || want == "" {
				t.Fatalf("%s: content of %s is not NormaliseTurns' text", name, id)
			}
			if strings.Contains(it.Content, evSecret) {
				t.Fatalf("%s: secret retained", name)
			}
		}
		for _, it := range items {
			for _, post := range []string{"post1", "post2", "post3", "old"} {
				if it.DocumentID == "session:"+post {
					t.Fatalf("%s: retained %s", name, post)
				}
			}
		}
		// Every op polled once retained.
		ops := e.of("Operation")
		if len(ops) < 2 || ops[0].Arg != rc[0].Arg {
			t.Fatalf("%s: operations %+v", name, ops)
		}
	}
	if rep.Train != 2 {
		t.Fatalf("Train = %d, want 2", rep.Train)
	}
}

func TestEvalQueriesPostSplitWithTaskText(t *testing.T) {
	r := newEvRig()
	rep := r.run(t)
	for name, e := range map[string]*evEngine{"alpha": r.alpha, "beta": r.beta} {
		rc := e.of("Recall")
		if len(rc) != 2 {
			t.Fatalf("%s: recalls %+v, want 2", name, rc)
		}
		if rc[0].Bank != evApp || rc[0].Arg != "fix the deploy retry" {
			t.Fatalf("%s: first recall %+v, want app with the task text", name, rc[0])
		}
		if rc[1].Bank != evLib || rc[1].Arg != "add a parser test" {
			t.Fatalf("%s: second recall %+v, want lib with the first user prompt", name, rc[1])
		}
		e.mu.Lock()
		q := e.queries[0]
		e.mu.Unlock()
		if q.MaxTokens != memory.DefaultRecallBudget {
			t.Fatalf("%s: MaxTokens = %d", name, q.MaxTokens)
		}
	}
	if rep.Queries != 2 || rep.Skipped != 1 {
		t.Fatalf("Queries %d Skipped %d, want 2 and 1 (post3 has no train session)", rep.Queries, rep.Skipped)
	}
}

func TestEvalJudgeGetsTopK(t *testing.T) {
	r := newEvRig()
	rep := r.run(t)
	want := []evJudgeCall{
		{"post1", []string{"a1", "a2"}}, // alpha, K=2
		{"post1", []string{"b1"}},       // beta
		{"post2", []string{"l1"}},       // alpha; beta has no items, no call
	}
	if !reflect.DeepEqual(r.judge.calls, want) {
		t.Fatalf("judge calls = %+v, want %+v", r.judge.calls, want)
	}
	if rep.JudgeCalls != 3 || rep.Stopped != "" {
		t.Fatalf("JudgeCalls %d Stopped %q", rep.JudgeCalls, rep.Stopped)
	}
}

func TestEvalReportFields(t *testing.T) {
	r := newEvRig()
	rep := r.run(t)
	if !rep.Since.Equal(evSince) || !rep.Split.Equal(evSplit) {
		t.Fatalf("report times = %v %v", rep.Since, rep.Split)
	}
	if len(rep.Engines) != 2 || rep.Engines[0].Name != "alpha" || rep.Engines[1].Name != "beta" {
		t.Fatalf("engines = %+v, want alpha then beta", rep.Engines)
	}
	a, b := rep.Engines[0], rep.Engines[1]
	// alpha: post1 [3,0] mean 1.5 hit; post2 [2] mean 2 hit.
	if a.Sessions != 2 || !evNear(a.MeanScore, 1.75) || !evNear(a.HitRate, 1) {
		t.Fatalf("alpha = %+v", a)
	}
	// beta: post1 [0]; post2 no items scores 0.
	if b.Sessions != 2 || !evNear(b.MeanScore, 0) || !evNear(b.HitRate, 0) {
		t.Fatalf("beta = %+v", b)
	}
	if a.RecallP50 != 10*time.Millisecond || a.RecallP95 != 10*time.Millisecond {
		t.Fatalf("alpha latency p50 %v p95 %v", a.RecallP50, a.RecallP95)
	}
	if b.RecallP50 != 30*time.Millisecond || b.RecallP95 != 30*time.Millisecond {
		t.Fatalf("beta latency p50 %v p95 %v", b.RecallP50, b.RecallP95)
	}
	if a.Retains != 2 || a.RetainFailed != 0 || b.Retains != 2 {
		t.Fatalf("retains alpha %d/%d beta %d", a.Retains, a.RetainFailed, b.Retains)
	}
	if !a.HasSpend || a.RetainTokens != 1000 {
		t.Fatalf("alpha spend %v %d, want true 1000 (two banks)", a.HasSpend, a.RetainTokens)
	}
	if b.HasSpend || b.RetainTokens != 0 || len(r.beta.of("LLMTokensSince")) != 0 {
		t.Fatalf("beta spend %v %d, want false 0 and no spend read", b.HasSpend, b.RetainTokens)
	}
}

func TestEvalJudgeBudgetStops(t *testing.T) {
	r := newEvRig()
	r.cfg.JudgeBudget = 2
	rep := r.run(t)
	if rep.Stopped != "judge_budget" || rep.JudgeCalls != 2 || rep.Queries != 1 {
		t.Fatalf("Stopped %q JudgeCalls %d Queries %d, want judge_budget 2 1", rep.Stopped, rep.JudgeCalls, rep.Queries)
	}
	if len(r.judge.calls) != 2 {
		t.Fatalf("judge called %d times, budget 2", len(r.judge.calls))
	}
	for _, e := range rep.Engines {
		if e.Sessions != 1 {
			t.Fatalf("%s: Sessions %d, want 1", e.Name, e.Sessions)
		}
	}
	if a := rep.Engines[0]; !evNear(a.MeanScore, 1.5) {
		t.Fatalf("alpha mean %v, want 1.5 (post1 only)", a.MeanScore)
	}
}

func TestEvalDeterministic(t *testing.T) {
	r1 := newEvRig()
	rep1 := r1.run(t)
	r2 := newEvRig()
	r2.src.reverse = true
	rep2 := r2.run(t)
	if !reflect.DeepEqual(rep1, rep2) {
		t.Fatalf("reports differ:\n%+v\n%+v", rep1, rep2)
	}
	if !reflect.DeepEqual(r1.judge.calls, r2.judge.calls) {
		t.Fatal("judge call order depends on the source order")
	}
	strip := func(cs []evCall) []evCall {
		out := make([]evCall, 0, len(cs))
		for _, c := range cs {
			if c.Method == "Retain" || c.Method == "Operation" {
				c.Arg = "" // op ids are fresh
			}
			out = append(out, c)
		}
		return out
	}
	if !reflect.DeepEqual(strip(r1.alpha.calls), strip(r2.alpha.calls)) {
		t.Fatal("engine call order depends on the source order")
	}
}

func TestEvalReposFilter(t *testing.T) {
	r := newEvRig()
	r.cfg.Repos = []string{"OWNER/APP"}
	rep := r.run(t)
	for _, c := range r.alpha.calls {
		if c.Bank == evLib {
			t.Fatalf("lib touched with Repos = app: %+v", c)
		}
	}
	if rep.Train != 1 || rep.Queries != 1 {
		t.Fatalf("Train %d Queries %d, want 1 1", rep.Train, rep.Queries)
	}
}

func TestEvalRetainFailedCounted(t *testing.T) {
	r := newEvRig()
	r.alpha.opState = "failed"
	rep := r.run(t)
	if a := rep.Engines[0]; a.Retains != 0 || a.RetainFailed != 2 {
		t.Fatalf("alpha retains %d failed %d, want 0 2", a.Retains, a.RetainFailed)
	}
}

func TestEvalJudgeErrors(t *testing.T) {
	r := newEvRig()
	boom := errors.New("judge down")
	r.judge.err = boom
	_, err := eval.Run(context.Background(), r.cfg, r.src, map[string]memory.Engine{"alpha": r.alpha}, r.judge)
	if !errors.Is(err, boom) {
		t.Fatalf("Run = %v, want the judge's error", err)
	}
	for _, bad := range [][]int{{3}, {3, 4}, {-1, 0}} {
		r := newEvRig()
		r.judge.bad = bad
		if _, err := eval.Run(context.Background(), r.cfg, r.src, map[string]memory.Engine{"alpha": r.alpha}, r.judge); err == nil {
			t.Fatalf("scores %v for 2 items: want an error", bad)
		}
	}
}

func TestEvalQuery(t *testing.T) {
	cases := []struct {
		s    eval.Session
		want string
	}{
		{eval.Session{Task: "  the task \n"}, "the task"},
		{eval.Session{Turns: []eval.Turn{
			{Kind: transcript.KindAssistant, Text: "hello"},
			{Kind: transcript.KindUser, Text: "  first prompt "},
			{Kind: transcript.KindUser, Text: "second"},
		}}, "first prompt"},
		{eval.Session{Turns: []eval.Turn{{Kind: transcript.KindAssistant, Text: "only agent"}}}, ""},
	}
	for _, c := range cases {
		if got := eval.Query(c.s); got != c.want {
			t.Errorf("Query = %q, want %q", got, c.want)
		}
	}
}

func TestEvalParseScores(t *testing.T) {
	got, err := eval.ParseScores("thinking [1, 2] then the answer:\n[3, 0, 2]\n", 3)
	if err != nil || !slices.Equal(got, []int{3, 0, 2}) {
		t.Fatalf("ParseScores = %v, %v", got, err)
	}
	for _, bad := range []string{"no array here", "[3, 0]", "[3, 0, 4]", "[3, -1, 2]", `["a", 1, 2]`} {
		if _, err := eval.ParseScores(bad, 3); err == nil {
			t.Errorf("ParseScores(%q): want an error", bad)
		}
	}
}
