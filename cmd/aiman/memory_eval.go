package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/bouwerp/aiman/internal/noteeval"
)

const memoryEvalUsage = `usage: aiman memory eval --split T [--since D] [--repos owner/name,...] [--k 8]
                         [--judge-budget 200] [--judge-model sonnet] [--out FILE]
                         [--dry-run] [--max-queries N]

Replays this host's sessions against its notes: notes created before --split form
the corpus, and each session at or after it gets the pack serve would have built
(the real ranker and pack builder, tiers replayed on a scratch store). A headless
judge scores the injected notes 0 to 3 and a sample of them for harm; a decision
rule turns that into go, go_rerun, injection_off or not_measured. Nothing on the
host is written.

  --split T          required: YYYY-MM-DD (local midnight) or RFC 3339; after --since, not after now
  --since D          start of the window: <n>d, a Go duration back from now, or YYYY-MM-DD (default 30d)
  --repos LIST       owner/name,... to evaluate (default all)
  --k N              injected notes per session given to the judge, 1 to 50 (default 8)
  --judge-budget N   most judge calls, 0 for no limit (default 200)
  --judge-model M    the judge's model (default sonnet)
  --out FILE         also write the report as JSON (mode 0600)
  --dry-run          print per-repo session counts before and after the split and the note corpus, then exit; starts no judge
  --max-queries N    evaluate at most N sessions after the split, 0 for all (default 0)`

type memoryEvalOpts struct {
	Since, Split time.Time
	Repos        []string
	K            int
	JudgeBudget  int
	JudgeModel   string
	Out          string
	DryRun       bool
	MaxQueries   int
}

