// Package eval replays a host's transcripts through memory engines and asks
// a judge which recalled items would have helped a later session (spec 13.3).
// It measures recall usefulness, not task outcome.
package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/bouwerp/aiman/internal/memory"
	"github.com/bouwerp/aiman/internal/redact"
	"github.com/bouwerp/aiman/internal/transcript"
)

// Turn is one transcript item.
type Turn = transcript.Item

// Session is one stored session with its transcript.
type Session struct {
	ID, Repo, Agent string // Repo is owner/name
	Start           time.Time
	Task            string // "" when the source has none
	Turns           []Turn
}

// Source lists sessions that started at or after since, in repos (empty: all).
type Source interface {
	Sessions(ctx context.Context, since time.Time, repos []string) ([]Session, error)
}

// Recalled is one recalled item given to the judge.
type Recalled struct {
	ID, Text string
	Score    float64
}

// Judge scores each item 0 to 3 for how much it would have helped later.
type Judge interface {
	Score(ctx context.Context, later Session, items []Recalled) ([]int, error)
}

// Config tunes one Run.
type Config struct {
	Since, Split  time.Time
	Repos         []string // owner/name, case ignored; empty is all
	K             int      // items per recall given to the judge; 0 is 8
	JudgeBudget   int      // most Judge.Score calls; 0 is no limit
	RecallBudget  int      // RecallQuery.MaxTokens; 0 is memory.DefaultRecallBudget
	RetainItems   int      // transcript items per retain; 0 is 40
	Redactions    []string // exact values to mask (memory.NormaliseTurns)
	Now           func() time.Time
	Poll          time.Duration // operation poll; 0 is 2s
	RetainTimeout time.Duration // per operation; 0 is 10m
	MaxTrain      int           // newest train sessions kept; 0 is all
	MaxQueries    int           // query sessions evaluated before stopping; 0 is all
	// MaxRetainTokens stops retaining into an engine with spend counts once
	// LLMTokensSince(run start) passes it; the remaining retains count as
	// Skipped. 0 is no limit.
	MaxRetainTokens int
}

// Defaults of Config's zero fields.
const (
	DefaultK             = 8
	DefaultRetainItems   = 40
	DefaultPoll          = 2 * time.Second
	DefaultRetainTimeout = 10 * time.Minute
	// MaxRetainErrors bounds EngineReport.RetainErrors.
	MaxRetainErrors = 5
	// maxRetainErrorLen bounds one RetainErrors line, in bytes.
	maxRetainErrorLen = 300
	// StoppedJudgeBudget is Report.Stopped when the judge budget ran out.
	StoppedJudgeBudget = "judge_budget"
)

// Report is what one Run measured.
type Report struct {
	Since, Split time.Time
	Train        int // sessions retained (Start before Split)
	Queries      int // sessions evaluated
	Skipped      int // query sessions with no query text or no train session in their repo
	JudgeCalls   int
	Stopped      string         // "" or "judge_budget"
	Engines      []EngineReport // sorted by Name
}

// EngineReport is one engine's part of a Report.
type EngineReport struct {
	Name                  string
	Sessions              int
	MeanScore             float64
	HitRate               float64
	RecallP50, RecallP95  time.Duration
	Retains, RetainFailed int
	RetainSkipped         int  // retains not sent because MaxRetainTokens was spent
	HasSpend              bool // Capabilities().Spend
	RetainTokens          int  // with HasSpend: LLMTokensSince(run start) summed over trained banks
	// RetainErrors holds the first MaxRetainErrors retain failures, one
	// redacted line each.
	RetainErrors []string `json:",omitempty"`
}

