package server

import (
	"context"

	"github.com/bouwerp/aiman/internal/contextstore"
)

// AnchorGit is the git a note's anchors are checked with (spec 18.2). dir is
// the repository's main clone, except Head, which also reads a worktree.
type AnchorGit interface {
	Head(ctx context.Context, dir string) (string, error)
	IsAncestor(ctx context.Context, dir, sha, ref string) (bool, error)
	MergeBase(ctx context.Context, dir, a, b string) (string, error)
	PathExists(ctx context.Context, dir, ref, path string) (bool, error)
	SymbolFound(ctx context.Context, dir, ref, symbol string) (bool, error)
	ChangedPaths(ctx context.Context, dir, base, ref string, paths []string) ([]string, error)
}

// anchorRef is the ref anchors are checked against.
const anchorRef = "origin/HEAD"

// SetAnchorGit sets the git for anchors and the sha stamp, and how a repo
// slug maps to its main clone. Without it sha is empty and anchors are not
// checked.
func (s *Server) SetAnchorGit(g AnchorGit, cloneDir func(repo string) string) {
	s.notesMu.Lock()
	s.anchorGit, s.cloneDir = g, cloneDir
	s.notesMu.Unlock()
}

func (s *Server) anchorWiring() (AnchorGit, func(string) string) {
	s.notesMu.Lock()
	defer s.notesMu.Unlock()
	return s.anchorGit, s.cloneDir
}

// headOf is the sha stamp for a note written from dir, or "".
func (s *Server) headOf(ctx context.Context, dir string) string {
	g, _ := s.anchorWiring()
	if g == nil || dir == "" {
		return ""
	}
	sha, err := g.Head(ctx, dir)
	if err != nil {
		return ""
	}
	return sha
}

// cloneHead is the sha stamp for a repo note with no session worktree.
func (s *Server) cloneHead(ctx context.Context, repo string) string {
	_, clone := s.anchorWiring()
	if clone == nil || repo == "" {
		return ""
	}
	return s.headOf(ctx, clone(repo))
}

// CheckAnchor checks a note's paths and symbols against origin/HEAD of the
// clone at dir (spec 18.2). A note whose sha is not merged yet is unmerged
// and nothing else is asked.
func CheckAnchor(ctx context.Context, g AnchorGit, dir string, n contextstore.Note) contextstore.AnchorState {
	paths, symbols := n.Entry.Paths, n.Entry.Symbols
	if len(paths) == 0 && len(symbols) == 0 {
		return contextstore.AnchorState{State: contextstore.AnchorOK}
	}
	sha := n.Prov.SHA
	if sha != "" {
		if ok, err := g.IsAncestor(ctx, dir, sha, anchorRef); err != nil || !ok {
			return contextstore.AnchorState{State: contextstore.AnchorUnmerged}
		}
	}
	for _, p := range paths {
		if ok, err := g.PathExists(ctx, dir, anchorRef, p); err == nil && !ok {
			return contextstore.AnchorState{State: contextstore.AnchorStale}
		}
	}
	for _, sym := range symbols {
		if ok, err := g.SymbolFound(ctx, dir, anchorRef, sym); err == nil && !ok {
			return contextstore.AnchorState{State: contextstore.AnchorStale}
		}
	}
	out := contextstore.AnchorState{State: contextstore.AnchorOK}
	if sha == "" || len(paths) == 0 {
		return out
	}
	base, err := g.MergeBase(ctx, dir, sha, anchorRef)
	if err != nil {
		return out
	}
	if changed, err := g.ChangedPaths(ctx, dir, base, anchorRef, paths); err == nil && len(changed) > 0 {
		out.Changed = true
	}
	return out
}