var (
	memoryEvalDays = regexp.MustCompile(`^([0-9]+)d$`)
	memoryEvalRepo = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9._-]+$`)
)

// parseMemoryEvalFlags parses and checks the flags of `aiman memory eval`.
func parseMemoryEvalFlags(args []string, now time.Time) (memoryEvalOpts, error) {
	fs := flag.NewFlagSet("memory eval", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	split := fs.String("split", "", "")
	since := fs.String("since", "30d", "")
	repos := fs.String("repos", "", "")
	o := memoryEvalOpts{}
	fs.IntVar(&o.K, "k", noteeval.DefaultK, "")
	fs.IntVar(&o.JudgeBudget, "judge-budget", 200, "")
	fs.StringVar(&o.JudgeModel, "judge-model", noteeval.DefaultJudgeModel, "")
	fs.StringVar(&o.Out, "out", "", "")
	fs.BoolVar(&o.DryRun, "dry-run", false, "")
	fs.IntVar(&o.MaxQueries, "max-queries", 0, "")
	if err := fs.Parse(args); err != nil {
		return o, fmt.Errorf("aiman memory eval: %w", err)
	}
	if fs.NArg() > 0 {
		return o, fmt.Errorf("aiman memory eval takes no arguments, got %q", fs.Arg(0))
	}
	var err error
	if o.Since, err = parseEvalSince(*since, now); err != nil {
		return o, err
	}
	if *split == "" {
		return o, errors.New("aiman memory eval: --split is required")
	}
	if o.Split, err = parseEvalDate(*split); err != nil {
		return o, fmt.Errorf("aiman memory eval: --split %q is not YYYY-MM-DD or RFC 3339", *split)
	}
	if !o.Split.After(o.Since) {
		return o, fmt.Errorf("aiman memory eval: --split %s is not after --since %s", o.Split.Format(time.RFC3339), o.Since.Format(time.RFC3339))
	}
	if o.Split.After(now) {
		return o, fmt.Errorf("aiman memory eval: --split %s is in the future", o.Split.Format(time.RFC3339))
	}
	if o.Repos, err = parseEvalRepos(*repos); err != nil {
		return o, err
	}
	if o.K < 1 || o.K > 50 {
		return o, fmt.Errorf("aiman memory eval: --k %d is outside 1 to 50", o.K)
	}
	if o.JudgeBudget < 0 {
		return o, fmt.Errorf("aiman memory eval: --judge-budget %d is negative", o.JudgeBudget)
	}
	if o.MaxQueries < 0 {
		return o, fmt.Errorf("aiman memory eval: --max-queries %d is negative", o.MaxQueries)
	}
	if strings.TrimSpace(o.JudgeModel) == "" {
		return o, errors.New("aiman memory eval: --judge-model is empty")
	}
	return o, nil
}

func parseEvalSince(s string, now time.Time) (time.Time, error) {
	if m := memoryEvalDays.FindStringSubmatch(s); m != nil {
		n, err := strconv.Atoi(m[1])
		if err == nil {
			return now.Add(-time.Duration(n) * 24 * time.Hour), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now.Add(-d), nil
	}
	if t, err := parseEvalDate(s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("aiman memory eval: --since %q is not <n>d, a duration, YYYY-MM-DD or RFC 3339", s)
}

func parseEvalDate(s string) (time.Time, error) {
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, s)
}

func parseEvalRepos(s string) ([]string, error) {
	var out []string
	for _, r := range splitList(s) {
		if !memoryEvalRepo.MatchString(r) {
			return nil, fmt.Errorf("aiman memory eval: --repos %q is not owner/name", r)
		}
		out = append(out, r)
	}
	return out, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// runMemoryEval is `aiman memory eval`.
func runMemoryEval(args []string, stdout io.Writer) error {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "-help" {
			_, _ = fmt.Fprintln(stdout, memoryEvalUsage)
			return nil
		}
	}
	o, err := parseMemoryEvalFlags(args, time.Now())
	if err != nil {
		return err
	}
	s, err := loadMemoryEvalSetup()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	db, err := openMemoryEvalDB()
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	notes, err := memoryEvalNotes(ctx, s, db)
	if err != nil {
		return err
	}
	corpus := noteeval.BuildCorpus(notes, nil, o.Split)
	cfg := noteeval.Config{
		Since: o.Since, Split: o.Split, Repos: o.Repos, K: o.K, JudgeBudget: o.JudgeBudget,
		MaxQueries: o.MaxQueries, Seed: o.Split.Unix(), Redactions: memoryEvalRedactions(s.home),
	}
	src := noteeval.NewHostSource(noteeval.HostSourceOptions{DB: db, Home: s.home, Roots: memoryEvalRoots(s), NoTurns: o.DryRun})
	if o.DryRun {
		all, err := src.Sessions(ctx, o.Since, o.Repos)
		if err != nil {
			return err
		}
		writeEvalDryRun(stdout, o, corpus, noteeval.CountByRepo(all, cfg))
		return nil
	}
	rep, err := memoryEvalRun(ctx, cfg, o, s, src, corpus, notes)
	if err != nil {
		return err
	}
	writeEvalReport(stdout, rep)
	if o.Out != "" {
		raw, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(o.Out, append(raw, '\n'), 0o600); err != nil {
			return fmt.Errorf("aiman memory eval: write %s: %w", o.Out, err)
		}
	}
	return nil
}

// memoryEvalRun loads the corpus into a scratch store, replays and judges,
// and removes the store on every exit.
func memoryEvalRun(ctx context.Context, cfg noteeval.Config, o memoryEvalOpts, s memoryEvalSetup, src noteeval.Source, corpus noteeval.Corpus, notes []noteeval.CorpusNote) (noteeval.Report, error) {
	tmpRoot := filepath.Join(s.home, ".aiman", "tmp")
	if err := os.MkdirAll(tmpRoot, 0o700); err != nil {
		return noteeval.Report{}, err
	}
	dir, err := os.MkdirTemp(tmpRoot, "memory-eval-")
	if err != nil {
		return noteeval.Report{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	en, err := noteeval.OpenEvalNotes(ctx, dir)
	if err != nil {
		return noteeval.Report{}, err
	}
	defer en.Close()
	ids, err := noteeval.Load(ctx, en, corpus, memoryEvalSources(notes, o.Split))
	if err != nil {
		return noteeval.Report{}, err
	}
	judge := noteeval.NewAgentJudge(noteeval.AgentJudgeOptions{Model: o.JudgeModel, Redactions: cfg.Redactions})
	return noteeval.Run(ctx, cfg, src, en, ids, corpus, judge)
}

func writeEvalDryRun(w io.Writer, o memoryEvalOpts, c noteeval.Corpus, counts []noteeval.RepoCount) {
	_, _ = fmt.Fprintf(w, "since %s  split %s  (dry run: no judge started)\n",
		o.Since.Format(time.RFC3339), o.Split.Format(time.RFC3339))
	_, _ = fmt.Fprintf(w, "notes before the split: %d (agent %d, native %d, handover %d, episodes %d)\n",
		c.Total(), len(c.Agent), len(c.Native), len(c.Handover), len(c.Episodes))
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "REPO\tBEFORE SPLIT\tAFTER SPLIT")
	var b, a int
	for _, c := range counts {
		_, _ = fmt.Fprintf(tw, "%s\t%d\t%d\n", c.Repo, c.Before, c.After)
		b, a = b+c.Before, a+c.After
	}
	_, _ = fmt.Fprintf(tw, "total\t%d\t%d\n", b, a)
	_ = tw.Flush()
}

func writeEvalReport(w io.Writer, r noteeval.Report) {
	_, _ = fmt.Fprintf(w, "since %s  split %s\n", r.Since.Format(time.RFC3339), r.Split.Format(time.RFC3339))
	_, _ = fmt.Fprintf(w, "corpus: agent %d, native %d, handover %d, episodes %d, dropped candidates %d\n",
		r.Corpus.Agent, r.Corpus.Native, r.Corpus.Handover, r.Corpus.Episodes, r.Corpus.Dropped)
	_, _ = fmt.Fprintf(w, "sessions %d  skipped %d  injected %d  notes judged %d  judge calls %d  bad judge replies %d", r.Sessions, r.Skipped, r.Injected, r.Judged, r.JudgeCalls, r.JudgeErrors)
	if r.Stopped != "" {
		_, _ = fmt.Fprintf(w, "  stopped: %s", r.Stopped)
	}
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintf(w, "mean score %.2f (0 to 3)  hit rate %.0f%%  harm %.0f%% of %d sampled\n",
		r.MeanScore, r.HitRate*100, r.HarmRate*100, r.HarmSampled)
	_, _ = fmt.Fprintf(w, "decision: %s\n", r.Decision)
}
