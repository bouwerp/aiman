package server

import (
	"context"
	"os"
	"sort"

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/memory"
)

// memoryImportAgents are the agents whose native memories memory.import reads.
var memoryImportAgents = []string{"claude", "grok", "codex", "agy"}

// SetMemoryHome sets the home memory.import reads agent memories under; empty
// is the user's home.
func (s *Server) SetMemoryHome(home string) {
	s.memHome.Store(&home)
}

func (s *Server) memoryHome() string {
	if h := s.memHome.Load(); h != nil && *h != "" {
		return *h
	}
	home, _ := os.UserHomeDir()
	return home
}

// memoryImportResult is memory.import's answer.
type memoryImportResult struct {
	Type     string         `json:"type"`
	DryRun   bool           `json:"dry_run"`
	Imported int            `json:"imported"`
	Already  int            `json:"already"`
	Skipped  int            `json:"skipped"`
	Notes    int            `json:"notes"`
	Agent    int            `json:"agent"`
	Banks    map[string]int `json:"banks"`
}

// handleMemoryImport moves every live context note and every agent-native
// memory into memory once (docs/specs/shared-memory.md 8.6). It queues, so
// the engine need not be up.
func (s *Server) handleMemoryImport(ctx context.Context, req Request) Response {
	b := s.memBroker.Load()
	if b == nil {
		return memUnavailable(req, "off", memory.ErrOff.Error())
	}
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "memory.import is the operator's")
	}
	var p struct {
		DryRun bool `json:"dry_run"`
	}
	if bad := decodeParams(req, &p); bad != nil {
		return *bad
	}
	lister, ok := s.ctxStore.(interface {
		All(ctx context.Context) ([]domain.ContextEntry, error)
	})
	if !ok {
		return errResp(req.ID, CodeInvalidParams, "the context store cannot list every note")
	}
	notes, err := lister.All(ctx)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	sort.Slice(notes, func(i, j int) bool { return notes[i].ID < notes[j].ID })
	known := make(map[string]bool, len(notes))
	for _, e := range notes {
		known[e.ID] = true
	}
	agent := map[string]bool{}
	for _, f := range contextstore.CollectMemories(s.memoryHome(), memoryImportAgents) {
		e := contextstore.EntryFromMemory(f)
		if known[e.ID] {
			continue
		}
		known[e.ID] = true
		agent[e.ID] = true
		notes = append(notes, e)
	}

	skipped := 0
	in := make([]memory.ImportNote, 0, len(notes))
	for _, e := range notes {
		text := contextstore.NoteText(e)
		repos, host, group, ok := s.noteBanks(ctx, e)
		if !ok || text == "" {
			skipped++
			continue
		}
		in = append(in, memory.ImportNote{Source: e.ID, Text: text, Group: group, Repos: repos, Host: host})
	}
	res, err := b.Import(ctx, in, p.DryRun)
	if err != nil {
		return memErr(req, err)
	}
	out := memoryImportResult{Type: "memory_import", DryRun: p.DryRun, Imported: res.Imported,
		Already: res.Already, Skipped: skipped + res.Skipped, Banks: res.Banks}
	for _, src := range res.Sources {
		if agent[src] {
			out.Agent++
		} else {
			out.Notes++
		}
	}
	if !p.DryRun {
		s.appendEvent(ctx, domain.MemoryLedger, domain.EventActorUser, domain.EventMemoryImported, map[string]any{
			"imported": out.Imported, "already": out.Already, "skipped": out.Skipped, "banks": out.Banks,
		})
	}
	return Response{ID: req.ID, Result: out}
}
