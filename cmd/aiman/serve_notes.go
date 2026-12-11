package main

import (
	"context"
	"log"
	"time"

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/git"
	"github.com/bouwerp/aiman/internal/infra/remotesvc"
	"github.com/bouwerp/aiman/internal/infra/sqlite"
	"github.com/bouwerp/aiman/internal/server"
)

// openServeNotes opens the note store over serve's database and reindexes
// the note files. When it cannot open, serve keeps the plain file store and
// every context.* call answers context store unavailable.
func openServeNotes(ctx context.Context, dir string, db *sqlite.Repository, cfg *config.Config) (*contextstore.Notes, domain.ContextStore) {
	t := cfg.Memory.NoteTiers()
	notes, err := contextstore.OpenNotes(ctx, contextstore.NotesOptions{
		Root: contextstore.Root(dir), DB: db.DB(), Reader: db.Reader(),
		Tiers: contextstore.TierConfig{
			HotTTL: t.HotTTL, WarmTTL: t.WarmTTL, ColdTTL: t.ColdTTL, PromoteWindow: t.PromoteWindow,
			HotTokens: t.HotTokens, WarmTokens: t.WarmTokens, MatchNotes: t.MatchNotes, PromoteUses: t.PromoteUses,
		},
	})
	if err != nil {
		log.Printf("notes unavailable: %v", err)
		return nil, contextstore.NewFiles(contextstore.Root(dir))
	}
	start := time.Now()
	if updated, removed, err := notes.Reindex(ctx); err != nil {
		log.Printf("notes reindex: %v", err)
	} else {
		log.Printf("notes: reindexed %d, removed %d in %s", updated, removed, time.Since(start).Round(time.Millisecond))
	}
	return notes, notes.Files()
}

// wireServeNotes hands the note store to serve with its taint scanner, git
// anchors and hourly janitor.
func wireServeNotes(ctx context.Context, srv *server.Server, notes *contextstore.Notes, cfg *config.Config, home, root string) {
	if notes == nil {
		return
	}
	srv.SetNotes(notes)
	srv.SetContextHome(home)
	srv.SetMemoryInjection(cfg.Memory.EnabledOrDefault())
	srv.SetNoteTaintScanner(server.NewTranscriptTaintScanner(home))
	srv.SetAnchorGit(server.ExecAnchorGit{}, func(repo string) string { return git.ComputeMainRepoPath(root, repo) })
	go srv.RunNoteJanitor(ctx)
}

// retireMemoryEngine removes the old shared-memory engine's unit and compose
// project once, keeping its volumes and images (remotesvc.RetireMemoryEngine).
func retireMemoryEngine(ctx context.Context, home string) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if _, err := remotesvc.RetireMemoryEngine(ctx, remotesvc.RetireOptions{Home: home, Log: log.Printf}); err != nil {
		log.Printf("memory: retire: %v", err)
	}
}
