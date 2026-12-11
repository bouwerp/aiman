package main

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/noteeval"
	"github.com/bouwerp/aiman/internal/secretstore"

	_ "modernc.org/sqlite" // the sqlite driver for serve's database
)

// memoryEvalSetup is what `aiman memory eval` reads from the host.
type memoryEvalSetup struct {
	home string
	cfg  config.Config
}

func loadMemoryEvalSetup() (memoryEvalSetup, error) {
	dir, err := config.GetDir()
	if err != nil {
		return memoryEvalSetup{}, err
	}
	cfg, err := readFeedCollectConfig(filepath.Join(dir, config.ConfigName))
	if err != nil {
		return memoryEvalSetup{}, err
	}
	return memoryEvalSetup{home: filepath.Dir(dir), cfg: cfg}, nil
}

func openMemoryEvalDB() (*sql.DB, error) {
	dbPath, err := config.GetDBPath()
	if err != nil {
		return nil, err
	}
	return sql.Open("sqlite", "file:"+dbPath+"?mode=ro&_pragma=busy_timeout(5000)")
}

// memoryEvalRoots are the directories that hold <repo>@<branch> worktrees:
// serve's git root and every remote's root.
func memoryEvalRoots(s memoryEvalSetup) []string {
	cfg := s.cfg
	roots := []string{config.ServeGitRoot(&cfg, s.home, config.DirExists)}
	for _, r := range cfg.Remotes {
		if root := strings.TrimRight(strings.TrimSpace(r.Root), "/"); root != "" && !slices.Contains(roots, root) {
			roots = append(roots, root)
		}
	}
	return roots
}

// memoryEvalRedactions is serve's exact-value list: the gateway token and
// the stored secrets, longest first.
func memoryEvalRedactions(home string) []string {
	out := (&hostDaemons{home: home}).RedactValues()
	out = append(out, secretstore.New(filepath.Join(home, ".aiman", "secrets")).Values()...)
	slices.SortStableFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

// memoryEvalNotes reads the host's stored notes, with each note's source
// from the provenance table (unknown when the table or row is missing). It
// opens nothing for writing.
func memoryEvalNotes(ctx context.Context, s memoryEvalSetup, db *sql.DB) ([]noteeval.CorpusNote, error) {
	files := contextstore.NewFiles(contextstore.Root(filepath.Join(s.home, config.DirName)))
	entries, err := files.List(ctx, domain.ContextQuery{Limit: 1 << 20})
	if err != nil {
		return nil, fmt.Errorf("aiman memory eval: read notes: %w", err)
	}
	sources := map[string]domain.NoteSource{}
	if rows, err := db.QueryContext(ctx, `SELECT id, source FROM context_provenance`); err == nil {
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id, src string
			if rows.Scan(&id, &src) == nil {
				sources[id] = domain.NoteSource(src)
			}
		}
	}
	out := make([]noteeval.CorpusNote, 0, len(entries))
	for _, e := range entries {
		src := sources[e.ID]
		if src == "" {
			src = domain.NoteSource(e.Source)
		}
		out = append(out, noteeval.CorpusNote{Entry: e, Source: src})
	}
	return out, nil
}

// memoryEvalSources maps a corpus note's id to its source.
func memoryEvalSources(notes []noteeval.CorpusNote, before time.Time) map[string]domain.NoteSource {
	m := map[string]domain.NoteSource{}
	for _, n := range notes {
		if n.Entry.CreatedAt.Before(before) {
			m[n.Entry.ID] = n.Source
		}
	}
	return m
}
