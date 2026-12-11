package memory

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/bouwerp/aiman/internal/domain"
)

// ungrouped is the dashboard's name for no group.
const ungrouped = "ungrouped"

// target is one repo bank of a scope, with the slug its entities name.
type target struct {
	bank     string
	slug     string
	worktree string
}

// scope is what a caller reads and writes. The broker builds it; a caller
// never names a bank, a tag or a filter.
type scope struct {
	operator bool
	ledger   string // ledger id of the caller's rows
	session  string // the retaining session's id
	group    string
	issue    string
	repos    []target
	hidden   bool
}

// hiddenRole reports whether role never retains: the hidden helpers and fixers.
func hiddenRole(r domain.SessionRole) bool {
	return r.Hidden() || r == domain.SessionRoleFixer
}

// scopeOf resolves c. A hidden helper reads its parent's scope; one with no
// parent reads host only.
func scopeOf(c Caller) (scope, error) {
	if c.Operator {
		return scope{operator: true, ledger: domain.MemoryLedger}, nil
	}
	sc := scope{ledger: c.Session.ID, session: c.Session.ID}
	src := c.Session
	if hiddenRole(c.Session.Role) {
		sc.hidden = true
		if c.Parent == nil {
			return sc, nil
		}
		src = *c.Parent
	}
	if src.Group != ungrouped {
		sc.group = src.Group
	}
	sc.issue = src.IssueKey
	repos, err := reposOf(src)
	if err != nil {
		return scope{}, err
	}
	sc.repos = repos
	return sc, nil
}

func reposOf(s domain.Session) ([]target, error) {
	if s.IsWorkspace() {
		out := make([]target, 0, len(s.Members))
		for _, m := range s.Members {
			t, err := targetOf(m.Repo, m.WorktreePath)
			if err != nil {
				return nil, err
			}
			out = append(out, t)
		}
		return out, nil
	}
	if s.RepoName == "" {
		return nil, nil
	}
	t, err := targetOf(s.RepoName, s.WorktreePath)
	if err != nil {
		return nil, err
	}
	return []target{t}, nil
}

func targetOf(slug, worktree string) (target, error) {
	bank, err := RepoBank(slug)
	if err != nil {
		return target{}, err
	}
	return target{bank: bank, slug: strings.ToLower(slug), worktree: worktree}, nil
}

// operatorRepo resolves an operator's repo parameter, or refuses a session's.
func operatorRepo(sc scope, repo string) (*target, error) {
	if repo == "" {
		return nil, nil
	}
	if !sc.operator {
		return nil, fmt.Errorf("%w: only the operator may name a repository", ErrNeedsOperator)
	}
	t, err := targetOf(repo, "")
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// filter is the tags a read of a repo bank sends: the group, else none.
func (sc scope) filter() []string {
	if sc.operator || sc.group == "" {
		return nil
	}
	return []string{"group:" + sc.group}
}

// firstBank is the bank reflect and pages use: the first repo bank, else host.
func (sc scope) firstBank(repo *target) (string, []string) {
	if repo != nil {
		return repo.bank, nil
	}
	if len(sc.repos) > 0 {
		return sc.repos[0].bank, sc.filter()
	}
	return HostBank, nil
}

// tags are the tags of one retain item (spec 4.2).
func (sc scope) tags(kind string) []string {
	if sc.operator {
		if sc.group != "" {
			return []string{"group:" + sc.group, "kind:" + kind}
		}
		return []string{"kind:" + kind}
	}
	tags := []string{"session:" + sc.session}
	if sc.group != "" {
		tags = append(tags, "group:"+sc.group)
	}
	if sc.issue != "" {
		tags = append(tags, "issue:"+sc.issue)
	}
	return append(tags, "kind:"+kind)
}

// touched is the members whose worktree holds one of paths; every member
// when none does.
func touched(repos []target, paths []string) []target {
	var out []target
	for _, t := range repos {
		for _, p := range paths {
			if t.worktree != "" && within(t.worktree, p) {
				out = append(out, t)
				break
			}
		}
	}
	if len(out) == 0 {
		return repos
	}
	return out
}

func within(root, p string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(p))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../") && !filepath.IsAbs(rel)
}
