package usecase

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/remotefile"
	"github.com/bouwerp/aiman/internal/shellx"
)

const ContextPackPrompt = `Read ` + domain.AimanContextFileName + ` — it contains notes from earlier sessions on this host. Use aiman context get ID for the full note.`

type contextRemote interface {
	Execute(ctx context.Context, cmd string) (string, error)
	WriteFile(ctx context.Context, path string, content []byte) error
}

func FetchContextPack(ctx context.Context, remote contextRemote, group, repo string) string {
	if remote == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(`PATH="$HOME/.local/bin:$PATH" aiman context pack`)
	if g := domain.ContextGroup(group); g != "" {
		b.WriteString(" --group ")
		b.WriteString(shellx.Quote(g))
	}
	if r := strings.TrimSpace(repo); r != "" {
		b.WriteString(" --repo ")
		b.WriteString(shellx.Quote(r))
	}
	out, err := remote.Execute(ctx, b.String())
	if err != nil {
		return ""
	}
	return parseContextPackOutput(out)
}

func parseContextPackOutput(out string) string {
	out = strings.TrimSpace(out)
	if out == "" {
		return ""
	}
	var parsed struct {
		Text string `json:"text"`
	}
	if json.Unmarshal([]byte(out), &parsed) == nil && strings.TrimSpace(parsed.Text) != "" {
		return parsed.Text
	}
	if i := strings.Index(out, "{"); i >= 0 {
		if json.Unmarshal([]byte(out[i:]), &parsed) == nil && strings.TrimSpace(parsed.Text) != "" {
			return parsed.Text
		}
	}
	if strings.Contains(out, "# Shared context") {
		return out
	}
	return ""
}

func InjectSharedContext(ctx context.Context, remote contextRemote, worktreePath, group, repo, prompt string) string {
	if remote == nil {
		return prompt
	}
	pack := FetchContextPack(ctx, remote, group, repo)
	if strings.TrimSpace(pack) == "" {
		return prompt
	}
	if err := contextstore.WriteSessionPack(ctx, remote, worktreePath, pack); err != nil {
		return prompt
	}
	// Context first, task second. Agents act on the first instruction they read
	// and treat what follows as detail, so a task ahead of the pointer to earlier
	// notes gets started before the notes are opened — which is the whole point
	// of writing them.
	return joinPrompt(ContextPackPrompt, prompt)
}

// MemoryFileName is the file a memory-backed pack is written to in the
// session's working directory.
const MemoryFileName = ".aiman_memory.md"

const MemoryPackPrompt = "Read " + MemoryFileName + ": it holds what aiman remembers about this repository and this task. Use aiman context find <words> for more."

// memoryTaskMaxRunes bounds the task text sent to the pack command.
const memoryTaskMaxRunes = 2000

// SessionPackRequest names what a session's pack is built for.
type SessionPackRequest struct {
	Dir     string // working directory the file goes into
	Group   string
	Repos   []string // one for a plain session, the members' slugs in order for a workspace
	Issue   string   // issue key
	Task    string   // issue summary and description, else the initial prompt
	Session string   // session id
}

// InjectSessionMemory asks serve for one pack for the whole session. A
// memory-backed answer is written to MemoryFileName; a files answer (or one
// from an older serve with no source) keeps the shared-context file. Any
// failure leaves the prompt as it was.
func InjectSessionMemory(ctx context.Context, remote contextRemote, r SessionPackRequest, prompt string) string {
	if remote == nil {
		return prompt
	}
	out, err := remote.Execute(ctx, sessionPackCommand(r))
	if err != nil {
		return prompt
	}
	text, source := parseSessionPack(out)
	if strings.TrimSpace(text) == "" {
		return prompt
	}
	if source != "memory" {
		if err := contextstore.WriteSessionPack(ctx, remote, r.Dir, text); err != nil {
			return prompt
		}
		return joinPrompt(ContextPackPrompt, prompt)
	}
	body := domain.AimanScaffoldHeader + text
	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	if _, err := remotefile.WriteIfChanged(ctx, remote, filepath.Join(r.Dir, MemoryFileName), []byte(body)); err != nil {
		return prompt
	}
	return joinPrompt(MemoryPackPrompt, prompt)
}

