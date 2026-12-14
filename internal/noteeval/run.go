package noteeval

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite" // the eval's scratch database

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/domain"
)

// Source lists sessions that started at or after since, in repos (empty: all).
type Source interface {
	Sessions(ctx context.Context, since time.Time, repos []string) ([]Session, error)
}

// Config tunes one Run.
type Config struct {
	Since, Split time.Time
	Repos        []string // owner/name, case ignored; empty is all
	K            int      // injected notes per session given to the judge; 0 is 8
	JudgeBudget  int      // most judge calls; 0 is no limit
	MaxQueries   int      // sessions replayed; 0 is all
	HarmSample   int      // notes in the harm sample; 0 is 20
	Seed         int64
	Redactions   []string
}

// Defaults of Config's zero fields.
const (
	DefaultK          = 8
	DefaultHarmSample = 20
	// StoppedJudgeBudget is Report.Stopped when the judge budget ran out.
	StoppedJudgeBudget = "judge_budget"
)

// Report is what one Run measured.
type Report struct {
	Since, Split time.Time
	Corpus       CorpusCounts
	Sessions     int // sessions replayed
	Skipped      int // sessions with no query text
	Injected     int // injections across all replays
	Judged       int // distinct notes the judge scored
	JudgeCalls   int
	JudgeErrors  int    // judge replies with no usable scores; those sessions are left out
	Stopped      string // "" or "judge_budget"
	MeanScore    float64
	HitRate      float64 // share of judged injections scored 2 or more
	HarmSampled  int
	HarmRate     float64
	Decision     Decision
}

// CorpusCounts is Corpus sizes.
type CorpusCounts struct{ Agent, Native, Handover, Episodes, Dropped int }

func (c Config) withDefaults() Config {
	if c.K <= 0 {
		c.K = DefaultK
	}
	if c.HarmSample <= 0 {
		c.HarmSample = DefaultHarmSample
	}
	return c
}

// EvalNotes is a scratch note store with a clock the replay moves.
type EvalNotes struct {
	Notes  *contextstore.Notes
	SetNow func(time.Time)
	Close  func()
}

// OpenEvalNotes opens an empty note store under dir (a scratch directory).
func OpenEvalNotes(ctx context.Context, dir string) (*EvalNotes, error) {
	db, err := sql.Open("sqlite", filepath.Join(dir, "notes.db"))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	n, err := contextstore.OpenNotes(ctx, contextstore.NotesOptions{
		Root: filepath.Join(dir, "context"), DB: db, Reader: db, Now: func() time.Time { return now },
	})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &EvalNotes{Notes: n, SetNow: func(t time.Time) { now = t }, Close: func() { _ = db.Close() }}, nil
}

// Load puts the corpus into the store as it stood before the split and
// returns the ids a note has in the store, by the id it had on the host.
func Load(ctx context.Context, en *EvalNotes, c Corpus, sources map[string]domain.NoteSource) (map[string]string, error) {
	ids := map[string]string{}
	var all []domain.ContextEntry
	for _, g := range [][]domain.ContextEntry{c.Agent, c.Native, c.Handover, c.Episodes} {
		all = append(all, g...)
	}
	// Oldest first, so a note's supersedes target already has its store id.
	sort.SliceStable(all, func(i, j int) bool { return all[i].CreatedAt.Before(all[j].CreatedAt) })
	for _, e := range all {
		src := sources[e.ID]
		if src == "" {
			src = domain.NoteSourceUnknown
		}
		orig := e.ID
		e.ID = ""
		// Store ids differ from host ids; a target outside the corpus is dropped.
		e.Supersedes = ids[e.Supersedes]
		en.SetNow(e.CreatedAt)
		res, err := en.Notes.Put(ctx, contextstore.PutRequest{
			Entry: e,
			Prov:  domain.NoteProvenance{Source: src, Taint: domain.NoteTaintClean, Repo: repoOf(e)},
		})
		if err != nil {
			return nil, fmt.Errorf("noteeval: load note %s: %w", orig, err)
		}
		ids[orig] = res.Entry.ID
	}
	return ids, nil
}

func repoOf(e domain.ContextEntry) string {
	if e.Namespace == domain.ContextNSRepo {
		return e.Key
	}
	return ""
}