func (c Config) withDefaults() Config {
	if c.K <= 0 {
		c.K = DefaultK
	}
	if c.RecallBudget <= 0 {
		c.RecallBudget = memory.DefaultRecallBudget
	}
	if c.RetainItems <= 0 {
		c.RetainItems = DefaultRetainItems
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Poll <= 0 {
		c.Poll = DefaultPoll
	}
	if c.RetainTimeout <= 0 {
		c.RetainTimeout = DefaultRetainTimeout
	}
	return c
}

// banked is a session with its repo bank.
type banked struct {
	Session
	bank string
}

// engineRun is one engine's state during a Run.
type engineRun struct {
	name      string
	eng       memory.Engine
	report    EngineReport
	banks     []string // trained banks, in creation order
	scores    []float64
	hits      int
	latencies []time.Duration
}

// Run retains the sessions before cfg.Split into each engine, recalls for
// the sessions at or after it and has j score the top K items. The same
// inputs give the same Report and call order, whatever order src answers in.
func Run(ctx context.Context, cfg Config, src Source, engines map[string]memory.Engine, j Judge) (Report, error) {
	cfg = cfg.withDefaults()
	runStart := cfg.Now()
	rep := Report{Since: cfg.Since, Split: cfg.Split}

	all, err := src.Sessions(ctx, cfg.Since, cfg.Repos)
	if err != nil {
		return rep, fmt.Errorf("memory eval: sessions: %w", err)
	}
	train, query := split(selectSessions(all, cfg), cfg.Split)
	if cfg.MaxTrain > 0 && len(train) > cfg.MaxTrain {
		train = train[len(train)-cfg.MaxTrain:]
	}
	rep.Train = len(train)

	runs := engineRuns(engines)
	trainedBanks := map[string]bool{}
	for _, s := range train {
		trainedBanks[s.bank] = true
	}
	for _, er := range runs {
		if err := retainAll(ctx, cfg, er, train, runStart); err != nil {
			return rep, err
		}
		if err := readSpend(ctx, er, runStart); err != nil {
			return rep, err
		}
	}

	for _, s := range query {
		if cfg.MaxQueries > 0 && rep.Queries >= cfg.MaxQueries {
			break
		}
		q := Query(s.Session)
		if q == "" || !trainedBanks[s.bank] {
			rep.Skipped++
			continue
		}
		items, lat, err := recallAll(ctx, cfg, runs, s.bank, q)
		if err != nil {
			return rep, err
		}
		need := 0
		for _, it := range items {
			if len(it) > 0 {
				need++
			}
		}
		if cfg.JudgeBudget > 0 && cfg.JudgeBudget-rep.JudgeCalls < need {
			rep.Stopped = StoppedJudgeBudget
			break
		}
		for i, er := range runs {
			score, hit := 0.0, false
			if len(items[i]) > 0 {
				scores, err := j.Score(ctx, s.Session, items[i])
				rep.JudgeCalls++
				if err != nil {
					return rep, fmt.Errorf("memory eval: judge (%s, session %s): %w", er.name, s.ID, err)
				}
				if err := checkScores(scores, len(items[i])); err != nil {
					return rep, fmt.Errorf("memory eval: judge (%s, session %s): %w", er.name, s.ID, err)
				}
				score, hit = meanScore(scores)
			}
			er.scores = append(er.scores, score)
			if hit {
				er.hits++
			}
			er.latencies = append(er.latencies, lat[i])
		}
		rep.Queries++
	}

	for _, er := range runs {
		rep.Engines = append(rep.Engines, er.finish())
	}
	return rep, nil
}

// selectSessions drops sessions before Since, outside Repos or with a repo
// RepoBank refuses, and sorts the rest by Start, then ID.
func selectSessions(all []Session, cfg Config) []banked {
	want := map[string]bool{}
	for _, r := range cfg.Repos {
		want[strings.ToLower(r)] = true
	}
	var out []banked
	for _, s := range all {
		if s.Start.Before(cfg.Since) {
			continue
		}
		if len(want) > 0 && !want[strings.ToLower(s.Repo)] {
			continue
		}
		bank, err := memory.RepoBank(s.Repo)
		if err != nil {
			continue
		}
		out = append(out, banked{Session: s, bank: bank})
	}
	sort.SliceStable(out, func(a, b int) bool {
		if !out[a].Start.Equal(out[b].Start) {
			return out[a].Start.Before(out[b].Start)
		}
		return out[a].ID < out[b].ID
	})
	return out
}

func split(ss []banked, at time.Time) (train, query []banked) {
	for _, s := range ss {
		if s.Start.Before(at) {
			train = append(train, s)
		} else {
			query = append(query, s)
		}
	}
	return train, query
}

func engineRuns(engines map[string]memory.Engine) []*engineRun {
	names := make([]string, 0, len(engines))
	for n := range engines {
		names = append(names, n)
	}
	slices.Sort(names)
	runs := make([]*engineRun, 0, len(names))
	for _, n := range names {
		runs = append(runs, &engineRun{name: n, eng: engines[n], report: EngineReport{Name: n}})
	}
	return runs
}

// retainAll retains every train session's turns into er's engine.
func retainAll(ctx context.Context, cfg Config, er *engineRun, train []banked, runStart time.Time) error {
	created := map[string]bool{}
	capped := false
	for _, s := range train {
		if !created[s.bank] {
			if err := er.eng.CreateBank(ctx, s.bank); err != nil {
				return fmt.Errorf("memory eval: %s: create bank %s: %w", er.name, s.bank, err)
			}
			created[s.bank] = true
			er.banks = append(er.banks, s.bank)
		}
		for from := 0; from < len(s.Turns); from += cfg.RetainItems {
			batch := s.Turns[from:min(from+cfg.RetainItems, len(s.Turns))]
			text := memory.NormaliseTurns(batch, cfg.Redactions).Text
			if text == "" {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if !capped && cfg.MaxRetainTokens > 0 && er.eng.Capabilities().Spend {
				spent := 0
				for _, bank := range er.banks {
					n, err := er.eng.LLMTokensSince(ctx, bank, runStart)
					if err != nil {
						return fmt.Errorf("memory eval: %s: spend of %s: %w", er.name, bank, err)
					}
					spent += n
				}
				capped = spent >= cfg.MaxRetainTokens
			}
			if capped {
				er.report.RetainSkipped++
				continue
			}
			if err := retainOne(ctx, cfg, er.eng, s, text); err != nil {
				er.report.RetainFailed++
				er.noteRetainError(err, cfg.Redactions)
			} else {
				er.report.Retains++
			}
		}
	}
	return nil
}

// retainOne sends one retain and polls its operation until it completes.
// The error says why it did not.
func retainOne(ctx context.Context, cfg Config, eng memory.Engine, s banked, text string) error {
	op := newOpID()
	item := memory.RetainItem{
		Content:    text,
		DocumentID: "session:" + s.ID,
		UpdateMode: "append",
		Tags:       []string{"session:" + s.ID, "kind:turns"},
		Entities:   []memory.Entity{{Text: s.Repo}},
	}
	if err := eng.Retain(ctx, s.bank, op, item); err != nil {
		return fmt.Errorf("retain: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, cfg.RetainTimeout)
	defer cancel()
	state, lastErr := "", error(nil)
	for {
		st, err := eng.Operation(pctx, s.bank, op)
		if err == nil {
			state, lastErr = st, nil
			switch st {
			case "completed":
				return nil
			case "failed", "cancelled", "not_found":
				return fmt.Errorf("operation %s", st)
			}
		} else {
			lastErr = err
		}
		select {
		case <-pctx.Done():
			switch {
			case lastErr != nil:
				return fmt.Errorf("operation not done after %s: %w", cfg.RetainTimeout, lastErr)
			case state != "":
				return fmt.Errorf("operation still %s after %s", state, cfg.RetainTimeout)
			}
			return fmt.Errorf("operation not done after %s", cfg.RetainTimeout)
		case <-time.After(cfg.Poll):
		}
	}
}

// noteRetainError keeps err as one redacted line while fewer than
// MaxRetainErrors are kept.
func (er *engineRun) noteRetainError(err error, redactions []string) {
	if len(er.report.RetainErrors) >= MaxRetainErrors {
		return
	}
	er.report.RetainErrors = append(er.report.RetainErrors, retainErrorLine(err, redactions))
}

// retainErrorLine is err's text through redact.Line, on one line, cut to
// maxRetainErrorLen bytes on a rune boundary.
func retainErrorLine(err error, redactions []string) string {
	line := strings.Join(strings.Fields(err.Error()), " ")
	line, _ = redact.Line(line, redactions)
	if len(line) <= maxRetainErrorLen {
		return line
	}
	cut := maxRetainErrorLen
	for cut > 0 && !utf8.RuneStart(line[cut]) {
		cut--
	}
	return line[:cut] + "…"
}

// newOpID is a random UUID: Hindsight 1.3.2 answers 422 to an
// operation_id that is not one, as the broker's ids are.
func newOpID() string {
	return uuid.NewString()
}

func readSpend(ctx context.Context, er *engineRun, since time.Time) error {
	er.report.HasSpend = er.eng.Capabilities().Spend
	if !er.report.HasSpend {
		return nil
	}
	for _, bank := range er.banks {
		n, err := er.eng.LLMTokensSince(ctx, bank, since)
		if err != nil {
			return fmt.Errorf("memory eval: %s: spend of %s: %w", er.name, bank, err)
		}
		er.report.RetainTokens += n
	}
	return nil
}

// recallAll recalls q in bank from every engine, in order, and returns each
// engine's first K items and recall latency.
func recallAll(ctx context.Context, cfg Config, runs []*engineRun, bank, q string) ([][]Recalled, []time.Duration, error) {
	items := make([][]Recalled, len(runs))
	lat := make([]time.Duration, len(runs))
	for i, er := range runs {
		start := cfg.Now()
		hits, err := er.eng.Recall(ctx, bank, memory.RecallQuery{Query: q, MaxTokens: cfg.RecallBudget})
		lat[i] = cfg.Now().Sub(start)
		if err != nil && !errors.Is(err, memory.ErrNotFound) {
			return nil, nil, fmt.Errorf("memory eval: %s: recall in %s: %w", er.name, bank, err)
		}
		for _, h := range hits[:min(len(hits), cfg.K)] {
			items[i] = append(items[i], Recalled{ID: h.ID, Text: h.Text, Score: h.Score})
		}
	}
	return items, lat, nil
}

func checkScores(scores []int, n int) error {
	if len(scores) != n {
		return fmt.Errorf("got %d scores for %d items", len(scores), n)
	}
	for _, s := range scores {
		if s < 0 || s > 3 {
			return fmt.Errorf("score %d is outside 0..3", s)
		}
	}
	return nil
}

// meanScore is the mean of scores and whether any is 2 or more.
func meanScore(scores []int) (float64, bool) {
	sum, hit := 0, false
	for _, s := range scores {
		sum += s
		hit = hit || s >= 2
	}
	return float64(sum) / float64(len(scores)), hit
}

func (er *engineRun) finish() EngineReport {
	r := er.report
	r.Sessions = len(er.scores)
	if r.Sessions > 0 {
		sum := 0.0
		for _, s := range er.scores {
			sum += s
		}
		r.MeanScore = sum / float64(r.Sessions)
		r.HitRate = float64(er.hits) / float64(r.Sessions)
	}
	r.RecallP50 = percentile(er.latencies, 0.50)
	r.RecallP95 = percentile(er.latencies, 0.95)
	return r
}

// percentile is the nearest-rank percentile: sorted[ceil(q*n)-1].
func percentile(d []time.Duration, q float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	s := slices.Clone(d)
	slices.Sort(s)
	i := int(math.Ceil(q*float64(len(s)))) - 1
	return s[max(0, min(i, len(s)-1))]
}

// Query is the session's trimmed Task, else the first user item's trimmed
// text, else "".
func Query(s Session) string {
	if t := strings.TrimSpace(s.Task); t != "" {
		return t
	}
	for _, it := range s.Turns {
		if it.Kind == transcript.KindUser && !it.Hidden {
			if t := strings.TrimSpace(it.Text); t != "" {
				return t
			}
		}
	}
	return ""
}

// ParseScores reads the last JSON array of integers in out. It must hold
// exactly n scores, each 0 to 3.
func ParseScores(out string, n int) ([]int, error) {
	for i := strings.LastIndexByte(out, '['); i >= 0; i = strings.LastIndexByte(out[:i], '[') {
		var scores []int
		if json.NewDecoder(strings.NewReader(out[i:])).Decode(&scores) != nil {
			continue
		}
		if err := checkScores(scores, n); err != nil {
			return nil, fmt.Errorf("memory eval: judge answer: %w", err)
		}
		return scores, nil
	}
	return nil, errors.New("memory eval: judge answer holds no JSON array of integers")
}
