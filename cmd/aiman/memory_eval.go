package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/memory"
	"github.com/bouwerp/aiman/internal/memory/engine"
	"github.com/bouwerp/aiman/internal/memory/eval"
	"github.com/bouwerp/aiman/internal/memory/fts"
	"github.com/bouwerp/aiman/internal/secretstore"

	_ "modernc.org/sqlite" // the sqlite driver for serve's database
)

const memoryEvalUsage = `usage: aiman memory eval --split T [--since D] [--repos owner/name,...] [--k 8]
                         [--judge-budget 200] [--judge-model sonnet] [--out FILE]
                         [--dry-run] [--engines hindsight,fts] [--eval-port 18898] [--eval-project aiman-memory-eval]
                         [--max-train N] [--max-queries N]

Replays this host's transcripts through memory engines: sessions before --split are
retained, sessions at or after it are recalled for, and a headless judge scores the
recalled items 0 to 3. The Hindsight engine is a throwaway compose project removed
after the run; the FTS engine is a temporary file. Serve's engine is never touched.

  --split T          required: YYYY-MM-DD (local midnight) or RFC 3339; after --since, not after now
  --since D          start of the window: <n>d, a Go duration back from now, or YYYY-MM-DD (default 30d)
  --repos LIST       owner/name,... to evaluate (default all)
  --k N              items per recall given to the judge, 1 to 50 (default 8)
  --max-retain-tokens N  stop retaining once the engine's LLM spend passes N, 0 for no limit (default 2000000)
  --judge-budget N   most judge calls, 0 for no limit (default 200)
  --judge-model M    the judge's model (default sonnet)
  --out FILE         also write the report as JSON (mode 0600)
  --dry-run          print per-repo session counts before and after the split, then exit; starts no engine or judge
  --engines LIST     hindsight,fts (default both)
  --eval-port N      loopback port of the throwaway Hindsight (default 18898)
  --eval-project P   compose project of the throwaway Hindsight (default aiman-memory-eval)
  --max-train N      retain only the newest N sessions before the split, 0 for all (default 0)
  --max-queries N    evaluate at most N sessions after the split, 0 for all (default 0)`

const (
	memoryEvalDefaultPort    = 18898
	memoryEvalDefaultProject = "aiman-memory-eval"
	memoryEvalHindsight      = "hindsight"
	memoryEvalFTS            = "fts"
)

type memoryEvalOpts struct {
	Since, Split    time.Time
	Repos           []string
	K               int
	JudgeBudget     int
	MaxRetainTokens int
	JudgeModel      string
	Out             string
	Engines         []string
	EvalPort        int
	EvalProject     string
	DryRun          bool
	MaxTrain        int
	MaxQueries      int
}

var memoryEvalDays = regexp.MustCompile(`^([0-9]+)d$`)