func sessionPackCommand(r SessionPackRequest) string {
	var b strings.Builder
	b.WriteString(`PATH="$HOME/.local/bin:$PATH" aiman context pack`)
	flag := func(name, v string) {
		if v = strings.TrimSpace(v); v != "" {
			b.WriteString(" --" + name + " " + shellx.Quote(v))
		}
	}
	flag("group", domain.ContextGroup(r.Group))
	var repos []string
	for _, repo := range r.Repos {
		if repo = strings.TrimSpace(repo); repo != "" {
			repos = append(repos, repo)
		}
	}
	if len(repos) == 1 {
		flag("repo", repos[0])
	} else if len(repos) > 1 {
		flag("repos", strings.Join(repos, ","))
	}
	task := strings.TrimSpace(r.Task)
	if rs := []rune(task); len(rs) > memoryTaskMaxRunes {
		task = string(rs[:memoryTaskMaxRunes])
	}
	flag("task", task)
	flag("issue", r.Issue)
	flag("session", r.Session)
	return b.String()
}

// parseSessionPack reads the pack answer's text and source. Output that is not
// the JSON answer falls back to parseContextPackOutput with no source.
func parseSessionPack(out string) (text, source string) {
	out = strings.TrimSpace(out)
	var parsed struct {
		Text   string `json:"text"`
		Source string `json:"source"`
	}
	if i := strings.Index(out, "{"); i >= 0 && json.Unmarshal([]byte(out[i:]), &parsed) == nil {
		return parsed.Text, parsed.Source
	}
	return parseContextPackOutput(out), ""
}

// sessionTask is the task text a pack is ranked against: the issue's summary
// and description when the session has an issue, else the initial prompt.
func sessionTask(issue *domain.Issue, initial string) string {
	if issue != nil && strings.TrimSpace(issue.Summary+issue.Description) != "" {
		return strings.TrimSpace(issue.Summary + "\n\n" + issue.Description)
	}
	return initial
}

// InjectWorkspaceContext is InjectSharedContext for a multi-repo session: it
// packs the shared context once per member slug and writes one file holding
// every note once, in the order the packs listed them.
func InjectWorkspaceContext(ctx context.Context, remote contextRemote, dir, group string, repos []string, prompt string) string {
	if remote == nil {
		return prompt
	}
	var packs []string
	for _, r := range repos {
		packs = append(packs, FetchContextPack(ctx, remote, group, r))
	}
	pack := mergeContextPacks(packs)
	if pack == "" {
		return prompt
	}
	if err := contextstore.WriteSessionPack(ctx, remote, dir, pack); err != nil {
		return prompt
	}
	return joinPrompt(ContextPackPrompt, prompt)
}

// mergeContextPacks keeps the first pack's header lines and every note line
// ("- ...") once.
func mergeContextPacks(packs []string) string {
	var head, notes []string
	seen := map[string]bool{}
	for _, p := range packs {
		if strings.TrimSpace(p) == "" {
			continue
		}
		first := head == nil
		for _, line := range strings.Split(strings.TrimSpace(p), "\n") {
			if strings.HasPrefix(line, "- ") {
				if !seen[line] {
					seen[line] = true
					notes = append(notes, line)
				}
				continue
			}
			if first {
				head = append(head, line)
			}
		}
	}
	if len(notes) == 0 {
		return ""
	}
	return strings.TrimSpace(strings.Join(head, "\n")) + "\n\n" + strings.Join(notes, "\n") + "\n"
}

func PutSnapshotContext(ctx context.Context, remote contextRemote, snap *domain.SessionSnapshot, group string) error {
	if remote == nil || snap == nil {
		return nil
	}
	e := contextstore.EntryFromSnapshot(snap, group, snap.SessionID)
	homeOut, err := remote.Execute(ctx, `printf %s "$HOME"`)
	if err != nil {
		return fmt.Errorf("remote home: %w", err)
	}
	home := strings.TrimSpace(homeOut)
	if home == "" {
		return fmt.Errorf("remote home is empty")
	}
	root := filepath.Join(home, config.DirName, contextstore.DirName)
	p, body, err := contextstore.EncodeFile(root, e)
	if err != nil {
		return err
	}
	if _, err := remote.Execute(ctx, "mkdir -p "+shellx.Quote(filepath.Dir(p))); err != nil {
		return fmt.Errorf("creating context dir: %w", err)
	}
	_, err = remotefile.WriteIfChanged(ctx, remote, p, body)
	return err
}
