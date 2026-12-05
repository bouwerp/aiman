package usecase

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/bouwerp/aiman/internal/infra/remotefile"
	"path"
	"strings"

	"github.com/bouwerp/aiman/internal/shellx"
)

const freehandTrustSep = "--aiman-freehand-config--"

// freehandTrustProbe prints $HOME, then, when FreeHand is set up on the host,
// "freehand", the project key of each path (the git root of the resolved
// directory, else the resolved directory, as FreeHand computes it), a
// separator and config.json.
func freehandTrustProbe(paths []string) string {
	var b strings.Builder
	b.WriteString(`printf '%s\n' "$HOME"; if [ -d "$HOME/.freehand" ]; then printf 'freehand\n'`)
	for _, p := range paths {
		q := shellx.Quote(p)
		fmt.Fprintf(&b, `; (cd %s 2>/dev/null && { git rev-parse --show-toplevel 2>/dev/null || pwd -P; }) || printf '\n'`, q)
	}
	fmt.Fprintf(&b, `; printf '%%s\n' '%s'; cat "$HOME/.freehand/config.json" 2>/dev/null; fi; true`, freehandTrustSep)
	return b.String()
}

// EnsureFreehandWorkspaceTrusted records each path's project key as "trusted"
// in the remote ~/.freehand/config.json. A host without ~/.freehand is left
// alone, an "untrusted" decision is kept, other keys are preserved, and a
// config FreeHand could not parse is not rewritten.
func EnsureFreehandWorkspaceTrusted(ctx context.Context, remote workspaceTrustRemote, paths ...string) error {
	if remote == nil {
		return nil
	}
	cleaned := uniqueNonEmpty(paths)
	if len(cleaned) == 0 {
		return nil
	}
	out, err := remote.Execute(ctx, freehandTrustProbe(cleaned))
	if err != nil {
		return fmt.Errorf("probe freehand config: %w", err)
	}
	head, raw, found := strings.Cut(out, freehandTrustSep+"\n")
	lines := strings.Split(head, "\n")
	if !found || len(lines) < 2 || strings.TrimSpace(lines[1]) != "freehand" {
		return nil
	}
	home := strings.TrimSpace(lines[0])
	if home == "" {
		return nil
	}
	doc := map[string]any{}
	if trimmed := strings.TrimSpace(raw); trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &doc); err != nil || doc == nil {
			return fmt.Errorf("parse ~/.freehand/config.json: not a JSON object")
		}
	}
	projects, _ := doc["projects"].(map[string]any)
	if projects == nil {
		projects = map[string]any{}
	}
	changed := false
	for _, key := range lines[2:] {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if cur, ok := projects[key].(string); ok && (cur == "trusted" || cur == "untrusted") {
			continue
		}
		projects[key] = "trusted"
		changed = true
	}
	if !changed {
		return nil
	}
	doc["projects"] = projects
	body, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	dest := path.Join(home, ".freehand", "config.json")
	if _, err := remotefile.WriteIfChanged(ctx, remote, dest, append(body, '\n')); err != nil {
		return fmt.Errorf("write %s: %w", dest, err)
	}
	return nil
}