// selectSessions drops sessions outside Repos and sorts the rest by Start, then ID.
func selectSessions(all []Session, cfg Config) []Session {
	want := map[string]bool{}
	for _, r := range cfg.Repos {
		want[strings.ToLower(r)] = true
	}
	var out []Session
	for _, s := range all {
		if s.Start.Before(cfg.Since) || (len(want) > 0 && !want[strings.ToLower(s.Repo)]) || s.Repo == "" {
			continue
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(a, b int) bool {
		if !out[a].Start.Equal(out[b].Start) {
			return out[a].Start.Before(out[b].Start)
		}
		return out[a].ID < out[b].ID
	})
	return out
}

// Run replays the sessions at or after cfg.Split against en, which holds the
// corpus (see Load), judges what each pack injected and applies the rule.
// ids maps a session's Gets (host ids) to store ids. The same inputs give the
// same Report and call order, whatever order src answers in.
func Run(ctx context.Context, cfg Config, src Source, en *EvalNotes, ids map[string]string, c Corpus, j Judge) (Report, error) {
	cfg = cfg.withDefaults()
	rep := Report{Since: cfg.Since, Split: cfg.Split, Corpus: CorpusCounts{
		Agent: len(c.Agent), Native: len(c.Native), Handover: len(c.Handover), Episodes: len(c.Episodes), Dropped: c.Dropped,
	}}
	all, err := src.Sessions(ctx, cfg.Since, cfg.Repos)
	if err != nil {
		return rep, fmt.Errorf("noteeval: sessions: %w", err)
	}
	var query []Session
	for _, s := range selectSessions(all, cfg) {
		if s.Start.Before(cfg.Split) {
			continue
		}
		if Query(s) == "" {
			rep.Skipped++
			continue
		}
		if cfg.MaxQueries > 0 && len(query) >= cfg.MaxQueries {
			break
		}
		for i, g := range s.Gets {
			if m, ok := ids[g]; ok {
				s.Gets[i] = m
			}
		}
		query = append(query, s)
	}
	rep.Sessions = len(query)
	replayed, err := Replay(ctx, ReplayOptions{Notes: en.Notes, SetNow: en.SetNow}, query)
	if err != nil {
		return rep, err
	}
	bySession := map[string]Session{}
	for _, s := range query {
		bySession[s.ID] = s
	}
	text := map[string]string{}
	noteText := func(id string) (string, error) {
		if t, ok := text[id]; ok {
			return t, nil
		}
		n, err := en.Notes.Note(ctx, id)
		if err != nil {
			return "", err
		}
		text[id] = n.Entry.Title + "\n\n" + n.Entry.Body
		return text[id], nil
	}
	injected := InjectedFrom(replayed)
	rep.Injected = len(injected)

	judged := map[string]bool{}
	var sum, hits float64
	var count int
	perSession := map[string][]Injected{}
	var order []string
	for _, x := range injected {
		if len(perSession[x.Session]) == 0 {
			order = append(order, x.Session)
		}
		perSession[x.Session] = append(perSession[x.Session], x)
	}
	for _, sid := range order {
		items := perSession[sid]
		items = items[:min(len(items), cfg.K)]
		if cfg.JudgeBudget > 0 && rep.JudgeCalls >= cfg.JudgeBudget {
			rep.Stopped = StoppedJudgeBudget
			break
		}
		rec, err := recalled(items, noteText)
		if err != nil {
			return rep, err
		}
		scores, err := j.Score(ctx, bySession[sid], rec)
		rep.JudgeCalls++
		if err == nil {
			err = checkScores(scores, len(rec))
			if err != nil {
				err = fmt.Errorf("%w: %w", ErrJudgeAnswer, err)
			}
		}
		if errors.Is(err, ErrJudgeAnswer) {
			rep.JudgeErrors++
			continue
		}
		if err != nil {
			return rep, fmt.Errorf("noteeval: judge (session %s): %w", sid, err)
		}
		for i, s := range scores {
			judged[items[i].NoteID] = true
			sum += float64(s)
			count++
			if s >= 2 {
				hits++
			}
		}
	}
	rep.Judged = len(judged)
	if count > 0 {
		rep.MeanScore = round(sum / float64(count)) // 0 to 3
		rep.HitRate = hits / float64(count)
	}

	sample := HarmSample(injected, cfg.HarmSample, cfg.Seed)
	rep.HarmSampled = len(sample)
	var harmed, harmScored int
	grouped := map[string][]Injected{}
	var gorder []string
	for _, x := range sample {
		if len(grouped[x.Session]) == 0 {
			gorder = append(gorder, x.Session)
		}
		grouped[x.Session] = append(grouped[x.Session], x)
	}
	for _, sid := range gorder {
		if cfg.JudgeBudget > 0 && rep.JudgeCalls >= cfg.JudgeBudget {
			rep.Stopped = StoppedJudgeBudget
			break
		}
		rec, err := recalled(grouped[sid], noteText)
		if err != nil {
			return rep, err
		}
		scores, err := j.Harm(ctx, bySession[sid], rec)
		rep.JudgeCalls++
		if err == nil {
			err = checkScores(scores, len(rec))
			if err != nil {
				err = fmt.Errorf("%w: %w", ErrJudgeAnswer, err)
			}
		}
		if errors.Is(err, ErrJudgeAnswer) {
			rep.JudgeErrors++
			continue
		}
		if err != nil {
			return rep, fmt.Errorf("noteeval: harm judge (session %s): %w", sid, err)
		}
		harmScored += len(scores)
		for _, s := range scores {
			if s >= harmThreshold {
				harmed++
			}
		}
	}
	if harmScored > 0 {
		rep.HarmRate = float64(harmed) / float64(harmScored)
	}
	rep.Decision = Decide(rep.MeanScore, rep.HarmRate, rep.Judged)
	return rep, nil
}

func recalled(items []Injected, text func(string) (string, error)) ([]Recalled, error) {
	out := make([]Recalled, 0, len(items))
	for _, x := range items {
		t, err := text(x.NoteID)
		if err != nil {
			return nil, fmt.Errorf("noteeval: read note %s: %w", x.NoteID, err)
		}
		out = append(out, Recalled{ID: x.NoteID, Text: t})
	}
	return out, nil
}

func round(f float64) float64 { return math.Round(f*1000) / 1000 }

// RepoCount is one repo's session counts either side of the split.
type RepoCount struct {
	Repo          string
	Before, After int
}

// CountByRepo counts the sessions Run would use, by repo (lower case, sorted).
func CountByRepo(all []Session, cfg Config) []RepoCount {
	m := map[string]*RepoCount{}
	for _, s := range selectSessions(all, cfg) {
		k := strings.ToLower(s.Repo)
		c := m[k]
		if c == nil {
			c = &RepoCount{Repo: k}
			m[k] = c
		}
		if s.Start.Before(cfg.Split) {
			c.Before++
		} else {
			c.After++
		}
	}
	out := make([]RepoCount, 0, len(m))
	for _, c := range m {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Repo < out[j].Repo })
	return out
}
