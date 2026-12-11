package noteeval

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	infraAgent "github.com/bouwerp/aiman/internal/infra/agent"
	"github.com/bouwerp/aiman/internal/transcript"
)

// HostSourceOptions configures NewHostSource.
type HostSourceOptions struct {
	DB   *sql.DB // serve's database
	Home string  // the host user's home, where agent transcripts live
	// Roots are the directories holding <repo>@<branch> worktrees; they
	// locate the transcripts of ended sessions, which serve's table no longer holds.
	Roots   []string
	NoTurns bool // list sessions without reading their transcripts (--dry-run)
}

// TaskFileName is the session task file Task is read from.
const TaskFileName = ".aiman_task.md"

// pageLimit is the transcript page size the host source reads with.
const pageLimit = 200

type hostSource struct{ o HostSourceOptions }

// NewHostSource reads serve's stored sessions with a repo and no members,
// skipping hidden roles, with turns from each agent's transcript.
func NewHostSource(o HostSourceOptions) Source { return hostSource{o: o} }

func (h hostSource) Sessions(ctx context.Context, since time.Time, repos []string) ([]Session, error) {
	if h.o.DB == nil {
		return nil, errors.New("memory eval: host source has no database")
	}
	q := `SELECT id, repo_name, COALESCE(agent_name, ''), created_at, COALESCE(role, ''),
		COALESCE(agent_session_id, ''), COALESCE(agent_session_path, ''), COALESCE(working_directory, '')
		FROM sessions WHERE COALESCE(repo_name, '') != ''`
	members, err := h.hasMembersTable(ctx)
	if err != nil {
		return nil, err
	}
	if members {
		q += ` AND id NOT IN (SELECT session_id FROM session_repos)`
	}
	rows, err := h.o.DB.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("memory eval: read sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	want := map[string]bool{}
	for _, r := range repos {
		want[strings.ToLower(r)] = true
	}
	type row struct {
		s                      Session
		agentID, agentPath, wd string
	}
	var picked []row
	have := map[string]bool{}
	for rows.Next() {
		var r row
		var created sql.NullTime
		var role string
		if err := rows.Scan(&r.s.ID, &r.s.Repo, &r.s.Agent, &created, &role, &r.agentID, &r.agentPath, &r.wd); err != nil {
			return nil, fmt.Errorf("memory eval: read sessions: %w", err)
		}
		have[r.agentID] = true
		if domain.SessionRole(role).Hidden() || !created.Valid || created.Time.Before(since) {
			continue
		}
		if len(want) > 0 && !want[strings.ToLower(r.s.Repo)] {
			continue
		}
		r.s.Start = created.Time
		picked = append(picked, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory eval: read sessions: %w", err)
	}
	_ = rows.Close()
	out := make([]Session, 0, len(picked))
	for _, r := range picked {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if h.o.NoTurns {
			r.s.Task = ""
			out = append(out, r.s)
			continue
		}
		turns, err := h.turns(r.s.Agent, r.agentID, r.agentPath, r.wd)
		if err != nil {
			return nil, fmt.Errorf("memory eval: session %s: %w", r.s.ID, err)
		}
		r.s.Turns, r.s.Gets = turns, GetsFrom(turns)
		r.s.Task = readTask(r.wd)
		out = append(out, r.s)
	}
	ended, err := h.endedSessions(ctx, since, want, have)
	if err != nil {
		return nil, err
	}
	return append(out, ended...), nil
}

func (h hostSource) hasMembersTable(ctx context.Context) (bool, error) {
	var n int
	err := h.o.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'session_repos'`).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("memory eval: read schema: %w", err)
	}
	return n > 0, nil
}

// turns reads every page of a session's transcript, oldest first. A session
// with no transcript, or whose file is gone, has no turns.
func (h hostSource) turns(agentName, agentID, agentPath, wd string) ([]Turn, error) {
	path, kind, err := transcript.Locate(h.o.Home, infraAgent.BaseOf(agentName), agentID, agentPath, wd)
	if err != nil {
		if errors.Is(err, transcript.ErrNoTranscript) {
			return nil, nil
		}
		return nil, err
	}
	return h.turnsAt(path, kind)
}

// turnsAt reads one transcript file's turns.
func (h hostSource) turnsAt(path, kind string) ([]Turn, error) {
	n, err := normaliserFor(path, kind)
	if err != nil {
		if errors.Is(err, transcript.ErrNoTranscript) {
			return nil, nil
		}
		return nil, err
	}
	ix := transcript.NewIndex(path, n, transcript.IndexOptions{})
	var pages [][]Turn
	var before *transcript.Cursor
	for {
		p, err := ix.Page(before, pageLimit)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, nil
			}
			return nil, err
		}
		if p.Reset && before != nil {
			// The file changed under the read: start again from the newest page.
			pages, before = nil, nil
			continue
		}
		pages = append(pages, p.Items)
		if p.Before == nil || len(p.Items) == 0 {
			break
		}
		before = p.Before
	}
	var out []Turn
	for _, pg := range slices.Backward(pages) {
		out = append(out, pg...)
	}
	return out, nil
}

// normaliserFor builds a fresh normaliser for one transcript file.
func normaliserFor(path, kind string) (transcript.Normaliser, error) {
	var n transcript.Normaliser
	switch kind {
	case "claude":
		dir := strings.TrimSuffix(path, ".jsonl")
		n = transcript.NewClaudeWith(transcript.ClaudeOptions{SubagentMeta: transcript.ClaudeMetaLookup(dir)})
	case "codex":
		n = transcript.NewCodex()
	case "pi":
		n = transcript.NewPi()
	case "qwen":
		n = transcript.NewQwen()
	case "grok":
		n = transcript.NewGrokWith(transcript.GrokOptions{SessionDir: filepath.Dir(path)})
	default:
		return nil, fmt.Errorf("%w: agent %q", transcript.ErrNoTranscript, kind)
	}
	if pk := n.PositionKind(); pk != transcript.PositionOffset && pk != transcript.PositionOrdinal {
		return nil, fmt.Errorf("%w: the %s reader is not available", transcript.ErrNoTranscript, kind)
	}
	return n, nil
}

// readTask is the text of <wd>/.aiman_task.md between "# Task" and the next
// "## " heading, trimmed; "" when the file or the section is missing.
func readTask(wd string) string {
	if wd == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(wd, TaskFileName)) //nolint:gosec // G304: the session's own working directory from serve's database
	if err != nil {
		return ""
	}
	return taskSection(string(raw))
}

func taskSection(doc string) string {
	lines := strings.Split(doc, "\n")
	for i, l := range lines {
		if strings.TrimRight(l, " \r") != "# Task" {
			continue
		}
		var body []string
		for _, b := range lines[i+1:] {
			if strings.HasPrefix(b, "## ") {
				break
			}
			body = append(body, b)
		}
		return strings.TrimSpace(strings.Join(body, "\n"))
	}
	return ""
}

var contextGet = regexp.MustCompile(`aiman context get ([0-9a-f][0-9a-f-]{6,})`)

// GetsFrom lists the note ids a session fetched with `aiman context get`, in order.
func GetsFrom(turns []Turn) []string {
	var out []string
	for _, t := range turns {
		if t.ToolCall == nil {
			continue
		}
		for _, m := range contextGet.FindAllStringSubmatch(t.ToolCall.Input, -1) {
			out = append(out, m[1])
		}
	}
	return out
}