// parseMemoryEvalFlags parses and checks the flags of `aiman memory eval`.
// servePort is serve's memory.port (0 is engine.DefaultPort): the eval
// engine never takes serve's port or project.
func parseMemoryEvalFlags(args []string, now time.Time, servePort int) (memoryEvalOpts, error) {
	fs := flag.NewFlagSet("memory eval", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	split := fs.String("split", "", "")
	since := fs.String("since", "30d", "")
	repos := fs.String("repos", "", "")
	o := memoryEvalOpts{}
	fs.IntVar(&o.K, "k", eval.DefaultK, "")
	fs.IntVar(&o.JudgeBudget, "judge-budget", 200, "")
	fs.IntVar(&o.MaxRetainTokens, "max-retain-tokens", 2000000, "")
	fs.StringVar(&o.JudgeModel, "judge-model", eval.DefaultJudgeModel, "")
	fs.StringVar(&o.Out, "out", "", "")
	fs.BoolVar(&o.DryRun, "dry-run", false, "")
	engines := fs.String("engines", memoryEvalHindsight+","+memoryEvalFTS, "")
	fs.IntVar(&o.EvalPort, "eval-port", memoryEvalDefaultPort, "")
	fs.StringVar(&o.EvalProject, "eval-project", memoryEvalDefaultProject, "")
	fs.IntVar(&o.MaxTrain, "max-train", 0, "")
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
	if o.MaxRetainTokens < 0 {
		return o, fmt.Errorf("aiman memory eval: --max-retain-tokens %d is negative", o.MaxRetainTokens)
	}
	if o.MaxTrain < 0 {
		return o, fmt.Errorf("aiman memory eval: --max-train %d is negative", o.MaxTrain)
	}
	if o.MaxQueries < 0 {
		return o, fmt.Errorf("aiman memory eval: --max-queries %d is negative", o.MaxQueries)
	}
	if strings.TrimSpace(o.JudgeModel) == "" {
		return o, errors.New("aiman memory eval: --judge-model is empty")
	}
	if o.Engines, err = parseEvalEngines(*engines); err != nil {
		return o, err
	}
	if err := checkEvalEngine(o, servePort); err != nil {
		return o, err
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
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("aiman memory eval: --since %q is not <n>d, a duration or YYYY-MM-DD", s)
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
		if _, err := memory.RepoBank(r); err != nil {
			return nil, fmt.Errorf("aiman memory eval: --repos %q: %w", r, err)
		}
		out = append(out, r)
	}
	return out, nil
}

func parseEvalEngines(s string) ([]string, error) {
	names := splitList(s)
	if len(names) == 0 {
		return nil, errors.New("aiman memory eval: --engines is empty")
	}
	for i, n := range names {
		if n != memoryEvalHindsight && n != memoryEvalFTS {
			return nil, fmt.Errorf("aiman memory eval: --engines: unknown engine %q (hindsight or fts)", n)
		}
		if slices.Contains(names[:i], n) {
			return nil, fmt.Errorf("aiman memory eval: --engines names %q twice", n)
		}
	}
	return names, nil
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

// checkEvalEngine refuses an eval engine that would be serve's.
func checkEvalEngine(o memoryEvalOpts, servePort int) error {
	if servePort == 0 {
		servePort = engine.DefaultPort
	}
	if o.EvalPort < 1024 || o.EvalPort > 65535 {
		return fmt.Errorf("aiman memory eval: --eval-port %d is outside 1024 to 65535", o.EvalPort)
	}
	if o.EvalPort == engine.DefaultPort || o.EvalPort == servePort {
		return fmt.Errorf("aiman memory eval: --eval-port %d is serve's memory engine port; pick another", o.EvalPort)
	}
	if o.EvalProject == "" || o.EvalProject == engine.Project {
		return fmt.Errorf("aiman memory eval: --eval-project %q is serve's memory engine project; pick another", o.EvalProject)
	}
	return nil
}

// runMemoryEval is `aiman memory eval`.
func runMemoryEval(args []string, stdout io.Writer) error {
	for _, a := range args {
		if a == "-h" || a == "--help" || a == "-help" {
			_, _ = fmt.Fprintln(stdout, memoryEvalUsage)
			return nil
		}
	}
	now := time.Now()
	o, err := parseMemoryEvalFlags(args, now, 0)
	if err != nil {
		return err
	}
	s, err := loadMemoryEngineSetup()
	if err != nil {
		return err
	}
	if err := checkEvalEngine(o, s.cfg.Memory.PortOrDefault()); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if o.DryRun {
		return memoryEvalDryRun(ctx, o, s, stdout)
	}
	rep, err := memoryEvalRun(ctx, o, s)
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

// memoryEvalRun builds the engines, runs the eval and removes everything it
// made on every exit.
func memoryEvalRun(ctx context.Context, o memoryEvalOpts, s memoryEngineSetup) (eval.Report, error) {
	tmpRoot := filepath.Join(s.home, ".aiman", "tmp")
	if err := os.MkdirAll(tmpRoot, 0o700); err != nil {
		return eval.Report{}, err
	}
	dir, err := os.MkdirTemp(tmpRoot, "memory-eval-")
	if err != nil {
		return eval.Report{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	engines := map[string]memory.Engine{}
	if slices.Contains(o.Engines, memoryEvalFTS) {
		st, err := fts.Open(filepath.Join(dir, "fts.db"))
		if err != nil {
			return eval.Report{}, err
		}
		defer func() { _ = st.Close() }()
		engines[memoryEvalFTS] = st
	}
	if slices.Contains(o.Engines, memoryEvalHindsight) {
		hs := s
		hs.opts.Dir = filepath.Join(dir, "hindsight")
		hs.opts.Project = o.EvalProject
		hs.opts.Port = o.EvalPort
		key := memoryLLMKey(&hs)
		if key == "" {
			return eval.Report{}, errors.New("aiman memory eval: the hindsight engine needs an Anthropic API key in Pi's auth; run with --engines fts")
		}
		// Down on every exit, also after SIGINT: a fresh context outlives ctx.
		defer func() {
			dctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			if err := engine.Down(dctx, hs.opts, true); err != nil {
				log.Printf("memory eval: remove %s: %v", hs.opts.Project, err)
			}
		}()
		log.Printf("memory eval: starting %s on port %d", hs.opts.Project, hs.opts.Port)
		if err := engine.Up(ctx, hs.opts, key); err != nil {
			return eval.Report{}, err
		}
		apiKey, err := engine.EnsureKey(hs.opts.Dir)
		if err != nil {
			return eval.Report{}, err
		}
		engines[memoryEvalHindsight] = memory.NewClient(engine.BaseURL(hs.opts.Port), apiKey, nil)
	}

	db, err := openMemoryEvalDB()
	if err != nil {
		return eval.Report{}, err
	}
	defer func() { _ = db.Close() }()

	redactions := memoryEvalRedactions(s.home)
	cfg := eval.Config{
		Since:           o.Since,
		Split:           o.Split,
		Repos:           o.Repos,
		K:               o.K,
		JudgeBudget:     o.JudgeBudget,
		MaxRetainTokens: o.MaxRetainTokens,
		Redactions:      redactions,
		MaxTrain:        o.MaxTrain,
		MaxQueries:      o.MaxQueries,
	}
	src := eval.NewHostSource(eval.HostSourceOptions{DB: db, Home: s.home, Roots: memoryEvalRoots(s)})
	judge := eval.NewAgentJudge(eval.AgentJudgeOptions{Model: o.JudgeModel, Redactions: redactions})
	return eval.Run(ctx, cfg, src, engines, judge)
}

func openMemoryEvalDB() (*sql.DB, error) {
	dbPath, err := config.GetDBPath()
	if err != nil {
		return nil, err
	}
	return sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)")
}

// memoryEvalRoots are the directories that hold <repo>@<branch> worktrees:
// serve's git root and every remote's root.
func memoryEvalRoots(s memoryEngineSetup) []string {
	cfg := s.cfg
	roots := []string{config.ServeGitRoot(&cfg, s.home, config.DirExists)}
	for _, r := range cfg.Remotes {
		if root := strings.TrimRight(strings.TrimSpace(r.Root), "/"); root != "" && !slices.Contains(roots, root) {
			roots = append(roots, root)
		}
	}
	return roots
}

// memoryEvalDryRun lists the sessions the eval would use, without reading a
// transcript or starting an engine or the judge.
func memoryEvalDryRun(ctx context.Context, o memoryEvalOpts, s memoryEngineSetup, w io.Writer) error {
	db, err := openMemoryEvalDB()
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	src := eval.NewHostSource(eval.HostSourceOptions{DB: db, Home: s.home, Roots: memoryEvalRoots(s), NoTurns: true})
	all, err := src.Sessions(ctx, o.Since, o.Repos)
	if err != nil {
		return err
	}
	writeEvalDryRun(w, o, eval.CountByRepo(all, eval.Config{Since: o.Since, Split: o.Split, Repos: o.Repos}))
	return nil
}

func writeEvalDryRun(w io.Writer, o memoryEvalOpts, counts []eval.RepoCount) {
	_, _ = fmt.Fprintf(w, "since %s  split %s  (dry run: no engine or judge started)\n",
		o.Since.Format(time.RFC3339), o.Split.Format(time.RFC3339))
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

// memoryEvalRedactions is serve's exact-value list: the gateway token and
// the stored secrets, longest first.
func memoryEvalRedactions(home string) []string {
	out := (&hostDaemons{home: home}).RedactValues()
	out = append(out, secretstore.New(filepath.Join(home, ".aiman", "secrets")).Values()...)
	slices.SortStableFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

func writeEvalReport(w io.Writer, r eval.Report) {
	_, _ = fmt.Fprintf(w, "since %s  split %s  train %d  queries %d  skipped %d  judge calls %d",
		r.Since.Format(time.RFC3339), r.Split.Format(time.RFC3339), r.Train, r.Queries, r.Skipped, r.JudgeCalls)
	if r.Stopped != "" {
		_, _ = fmt.Fprintf(w, "  stopped: %s", r.Stopped)
	}
	_, _ = fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ENGINE\tSESSIONS\tMEAN\tHIT RATE\tP50\tP95\tRETAINS\tFAILED\tSKIPPED\tRETAIN TOKENS")
	for _, e := range r.Engines {
		tokens := "-"
		if e.HasSpend {
			tokens = strconv.Itoa(e.RetainTokens)
		}
		_, _ = fmt.Fprintf(tw, "%s\t%d\t%.2f\t%.0f%%\t%s\t%s\t%d\t%d\t%d\t%s\n", e.Name, e.Sessions, e.MeanScore,
			e.HitRate*100, e.RecallP50.Round(time.Millisecond), e.RecallP95.Round(time.Millisecond),
			e.Retains, e.RetainFailed, e.RetainSkipped, tokens)
	}
	_ = tw.Flush()
	for _, e := range r.Engines {
		if len(e.RetainErrors) == 0 {
			continue
		}
		_, _ = fmt.Fprintf(w, "%s retain errors (first %d):\n", e.Name, len(e.RetainErrors))
		for _, line := range e.RetainErrors {
			_, _ = fmt.Fprintf(w, "  %s\n", line)
		}
	}
}
