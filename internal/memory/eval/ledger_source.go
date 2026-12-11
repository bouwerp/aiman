package eval

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	infraAgent "github.com/bouwerp/aiman/internal/infra/agent"
	"github.com/bouwerp/aiman/internal/transcript"
)

// ledgerCreated is what a session.created ledger row carries that the eval
// reads. The review, consult and fixer creators write other keys or a role.
type ledgerCreated struct {
	Repo   string            `json:"repo"`
	Branch string            `json:"branch"`
	Agent  string            `json:"agent"`
	Role   string            `json:"role"`
	Review string            `json:"review"`
	Repos  []json.RawMessage `json:"repos"`
}

type ledgerEntry struct {
	id      string
	at      time.Time
	repo    string
	branch  string
	agent   string
	hasRole bool
}

// ledgerSessions lists sessions the ledger saw created at or after since and
// that serve's sessions table no longer holds (dropSession deletes ended rows).
func (h hostSource) ledgerSessions(ctx context.Context, since time.Time) ([]ledgerEntry, error) {
	var n int
	if err := h.o.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('session_events', 'sessions')`).Scan(&n); err != nil {
		return nil, fmt.Errorf("memory eval: read schema: %w", err)
	}
	if n < 2 {
		return nil, nil
	}
	rows, err := h.o.DB.QueryContext(ctx, `SELECT e.session_id, e.at, e.payload FROM session_events e
		WHERE e.kind = ? AND e.at >= ? AND e.session_id NOT IN (SELECT id FROM sessions)
		ORDER BY e.at, e.session_id`, string(domain.EventSessionCreated), since.UTC())
	if err != nil {
		return nil, fmt.Errorf("memory eval: read ledger: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ledgerEntry
	for rows.Next() {
		var id, payload string
		var at time.Time
		if err := rows.Scan(&id, &at, &payload); err != nil {
			return nil, fmt.Errorf("memory eval: read ledger: %w", err)
		}
		var p ledgerCreated
		if json.Unmarshal([]byte(payload), &p) != nil {
			continue
		}
		if domain.SessionRole(p.Role).Hidden() || p.Role != "" || p.Review != "" || len(p.Repos) > 0 ||
			p.Repo == "" || p.Branch == "" {
			continue
		}
		out = append(out, ledgerEntry{id: id, at: at, repo: p.Repo, branch: p.Branch, agent: p.Agent})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory eval: read ledger: %w", err)
	}
	return out, nil
}

// worktreeDirs are the places an ended session's worktree can have been:
// <root>/<repo name>@<branch with "/" as "-">, the rule of internal/infra/git.
func (h hostSource) worktreeDirs(repo, branch string) []string {
	name := repo[strings.LastIndex(repo, "/")+1:]
	dir := strings.ReplaceAll(strings.TrimSpace(branch), "/", "-")
	if name == "" || dir == "" {
		return nil
	}
	var out []string
	for _, r := range h.o.Roots {
		out = append(out, filepath.Join(strings.TrimRight(r, "/"), name+"@"+dir))
	}
	return out
}

type diskFile struct{ path, kind, id string }

// diskSessions finds transcript files for an ended session's worktree, one
// per vendor conversation. An agent the ledger did not name tries every kind.
func (h hostSource) diskSessions(wd, agent string) []diskFile {
	kinds := []string{"claude", "codex", "pi"}
	if b := infraAgent.BaseOf(agent); b == "claude" || b == "codex" || b == "pi" {
		kinds = []string{b}
	}
	var out []diskFile
	for _, k := range kinds {
		var pattern string
		switch k {
		case "claude":
			pattern = filepath.Join(globEsc(h.o.Home), ".claude/projects", globEsc(transcript.ClaudeSlug(wd)), "*.jsonl")
		case "codex":
			pattern = filepath.Join(globEsc(h.o.Home), ".codex/sessions/*/*/*", "rollout-*.jsonl")
		case "pi":
			dir := "--" + strings.ReplaceAll(strings.TrimPrefix(wd, "/"), "/", "-") + "--"
			pattern = filepath.Join(globEsc(h.o.Home), ".pi/agent/sessions", globEsc(dir), "*.jsonl")
		}
		matches, _ := filepath.Glob(pattern)
		sort.Strings(matches)
		for _, m := range matches {
			id, cwd, _ := readHead(m)
			if k != "claude" && k != "pi" && cwd != wd {
				continue // codex files are not filed by directory
			}
			if id == "" || k == "claude" { // a Claude conversation id is its file name
				id = strings.TrimSuffix(filepath.Base(m), ".jsonl")
			}
			out = append(out, diskFile{path: m, kind: k, id: id})
		}
	}
	return out
}

func globEsc(s string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(s)
}

// readHead reads a transcript's first lines for its conversation id, working
// directory and first timestamp. Missing parts are empty.
func readHead(path string) (id, cwd string, first time.Time) {
	f, err := os.Open(path) //nolint:gosec // G304: a transcript found by glob under the host user's home
	if err != nil {
		return "", "", time.Time{}
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for n := 0; n < 20 && sc.Scan(); n++ {
		var l struct {
			ID        string `json:"id"`
			Cwd       string `json:"cwd"`
			Timestamp string `json:"timestamp"`
			SessionID string `json:"sessionId"`
			Payload   struct {
				ID  string `json:"id"`
				Cwd string `json:"cwd"`
			} `json:"payload"`
		}
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		if first.IsZero() {
			if t, err := time.Parse(time.RFC3339Nano, l.Timestamp); err == nil {
				first = t
			}
		}
		for _, v := range []string{l.Payload.ID, l.ID, l.SessionID} {
			if id == "" {
				id = v
			}
		}
		for _, v := range []string{l.Payload.Cwd, l.Cwd} {
			if cwd == "" {
				cwd = v
			}
		}
	}
	return id, cwd, first
}

// endedSessions turns the ledger and the disk into sessions, skipping vendor
// ids in have (live rows win) and ids seen already.
func (h hostSource) endedSessions(ctx context.Context, since time.Time, want map[string]bool, have map[string]bool) ([]Session, error) {
	entries, err := h.ledgerSessions(ctx, since)
	if err != nil {
		return nil, err
	}
	scanned := map[string]bool{}
	var out []Session
	for _, e := range entries {
		if len(want) > 0 && !want[strings.ToLower(e.repo)] {
			continue
		}
		for _, wd := range h.worktreeDirs(e.repo, e.branch) {
			key := wd + "\x00" + e.agent
			if scanned[key] {
				continue
			}
			scanned[key] = true
			for _, f := range h.diskSessions(wd, e.agent) {
				if have[f.id] {
					continue
				}
				have[f.id] = true
				_, _, start := readHead(f.path)
				if start.IsZero() {
					start = e.at
				}
				if start.Before(since) {
					continue
				}
				s := Session{ID: f.id, Repo: e.repo, Agent: f.kind, Start: start, Task: readTask(wd)}
				if !h.o.NoTurns {
					if s.Turns, err = h.turnsAt(f.path, f.kind); err != nil {
						return nil, fmt.Errorf("memory eval: session %s: %w", f.id, err)
					}
				}
				out = append(out, s)
			}
		}
	}
	return out, nil
}

// RepoCount is one repo's session counts either side of the split.
type RepoCount struct {
	Repo          string
	Before, After int
}

// CountByRepo counts the sessions Run would use, by repo (lower case, sorted),
// before and at-or-after cfg.Split.
func CountByRepo(all []Session, cfg Config) []RepoCount {
	m := map[string]*RepoCount{}
	for _, b := range selectSessions(all, cfg) {
		k := strings.ToLower(b.Repo)
		c := m[k]
		if c == nil {
			c = &RepoCount{Repo: k}
			m[k] = c
		}
		if b.Start.Before(cfg.Split) {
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
