package git

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/shellx"
)

type Manager struct {
	cfg *config.GitConfig
}

func NewManager(cfg *config.GitConfig) *Manager {
	if cfg == nil {
		yes := true
		cfg = &config.GitConfig{IncludePersonal: &yes}
	}
	return &Manager{cfg: cfg}
}

type ghRepo struct {
	Name          string `json:"name"`
	URL           string `json:"url"`
	SSHUrl        string `json:"sshUrl"`
	NameWithOwner string `json:"nameWithOwner"`
	PushedAt      string `json:"pushedAt"`
	UpdatedAt     string `json:"updatedAt"`
}

func (m *Manager) ListRepos(ctx context.Context) ([]domain.Repo, error) {
	var allRepos []domain.Repo

	// Fetch repos owned by the authenticated user (default on; see config.PersonalReposEnabled).
	if config.PersonalReposEnabled(m.cfg) {
		personalRepos, err := m.fetchPersonalRepos(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch personal repos: %w", err)
		}
		allRepos = append(allRepos, personalRepos...)
	}

	// Fetch repos from configured orgs
	for _, org := range m.cfg.IncludeOrgs {
		orgRepos, err := m.fetchOrgRepos(ctx, org)
		if err != nil {
			// One unreachable org must not lose the others. This goes to the log
			// file, never stdout: the TUI owns the terminal and a stray write
			// corrupts the display.
			log.Printf("failed to fetch repos for org %s: %v", org, err)
			continue
		}
		allRepos = append(allRepos, orgRepos...)
	}

	// Apply include/exclude filters
	filteredRepos := m.applyFilters(allRepos)
	sortReposByRecentActivity(filteredRepos)

	return filteredRepos, nil
}

func (m *Manager) fetchPersonalRepos(ctx context.Context) ([]domain.Repo, error) {
	// No owner argument: lists repos for the authenticated GitHub user (not orgs).
	// --limit is above gh's default (30).
	cmd := exec.CommandContext(ctx, "gh", "repo", "list", "--limit", "200", "--json", "name,url,sshUrl,nameWithOwner,pushedAt,updatedAt")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("failed to list personal repositories: %w, output: %s", err, string(output))
	}

	return m.parseGhRepos(output)
}

func (m *Manager) fetchOrgRepos(ctx context.Context, org string) ([]domain.Repo, error) {
	cmd := exec.CommandContext(ctx, "gh", "repo", "list", org, "--limit", "200", "--json", "name,url,sshUrl,nameWithOwner,pushedAt,updatedAt")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("failed to list org repositories for %s: %w, output: %s", org, err, string(output))
	}

	return m.parseGhRepos(output)
}

func (m *Manager) parseGhRepos(output []byte) ([]domain.Repo, error) {
	var ghRepos []ghRepo
	if err := json.Unmarshal(output, &ghRepos); err != nil {
		return nil, fmt.Errorf("failed to parse gh output: %w", err)
	}

	repos := make([]domain.Repo, len(ghRepos))
	for i, r := range ghRepos {
		// Use full name if available, otherwise just name
		displayName := r.NameWithOwner
		if displayName == "" {
			displayName = r.Name
		}
		// Prefer SSH URL if available, as it's often more reliable on remote hosts (assuming keys are set up)
		repoURL := r.SSHUrl
		if repoURL == "" {
			repoURL = r.URL
		}
		repos[i] = domain.Repo{
			Name:           displayName,
			URL:            repoURL,
			LastActivityAt: githubRepoActivityTime(r.PushedAt, r.UpdatedAt),
		}
	}

	return repos, nil
}

func githubRepoActivityTime(pushedAt, updatedAt string) time.Time {
	var pushed, updated time.Time
	if pushedAt != "" {
		if t, err := time.Parse(time.RFC3339, pushedAt); err == nil {
			pushed = t
		}
	}
	if updatedAt != "" {
		if t, err := time.Parse(time.RFC3339, updatedAt); err == nil {
			updated = t
		}
	}
	switch {
	case !pushed.IsZero() && (pushed.After(updated) || updated.IsZero()):
		return pushed
	case !updated.IsZero():
		return updated
	default:
		return time.Time{}
	}
}

func sortReposByRecentActivity(repos []domain.Repo) {
	slices.SortStableFunc(repos, func(a, b domain.Repo) int {
		if c := b.LastActivityAt.Compare(a.LastActivityAt); c != 0 {
			return c
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
}

func (m *Manager) applyFilters(repos []domain.Repo) []domain.Repo {
	if len(m.cfg.IncludePatterns) == 0 && len(m.cfg.ExcludePatterns) == 0 {
		return repos
	}

	var filtered []domain.Repo

	for _, repo := range repos {
		// Check exclude patterns first
		if m.matchesAny(repo.Name, m.cfg.ExcludePatterns) {
			continue
		}

		// If include patterns are specified, only include matching repos
		if len(m.cfg.IncludePatterns) > 0 {
			if m.matchesAny(repo.Name, m.cfg.IncludePatterns) {
				filtered = append(filtered, repo)
			}
		} else {
			// No include patterns, include everything not excluded
			filtered = append(filtered, repo)
		}
	}

	return filtered
}

func (m *Manager) matchesAny(s string, patterns []string) bool {
	for _, pattern := range patterns {
		// Try exact match first
		if s == pattern {
			return true
		}
		// Try regex match
		if matched, err := regexp.MatchString(pattern, s); err == nil && matched {
			return true
		}
	}
	return false
}

func (m *Manager) SetupWorktree(ctx context.Context, repo domain.Repo, branch string) (domain.Worktree, error) {
	worktreeDir, err := ScopedWorktreeDir(repo.Name, branch)
	if err != nil {
		return domain.Worktree{}, err
	}
	worktreePath := fmt.Sprintf("../%s", worktreeDir)

	cmd := exec.CommandContext(ctx, "git", "worktree", "add", "--", worktreePath, branch)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return domain.Worktree{}, fmt.Errorf("failed to setup worktree: %w, output: %s", err, string(output))
	}

	wt, err := filepath.Abs(worktreePath)
	if err != nil {
		wt = worktreePath
	}
	_ = m.ensureAimanTaskGitignoredLocal(ctx, wt)

	return domain.Worktree{
		Path:   worktreePath,
		Branch: branch,
	}, nil
}

const aimanTaskIgnoreLine = domain.AimanGeneratedFileGlob
const aimanTaskIgnoreComment = domain.AimanGeneratedIgnoreComment

func aimanTaskGitignoreBashScript(worktreePath string) string {
	return fmt.Sprintf(`wt=%s
git -C "$wt" rev-parse --git-dir >/dev/null 2>&1 || exit 0
ign="$wt/.gitignore"
com=%s
line=%s
if [ -f "$ign" ] && grep -qxF "$line" "$ign"; then exit 0; fi
if [ ! -f "$ign" ]; then
  { echo "$com"; echo "$line"; } > "$ign"
else
  { echo ""; echo "$com"; echo "$line"; } >> "$ign"
fi`, shellx.Quote(worktreePath), shellx.Quote(aimanTaskIgnoreComment), shellx.Quote(aimanTaskIgnoreLine))
}

// EnsureAimanSessionFilesGitignored appends Aiman's generated session scaffolding ignore rule to the worktree's .gitignore when absent.
func (m *Manager) EnsureAimanSessionFilesGitignored(ctx context.Context, remote domain.RemoteExecutor, worktreePath string) error {
	if strings.TrimSpace(worktreePath) == "" {
		return nil
	}
	script := aimanTaskGitignoreBashScript(worktreePath)
	_, err := remote.Execute(ctx, "bash -ce "+shellx.Quote(script))
	return err
}

func (m *Manager) ensureAimanTaskGitignoredLocal(ctx context.Context, worktreePath string) error {
	script := aimanTaskGitignoreBashScript(worktreePath)
	cmd := exec.CommandContext(ctx, "bash", "-ce", script)
	_, err := cmd.CombinedOutput()
	return err
}
func (m *Manager) SetupSharedWorkspace(ctx context.Context, remote domain.RemoteExecutor, repo domain.Repo, branch string) (_ domain.Worktree, err error) {
	defer func() { err = WrapRemoteError(err) }()
	repoName := extractRepoName(repo.Name)
	remoteRoot := remote.GetRoot()
	if remoteRoot == "" {
		return domain.Worktree{}, fmt.Errorf("remote root not configured")
	}

	var repoPath string
	cleanRoot := strings.TrimRight(remoteRoot, "/")
	if strings.HasSuffix(cleanRoot, "/"+repoName) || cleanRoot == repoName {
		repoPath = cleanRoot
	} else {
		repoPath = fmt.Sprintf("%s/%s", cleanRoot, repoName)
	}

	if err := m.EnsureHealthyRepo(ctx, remote, repo); err != nil {
		return domain.Worktree{}, fmt.Errorf("failed to ensure repo exists: %w", err)
	}

	// We checkout the branch directly in the main clone directory.
	script := fmt.Sprintf(`
set -e
cd %s
git checkout main || git checkout master || git checkout -
git pull
git branch -D -- %s || true
git checkout -b %s
`, shellx.Quote(repoPath), shellx.Quote(branch), shellx.Quote(branch))

	if _, err := remote.Execute(ctx, script); err != nil {
		return domain.Worktree{}, fmt.Errorf("failed to prepare shared workspace branch %s: %w", branch, err)
	}

	return domain.Worktree{
		Path:   repoPath,
		Branch: branch,
	}, nil
}

func (m *Manager) SetupRemoteWorktree(ctx context.Context, remote domain.RemoteExecutor, repo domain.Repo, branch string, baseBranch string) (_ domain.Worktree, err error) {
	defer func() { err = WrapRemoteError(err) }()
	repoName := extractRepoName(repo.Name)
	remoteRoot := remote.GetRoot()
	if remoteRoot == "" {
		return domain.Worktree{}, fmt.Errorf("remote root not configured")
	}

	var repoPath string
	cleanRoot := strings.TrimRight(remoteRoot, "/")
	if strings.HasSuffix(cleanRoot, "/"+repoName) || cleanRoot == repoName {
		repoPath = cleanRoot
	} else {
		repoPath = fmt.Sprintf("%s/%s", cleanRoot, repoName)
	}

	worktreeDir, err := ScopedWorktreeDir(repo.Name, branch)
	if err != nil {
		return domain.Worktree{}, err
	}
	legacyDir, err := legacyWorktreeDir(branch)
	if err != nil {
		return domain.Worktree{}, err
	}

	// Worktree is placed alongside the main repository
	worktreePath := fmt.Sprintf("%s/../%s", repoPath, worktreeDir)
	legacyWorktreePath := fmt.Sprintf("%s/../%s", repoPath, legacyDir)

	// Safety: the cleaned worktree path must be strictly inside the repos root —
	// not equal to it (empty/dot worktreeDir), not above it, and not the main repo.
	cleanedWT := filepath.Clean(filepath.Join(repoPath, "..", worktreeDir))
	reposRoot := filepath.Clean(filepath.Dir(filepath.Clean(repoPath)))
	switch {
	case cleanedWT == filepath.Clean(repoPath):
		return domain.Worktree{}, fmt.Errorf("branch name %q would place the worktree inside the main repository directory — choose a different name", branch)
	case cleanedWT == reposRoot:
		return domain.Worktree{}, fmt.Errorf("branch name %q resolves to the repos root directory — choose a different name", branch)
	case !strings.HasPrefix(cleanedWT, reposRoot+"/"):
		return domain.Worktree{}, fmt.Errorf("branch name %q would place the worktree outside the repos root — choose a different name", branch)
	}

	if err := ensureHealthyRepo(ctx, remote, repoPath, repo.URL, m.partialCloneOver(ctx)); err != nil {
		return domain.Worktree{}, err
	}

	// Check if the new namespaced worktree directory already exists.
	if exists, _ := remote.Execute(ctx, "bash -c "+shellx.Quote(fmt.Sprintf("if [ -d %s ]; then echo EXISTS; fi", shellx.Quote(worktreePath)))); strings.Contains(exists, "EXISTS") {
		gitCheck, _ := remote.Execute(ctx, fmt.Sprintf("git -C %s rev-parse --git-dir 2>/dev/null || echo BROKEN", shellx.Quote(worktreePath)))
		if strings.TrimSpace(gitCheck) != "BROKEN" {
			return domain.Worktree{}, fmt.Errorf("WORKTREE_EXISTS")
		}
		_, _ = remote.Execute(ctx, fmt.Sprintf("git -C %s worktree unlock %s 2>/dev/null || true", shellx.Quote(repoPath), shellx.Quote(worktreePath)))
		if rmErr := safeRmWorktree(ctx, remote, worktreePath, repoPath); rmErr != nil {
			return domain.Worktree{}, fmt.Errorf("failed to remove broken worktree directory: %w", rmErr)
		}
	}

	// Probe the legacy branch-only path for the same repo before creating a new worktree.
	// This keeps pre-namespaced worktrees attachable while avoiding cross-repo path stomps.
	if legacyWorktreePath != worktreePath {
		owned, healthy, err := worktreePathBelongsToRepo(ctx, remote, repoPath, legacyWorktreePath)
		if err != nil {
			return domain.Worktree{}, err
		}
		if owned && healthy {
			return domain.Worktree{}, fmt.Errorf("WORKTREE_EXISTS")
		}
	}

	// Prune stale worktree metadata before adding — ensures git worktree add succeeds
	// even if a previous termination left stale entries behind.
	_, _ = remote.Execute(ctx, fmt.Sprintf("git -C %s worktree prune --expire=now 2>/dev/null || true", shellx.Quote(repoPath)))

	// Determine base branch. Try origin/HEAD first (set by git clone and always
	// reflects the remote's actual default), then fall back to well-known names,
	// then fall back to HEAD (works for repos with non-standard default branches).
	if baseBranch == "" {
		baseBranch = detectBaseBranch(ctx, remote, repoPath)
	}
	if baseBranch == "" {
		return domain.Worktree{}, fmt.Errorf("failed to create worktree: cannot determine default branch for %s — the repository may have no commits", repoPath)
	}

	// A branch origin already has starts at origin/<branch> and tracks it, so
	// the session continues that work; -B resets a stale local branch of the
	// same name. Any other branch is cut from the base. The base is still
	// reported either way so diffs against it keep working.
	startPoint, track := baseBranch, ""
	if remoteBranchExists(ctx, remote, repoPath, branch) {
		startPoint, track = "origin/"+branch, "--track "
	}

	// Create worktree
	reportProgress(ctx, fmt.Sprintf("Creating worktree %s...", worktreeDir))
	worktreeCmd := fmt.Sprintf("git -C %s worktree add %s-B %s -- %s %s", shellx.Quote(repoPath), track, shellx.Quote(branch), shellx.Quote("../"+worktreeDir), shellx.Quote(startPoint))
	_, worktreeErr := remote.Execute(ctx, worktreeCmd)
	if worktreeErr != nil {
		return domain.Worktree{}, fmt.Errorf("failed to create worktree: %w", worktreeErr)
	}

	// Resolve worktree path
	resolvedPath := worktreePath
	if out, err := remote.Execute(ctx, fmt.Sprintf("realpath %s", shellx.Quote(worktreePath))); err == nil {
		resolvedPath = strings.TrimSpace(out)
	}
	if err := prepareWorktreeForSession(ctx, remote, repoPath, resolvedPath); err != nil {
		return domain.Worktree{}, err
	}

	return domain.Worktree{
		Path:   resolvedPath,
		Branch: branch,
		Base:   baseBranch,
	}, nil
}

func (m *Manager) ListRemoteBranches(ctx context.Context, remote domain.RemoteExecutor, repo domain.Repo) ([]string, error) {
	repoName := extractRepoName(repo.Name)
	remoteRoot := remote.GetRoot()
	if remoteRoot == "" {
		return nil, fmt.Errorf("remote root not configured")
	}

	cleanRoot := strings.TrimRight(remoteRoot, "/")
	var repoPath string
	if strings.HasSuffix(cleanRoot, "/"+repoName) || cleanRoot == repoName {
		repoPath = cleanRoot
	} else {
		repoPath = fmt.Sprintf("%s/%s", cleanRoot, repoName)
	}

	if err := ensureHealthyRepo(ctx, remote, repoPath, repo.URL, m.partialCloneOver(ctx)); err != nil {
		return nil, err
	}

	out, err := remote.Execute(ctx, fmt.Sprintf("git -C %s branch -r --sort=-committerdate", shellx.Quote(repoPath)))
	if err != nil {
		return nil, fmt.Errorf("failed to list remote branches: %w", err)
	}

	var branches []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, "->") {
			continue
		}
		branch := strings.TrimPrefix(line, "origin/")
		branches = append(branches, branch)
	}
	return branches, nil
}

func (m *Manager) SetupRemoteWorktreeFromBranch(ctx context.Context, remote domain.RemoteExecutor, repo domain.Repo, branch string) (_ domain.Worktree, err error) {
	defer func() { err = WrapRemoteError(err) }()
	repoName := extractRepoName(repo.Name)
	remoteRoot := remote.GetRoot()
	if remoteRoot == "" {
		return domain.Worktree{}, fmt.Errorf("remote root not configured")
	}

	cleanRoot := strings.TrimRight(remoteRoot, "/")
	var repoPath string
	if strings.HasSuffix(cleanRoot, "/"+repoName) || cleanRoot == repoName {
		repoPath = cleanRoot
	} else {
		repoPath = fmt.Sprintf("%s/%s", cleanRoot, repoName)
	}

	if err := ensureHealthyRepo(ctx, remote, repoPath, repo.URL, m.partialCloneOver(ctx)); err != nil {
		return domain.Worktree{}, err
	}

	worktreeDir, err := ScopedWorktreeDir(repo.Name, branch)
	if err != nil {
		return domain.Worktree{}, err
	}
	legacyDir, err := legacyWorktreeDir(branch)
	if err != nil {
		return domain.Worktree{}, err
	}
	worktreePath := fmt.Sprintf("%s/../%s", repoPath, worktreeDir)
	legacyWorktreePath := fmt.Sprintf("%s/../%s", repoPath, legacyDir)

	// Safety: the cleaned worktree path must be strictly inside the repos root.
	cleanedWT := filepath.Clean(filepath.Join(repoPath, "..", worktreeDir))
	reposRoot := filepath.Clean(filepath.Dir(filepath.Clean(repoPath)))
	switch {
	case cleanedWT == filepath.Clean(repoPath):
		return domain.Worktree{}, fmt.Errorf("branch name %q would place the worktree inside the main repository directory — choose a different name", branch)
	case cleanedWT == reposRoot:
		return domain.Worktree{}, fmt.Errorf("branch name %q resolves to the repos root directory — choose a different name", branch)
	case !strings.HasPrefix(cleanedWT, reposRoot+"/"):
		return domain.Worktree{}, fmt.Errorf("branch name %q would place the worktree outside the repos root — choose a different name", branch)
	}

	// Check for existing worktree for this branch via git worktree list.
	// Parse the porcelain output to find the registered path so we can validate its health.
	listOut, _ := remote.Execute(ctx, fmt.Sprintf("git -C %s worktree list --porcelain", shellx.Quote(repoPath)))
	var registeredWTPath string
	var currentWTPath string
	for _, line := range strings.Split(listOut, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "worktree ") {
			currentWTPath = strings.TrimPrefix(line, "worktree ")
		} else if line == "branch refs/heads/"+branch {
			registeredWTPath = currentWTPath
		}
	}
	if registeredWTPath != "" {
		// Branch is registered — check if git is healthy at that path.
		gitCheck, _ := remote.Execute(ctx, fmt.Sprintf("git -C %s rev-parse --git-dir 2>/dev/null || echo BROKEN", shellx.Quote(registeredWTPath)))
		if strings.TrimSpace(gitCheck) != "BROKEN" {
			return domain.Worktree{}, fmt.Errorf("WORKTREE_EXISTS")
		}
		// Stale/broken worktree — unlock so prune can remove it.
		_, _ = remote.Execute(ctx, fmt.Sprintf("git -C %s worktree unlock %s 2>/dev/null || true", shellx.Quote(repoPath), shellx.Quote(registeredWTPath)))
		if rmErr := safeRmWorktree(ctx, remote, registeredWTPath, repoPath); rmErr != nil {
			return domain.Worktree{}, fmt.Errorf("failed to remove stale worktree directory: %w", rmErr)
		}
	}

	// Check if worktree directory already exists (not registered in git, but the dir is there)
	checkOut, _ := remote.Execute(ctx, "bash -c "+shellx.Quote(fmt.Sprintf("if [ -d %s ]; then echo EXISTS; fi", shellx.Quote(worktreePath))))
	if strings.Contains(checkOut, "EXISTS") {
		// Validate git health
		gitCheck, _ := remote.Execute(ctx, fmt.Sprintf("git -C %s rev-parse --git-dir 2>/dev/null || echo BROKEN", shellx.Quote(worktreePath)))
		if strings.TrimSpace(gitCheck) != "BROKEN" {
			return domain.Worktree{}, fmt.Errorf("WORKTREE_EXISTS")
		}
		// Broken directory — remove it so worktree add can recreate it.
		if rmErr := safeRmWorktree(ctx, remote, worktreePath, repoPath); rmErr != nil {
			return domain.Worktree{}, fmt.Errorf("failed to remove broken worktree directory: %w", rmErr)
		}
	}
	if legacyWorktreePath != worktreePath {
		owned, healthy, err := worktreePathBelongsToRepo(ctx, remote, repoPath, legacyWorktreePath)
		if err != nil {
			return domain.Worktree{}, err
		}
		if owned && healthy {
			return domain.Worktree{}, fmt.Errorf("WORKTREE_EXISTS")
		}
	}

	// Prune stale worktree metadata before adding.
	_, _ = remote.Execute(ctx, fmt.Sprintf("git -C %s worktree prune --expire=now 2>/dev/null || true", shellx.Quote(repoPath)))

	// Create worktree from existing remote branch.
	// First try creating a new local branch tracking the remote (-b). If the local
	// branch already exists (was fetched previously), fall back to checking it out
	// directly without -b.
	worktreeCmd := fmt.Sprintf("git -C %s worktree add -b %s -- %s %s", shellx.Quote(repoPath), shellx.Quote(branch), shellx.Quote("../"+worktreeDir), shellx.Quote("origin/"+branch))
	if out, err := remote.Execute(ctx, worktreeCmd); err != nil {
		if !strings.Contains(out, "already exists") {
			return domain.Worktree{}, fmt.Errorf("failed to create worktree from branch %s: %w", branch, err)
		}
		// Local branch exists — check it out into the worktree directly
		worktreeCmd = fmt.Sprintf("git -C %s worktree add -- %s %s", shellx.Quote(repoPath), shellx.Quote("../"+worktreeDir), shellx.Quote(branch))
		if _, err2 := remote.Execute(ctx, worktreeCmd); err2 != nil {
			return domain.Worktree{}, fmt.Errorf("failed to create worktree from branch %s: %w", branch, err2)
		}
	}

	// Resolve worktree path
	resolvedPath := worktreePath
	if out, err := remote.Execute(ctx, fmt.Sprintf("realpath %s", shellx.Quote(worktreePath))); err == nil {
		resolvedPath = strings.TrimSpace(out)
	}
	if err := prepareWorktreeForSession(ctx, remote, repoPath, resolvedPath); err != nil {
		return domain.Worktree{}, err
	}

	return domain.Worktree{
		Path:   resolvedPath,
		Branch: branch,
	}, nil
}

// EnsureHealthyRepo is the exported wrapper around ensureHealthyRepo. It
// computes the repo path from the remote root and repo name, then calls
// the full health check: clone-if-missing, verify-or-recover.
func (m *Manager) EnsureHealthyRepo(ctx context.Context, remote domain.RemoteExecutor, repo domain.Repo) (err error) {
	defer func() { err = WrapRemoteError(err) }()
	repoName := extractRepoName(repo.Name)
	remoteRoot := remote.GetRoot()
	if remoteRoot == "" {
		return fmt.Errorf("remote root not configured")
	}
	cleanRoot := strings.TrimRight(remoteRoot, "/")
	var repoPath string
	if strings.HasSuffix(cleanRoot, "/"+repoName) || cleanRoot == repoName {
		repoPath = cleanRoot
	} else {
		repoPath = fmt.Sprintf("%s/%s", cleanRoot, repoName)
	}
	return ensureHealthyRepo(ctx, remote, repoPath, repo.URL, m.partialCloneOver(ctx))
}

// ensureHealthyRepo is the single entry point for ensuring a git repository is
// ready to use. It follows a simple two-step policy:
//
//  1. If the directory does not exist → clone from repoURL (error if no URL).
//  2. If the directory exists → verify it is in sync with its origin remote.
//     Any failure (no .git, no remote, local changes, local commits not on
//     remote, fetch errors) triggers a backup to /tmp then a fresh reclone.
//
// Automatic clone/recovery is blocked whenever sibling worktrees still point at
// the repository's shared .git/worktrees metadata, because recloning the main
// repository would invalidate those linked worktrees.
func ensureHealthyRepo(ctx context.Context, remote domain.RemoteExecutor, repoPath, repoURL string, partialOver int64) error {
	repoName := filepath.Base(filepath.Clean(repoPath))

	// Step 1: if directory is absent, clone.
	if err := remote.ValidateDir(ctx, repoPath); err != nil {
		if err := blockWhenLinkedWorktreesExist(ctx, remote, repoPath, "cloned"); err != nil {
			return err
		}
		if repoURL == "" {
			return fmt.Errorf("repository not found at %s and no URL configured — please clone it manually", repoPath)
		}
		reportProgress(ctx, fmt.Sprintf("Repository %s not found — cloning from remote...", repoName))
		return cloneRepo(ctx, remote, repoPath, repoURL, partialOver)
	}

	// Step 2: directory exists — resolve the recovery URL before running checks
	// so recoverRepo always has something to clone from.
	reportProgress(ctx, fmt.Sprintf("Checking repository %s...", repoName))
	effectiveURL := repoURL
	if effectiveURL == "" {
		if out, err := remote.Execute(ctx, fmt.Sprintf("git -C %s remote get-url origin 2>/dev/null", shellx.Quote(repoPath))); err == nil && strings.TrimSpace(out) != "" {
			effectiveURL = strings.TrimSpace(out)
		}
		if effectiveURL == "" {
			if out, _ := remote.Execute(ctx, fmt.Sprintf(
				`awk '/\[remote "origin"\]/{f=1} f && /url/{print $3; exit}' %s/.git/config 2>/dev/null`,
				shellx.Quote(repoPath))); strings.TrimSpace(out) != "" {
				effectiveURL = strings.TrimSpace(out)
			}
		}
	}

	// Must be a valid git repo.
	if _, err := remote.Execute(ctx, fmt.Sprintf("git -C %s rev-parse --git-dir", shellx.Quote(repoPath))); err != nil {
		if err := blockWhenLinkedWorktreesExist(ctx, remote, repoPath, "recovered"); err != nil {
			return err
		}
		reportProgress(ctx, fmt.Sprintf("Repository %s has no .git directory — recovering...", repoName))
		return recoverRepo(ctx, remote, repoPath, effectiveURL, partialOver)
	}

	// Ensure the repository has the correct origin remote.
	if _, err := remote.Execute(ctx, fmt.Sprintf("git -C %s remote get-url origin 2>/dev/null", shellx.Quote(repoPath))); err != nil {
		// Origin remote is missing. Try to add it if we have a URL.
		if effectiveURL != "" {
			reportProgress(ctx, fmt.Sprintf("Adding origin remote for %s...", repoName))
			if _, addErr := remote.Execute(ctx, fmt.Sprintf("git -C %s remote add origin %s", shellx.Quote(repoPath), shellx.Quote(effectiveURL))); addErr != nil {
				return fmt.Errorf("repository %s has no origin remote and failed to add it: %w", repoPath, addErr)
			}
		} else {
			return fmt.Errorf("repository at %s has no origin remote and no remote URL configured — please configure origin manually", repoPath)
		}
	} else if repoURL != "" {
		// Origin exists but check if URL matches repoURL, if not update it.
		currentURLOut, _ := remote.Execute(ctx, fmt.Sprintf("git -C %s remote get-url origin 2>/dev/null", shellx.Quote(repoPath)))
		currentURL := strings.TrimSpace(currentURLOut)
		if currentURL != "" && currentURL != repoURL {
			reportProgress(ctx, fmt.Sprintf("Updating origin remote URL for %s...", repoName))
			if _, setErr := remote.Execute(ctx, fmt.Sprintf("git -C %s remote set-url origin %s", shellx.Quote(repoPath), shellx.Quote(repoURL))); setErr != nil {
				// Fallback: remove and add
				_, _ = remote.Execute(ctx, fmt.Sprintf("git -C %s remote remove origin 2>/dev/null", shellx.Quote(repoPath)))
				if _, addErr := remote.Execute(ctx, fmt.Sprintf("git -C %s remote add origin %s", shellx.Quote(repoPath), shellx.Quote(repoURL))); addErr != nil {
					return fmt.Errorf("failed to update remote URL for %s: %w", repoName, addErr)
				}
			}
		}
	}

	// Fetch must succeed.
	reportProgress(ctx, fmt.Sprintf("Fetching latest changes for %s...", repoName))
	if fetchOut, err := remote.Execute(ctx, fmt.Sprintf("git -C %s fetch origin 2>&1", shellx.Quote(repoPath))); err != nil {
		return fmt.Errorf("failed to fetch from origin remote for %s (check network and SSH credentials):\n%s: %w", repoName, strings.TrimSpace(fetchOut), err)
	}

	// HEAD must be a valid commit (empty/re-init'd repos have no commits).
	headOut, _ := remote.Execute(ctx, fmt.Sprintf(
		`git -C %s rev-parse HEAD 2>/dev/null || echo EMPTY`, shellx.Quote(repoPath)))
	if strings.TrimSpace(headOut) == "EMPTY" {
		if err := blockWhenLinkedWorktreesExist(ctx, remote, repoPath, "recovered"); err != nil {
			return err
		}
		reportProgress(ctx, fmt.Sprintf("Repository %s has no local commits — recovering...", repoName))
		return recoverRepo(ctx, remote, repoPath, effectiveURL, partialOver)
	}

	reportProgress(ctx, fmt.Sprintf("Repository %s is up to date ✓", repoName))
	return nil
}

// partialCloneOver is git.partial_clone_over in bytes; 0 never clones partial.
func (m *Manager) partialCloneOver(ctx context.Context) int64 {
	n, err := m.cfg.PartialCloneThreshold()
	if err != nil {
		reportProgress(ctx, err.Error())
	}
	return n
}

// cloneFlags is the clone's extra flags: --filter=blob:none (a partial clone:
// every commit and tree, file contents fetched when git first reads them)
// when the GitHub repository behind url is over partialOver bytes. A size the
// host cannot read (not GitHub, no gh, no network) gives a full clone.
func cloneFlags(ctx context.Context, remote domain.RemoteExecutor, url string, partialOver int64) string {
	if partialOver <= 0 {
		return ""
	}
	slug := githubSlug(url)
	if slug == "" {
		return ""
	}
	out, err := remote.Execute(ctx, fmt.Sprintf("gh api %s -q .size 2>/dev/null", shellx.Quote("repos/"+slug)))
	if err != nil {
		return ""
	}
	kib, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil || kib*1024 <= partialOver {
		return ""
	}
	reportProgress(ctx, fmt.Sprintf("%s is %d MB, over the partial clone limit (git.partial_clone_over): file contents of old commits download when read", slug, kib>>10))
	return "--filter=blob:none "
}

// githubSlug is owner/name of a github.com clone URL (ssh, scp-like or
// https), else "".
func githubSlug(url string) string {
	u := strings.TrimSpace(url)
	for _, prefix := range []string{"git@github.com:", "ssh://git@github.com/", "https://github.com/", "http://github.com/", "https://www.github.com/"} {
		if rest, ok := strings.CutPrefix(u, prefix); ok {
			rest = strings.TrimSuffix(strings.TrimSuffix(rest, "/"), ".git")
			if parts := strings.Split(rest, "/"); len(parts) == 2 && parts[0] != "" && parts[1] != "" {
				return rest
			}
			return ""
		}
	}
	return ""
}

func cloneRepo(ctx context.Context, remote domain.RemoteExecutor, repoPath, repoURL string, partialOver int64) error {
	cleanedRepo := filepath.Clean(repoPath)
	parentDir := filepath.Dir(cleanedRepo)
	repoName := filepath.Base(cleanedRepo)
	reportProgress(ctx, fmt.Sprintf("Cloning %s...", repoName))
	flags := cloneFlags(ctx, remote, repoURL, partialOver)
	if _, err := remote.Execute(ctx, fmt.Sprintf("mkdir -p %s && git -C %s clone %s%s %s", shellx.Quote(parentDir), shellx.Quote(parentDir), flags, shellx.Quote(repoURL), shellx.Quote(repoName))); err != nil {
		return fmt.Errorf("failed to clone %s from %s: %w", repoName, repoURL, err)
	}
	reportProgress(ctx, fmt.Sprintf("Cloned %s ✓", repoName))
	return nil
}

// recoverRepo backs up repoPath to /tmp and reclones it from repoURL (or from the
// URL discovered in the existing .git/config when repoURL is empty).
func recoverRepo(ctx context.Context, remote domain.RemoteExecutor, repoPath, repoURL string, partialOver int64) error {
	url := strings.TrimSpace(repoURL)
	if url == "" {
		if out, err := remote.Execute(ctx, fmt.Sprintf("git -C %s remote get-url origin 2>/dev/null", shellx.Quote(repoPath))); err == nil {
			url = strings.TrimSpace(out)
		}
		if url == "" {
			if out, _ := remote.Execute(ctx, fmt.Sprintf(
				`awk '/\[remote "origin"\]/{f=1} f && /url/{print $3; exit}' %s/.git/config 2>/dev/null`,
				shellx.Quote(repoPath))); strings.TrimSpace(out) != "" {
				url = strings.TrimSpace(out)
			}
		}
	}
	if url == "" {
		return fmt.Errorf("repository at %s is not a valid git repository and no remote URL is available — please reclone manually", repoPath)
	}

	cleanedRepo := filepath.Clean(repoPath)
	parentDir := filepath.Dir(cleanedRepo)
	repoName := filepath.Base(cleanedRepo)

	if parentDir == cleanedRepo || parentDir == "/" || parentDir == "." {
		return fmt.Errorf("repository at %s is unhealthy but the path is unsafe to remove automatically — please reclone manually", repoPath)
	}

	timestamp := time.Now().UTC().Format("20060102-150405")
	backupPath := fmt.Sprintf("/tmp/aiman-repo-backup-%s-%s.tar.gz", repoName, timestamp)
	reportProgress(ctx, fmt.Sprintf("Backing up %s to %s...", repoName, backupPath))
	backupCmd := fmt.Sprintf("tar -C %s -czf %s %s 2>/dev/null && echo OK", shellx.Quote(parentDir), shellx.Quote(backupPath), shellx.Quote(repoName))
	if out, tarErr := remote.Execute(ctx, backupCmd); tarErr != nil || strings.TrimSpace(out) != "OK" {
		return fmt.Errorf("repository at %s is unhealthy and backup to %s failed — aborting reclone to avoid data loss", repoPath, backupPath)
	}

	reportProgress(ctx, fmt.Sprintf("Removing corrupt %s...", repoName))
	if _, rmErr := remote.Execute(ctx, fmt.Sprintf("rm -rf %s", shellx.Quote(cleanedRepo))); rmErr != nil {
		return fmt.Errorf("failed to remove unhealthy repository %s (backed up to %s): %w", repoPath, backupPath, rmErr)
	}

	reportProgress(ctx, fmt.Sprintf("Recloning %s from %s...", repoName, url))
	flags := cloneFlags(ctx, remote, url, partialOver)
	if cloneOut, cloneErr := remote.Execute(ctx, fmt.Sprintf("git -C %s clone %s%s %s 2>&1", shellx.Quote(parentDir), flags, shellx.Quote(url), shellx.Quote(repoName))); cloneErr != nil {
		// Clone failed — restore from backup so the directory isn't left empty.
		reportProgress(ctx, fmt.Sprintf("Clone failed for %s: %s", repoName, strings.TrimSpace(cloneOut)))
		reportProgress(ctx, fmt.Sprintf("Attempting to restore %s from backup...", repoName))
		if restoreOut, restoreErr := remote.Execute(ctx, fmt.Sprintf(
			`tar -C %s -xzf %s 2>&1 && echo OK`, shellx.Quote(parentDir), shellx.Quote(backupPath))); restoreErr != nil || !strings.Contains(restoreOut, "OK") {
			return fmt.Errorf("failed to reclone %s from %s and backup restore also failed (backup at %s): %w", repoName, url, backupPath, cloneErr)
		}
		return fmt.Errorf("failed to reclone %s from %s — restored from backup at %s; check network/SSH access and try again: %w", repoName, url, backupPath, cloneErr)
	}
	reportProgress(ctx, fmt.Sprintf("Repository %s restored ✓", repoName))

	return nil
}

// FindExistingWorktree returns the path to an already-registered, healthy worktree
// for the given branch without creating a new one. Used when the user explicitly
// chooses to attach to an existing worktree from the "Worktree Already Exists" dialog.
func (m *Manager) FindExistingWorktree(ctx context.Context, remote domain.RemoteExecutor, repo domain.Repo, branch string) (_ domain.Worktree, err error) {
	defer func() { err = WrapRemoteError(err) }()
	repoName := extractRepoName(repo.Name)
	remoteRoot := remote.GetRoot()
	if remoteRoot == "" {
		return domain.Worktree{}, fmt.Errorf("remote root not configured")
	}
	cleanRoot := strings.TrimRight(remoteRoot, "/")
	var repoPath string
	if strings.HasSuffix(cleanRoot, "/"+repoName) || cleanRoot == repoName {
		repoPath = cleanRoot
	} else {
		repoPath = fmt.Sprintf("%s/%s", cleanRoot, repoName)
	}

	if err := ensureHealthyRepo(ctx, remote, repoPath, repo.URL, m.partialCloneOver(ctx)); err != nil {
		return domain.Worktree{}, err
	}

	// Search registered worktrees for this branch.
	listOut, _ := remote.Execute(ctx, fmt.Sprintf("git -C %s worktree list --porcelain", shellx.Quote(repoPath)))
	var registeredWTPath string
	var currentWTPath string
	for _, line := range strings.Split(listOut, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "worktree ") {
			currentWTPath = strings.TrimPrefix(line, "worktree ")
		} else if line == "branch refs/heads/"+branch {
			registeredWTPath = currentWTPath
		}
	}
	if registeredWTPath != "" {
		gitCheck, _ := remote.Execute(ctx, fmt.Sprintf("git -C %s rev-parse --git-dir 2>/dev/null || echo BROKEN", shellx.Quote(registeredWTPath)))
		if strings.TrimSpace(gitCheck) != "BROKEN" {
			resolvedPath := registeredWTPath
			if out, err := remote.Execute(ctx, fmt.Sprintf("realpath %s", shellx.Quote(registeredWTPath))); err == nil {
				resolvedPath = strings.TrimSpace(out)
			}
			// Never return the main repo itself as a worktree.
			if filepath.Clean(resolvedPath) == filepath.Clean(repoPath) {
				return domain.Worktree{}, fmt.Errorf("safety: found worktree path resolves to the main repository %q — sessions must use a worktree, not the main repo", repoPath)
			}
			if err := prepareWorktreeForSession(ctx, remote, repoPath, resolvedPath); err != nil {
				return domain.Worktree{}, err
			}
			return domain.Worktree{Path: resolvedPath, Branch: branch}, nil
		}
	}

	worktreeDir, err := ScopedWorktreeDir(repo.Name, branch)
	if err != nil {
		return domain.Worktree{}, err
	}
	legacyDir, err := legacyWorktreeDir(branch)
	if err != nil {
		return domain.Worktree{}, err
	}

	// Fallback: check both the new namespaced path and the legacy branch-only path.
	for _, candidate := range []string{
		fmt.Sprintf("%s/../%s", repoPath, worktreeDir),
		fmt.Sprintf("%s/../%s", repoPath, legacyDir),
	} {
		if candidate == "" {
			continue
		}
		owned, healthy, err := worktreePathBelongsToRepo(ctx, remote, repoPath, candidate)
		if err != nil {
			return domain.Worktree{}, err
		}
		if !owned || !healthy {
			continue
		}
		resolvedPath := candidate
		if out, err := remote.Execute(ctx, fmt.Sprintf("realpath %s", shellx.Quote(candidate))); err == nil {
			resolvedPath = strings.TrimSpace(out)
		}
		if filepath.Clean(resolvedPath) == filepath.Clean(repoPath) {
			return domain.Worktree{}, fmt.Errorf("safety: computed worktree path resolves to the main repository %q — sessions must use a worktree, not the main repo", repoPath)
		}
		if err := prepareWorktreeForSession(ctx, remote, repoPath, resolvedPath); err != nil {
			return domain.Worktree{}, err
		}
		return domain.Worktree{Path: resolvedPath, Branch: branch}, nil
	}

	return domain.Worktree{}, fmt.Errorf("no existing healthy worktree found for branch %s", branch)
}

type progressKeyType struct{}

// WithProgress attaches a progress callback to ctx. ensureHealthyRepo and
// recoverRepo call it to report what they are doing in real time.
func WithProgress(ctx context.Context, fn func(string)) context.Context {
	return context.WithValue(ctx, progressKeyType{}, fn)
}

func reportProgress(ctx context.Context, msg string) {
	ReportProgress(ctx, msg)
}

// ReportProgress emits a progress message to the callback installed by
// WithProgress, if any. Exported so the session flow can report the steps it
// runs outside this package; without that the UI sits on the last git message
// while later work runs, which reads as a hang.
func ReportProgress(ctx context.Context, msg string) {
	if fn, ok := ctx.Value(progressKeyType{}).(func(string)); ok {
		fn(msg)
	}
}

func extractRepoName(fullName string) string {
	parts := strings.Split(fullName, "/")
	return parts[len(parts)-1]
}

const worktreeDirSeparator = "@"

// ScopedWorktreeDir is the worktree directory name for repo on branch,
// <repo name>@<branch with / as ->.
func ScopedWorktreeDir(repoFullName, branch string) (string, error) {
	branchPart, err := worktreeBranchDir(branch)
	if err != nil {
		return "", err
	}
	repoName := extractRepoName(repoFullName)
	if repoName == "" {
		return "", fmt.Errorf("repository name is required to compute worktree path")
	}
	return repoName + worktreeDirSeparator + branchPart, nil
}

func legacyWorktreeDir(branch string) (string, error) {
	return worktreeBranchDir(branch)
}

func worktreeBranchDir(branch string) (string, error) {
	dir := strings.ReplaceAll(strings.TrimSpace(branch), "/", "-")
	if dir == "" {
		return "", fmt.Errorf("branch name %q produces an empty worktree directory name — choose a non-empty branch name", branch)
	}
	return dir, nil
}

// ComputeMainRepoPath returns the expected absolute path of the main (bare) repo
// clone on the remote, given the remote root and the full repo name (owner/repo or just repo).
// This is the directory that must never be used as a session working directory.
func ComputeMainRepoPath(remoteRoot, repoFullName string) string {
	return computeMainRepoPath(remoteRoot, repoFullName)
}

func computeMainRepoPath(remoteRoot, repoFullName string) string {
	repoName := extractRepoName(repoFullName)
	cleanRoot := strings.TrimRight(remoteRoot, "/")
	if strings.HasSuffix(cleanRoot, "/"+repoName) || cleanRoot == repoName {
		return filepath.Clean(cleanRoot)
	}
	return filepath.Clean(fmt.Sprintf("%s/%s", cleanRoot, repoName))
}

// safeRmWorktree executes `rm -rf path` on the remote only after verifying that
// the cleaned path is strictly inside reposRoot (the parent directory of repoPath).
// This prevents accidentally deleting the main repo, the repos root, or any ancestor
// when path contains embedded `../` components or when stored paths are corrupted.
func safeRmWorktree(ctx context.Context, remote domain.RemoteExecutor, path, repoPath string) error {
	if path == "" {
		return fmt.Errorf("refusing to rm -rf empty path")
	}
	reposRoot := filepath.Clean(filepath.Dir(filepath.Clean(repoPath)))
	cleaned := filepath.Clean(path)
	// Must be strictly inside reposRoot (not equal to it, not above it).
	if cleaned == reposRoot || !strings.HasPrefix(cleaned, reposRoot+"/") {
		return fmt.Errorf("refusing to rm -rf %q: path is not strictly inside repos root %q — manual cleanup required", path, reposRoot)
	}
	// Must not be the main repository itself.
	if cleaned == filepath.Clean(repoPath) {
		return fmt.Errorf("refusing to rm -rf %q: path is the main repository — manual cleanup required", path)
	}
	_, err := remote.Execute(ctx, fmt.Sprintf("rm -rf %s", shellx.Quote(path)))
	return err
}

func worktreePathBelongsToRepo(ctx context.Context, remote domain.RemoteExecutor, repoPath, worktreePath string) (owned bool, healthy bool, err error) {
	existsOut, err := remote.Execute(ctx, "bash -c "+shellx.Quote(fmt.Sprintf("if [ -d %s ]; then echo EXISTS; fi", shellx.Quote(worktreePath))))
	if err != nil || !strings.Contains(existsOut, "EXISTS") {
		return false, false, nil
	}

	gitDirOut, err := remote.Execute(ctx, fmt.Sprintf("git -C %s rev-parse --git-dir 2>/dev/null || echo BROKEN", shellx.Quote(worktreePath)))
	if err != nil || strings.TrimSpace(gitDirOut) == "BROKEN" {
		return false, false, nil
	}

	commonDirOut, err := remote.Execute(ctx, fmt.Sprintf("git -C %s rev-parse --git-common-dir 2>/dev/null || echo BROKEN", shellx.Quote(worktreePath)))
	if err != nil {
		return false, false, fmt.Errorf("failed to inspect git common dir for worktree %s: %w", worktreePath, err)
	}
	commonDir := strings.TrimSpace(commonDirOut)
	if commonDir == "BROKEN" || commonDir == "" {
		return false, false, nil
	}
	if commonDir == ".git" {
		return filepath.Clean(worktreePath) == filepath.Clean(repoPath), true, nil
	}
	return filepath.Clean(commonDir) == filepath.Clean(filepath.Join(repoPath, ".git")), true, nil
}

func prepareWorktreeForSession(ctx context.Context, remote domain.RemoteExecutor, repoPath, worktreePath string) error {
	sparseOut, err := remote.Execute(ctx, fmt.Sprintf(`git -C %s config --bool core.sparseCheckout 2>/dev/null || echo false`, shellx.Quote(worktreePath)))
	if err != nil {
		return fmt.Errorf("failed to inspect sparse-checkout state for worktree %s: %w", worktreePath, err)
	}
	if strings.TrimSpace(sparseOut) != "true" {
		return nil
	}
	if _, err := remote.Execute(ctx, fmt.Sprintf(`git -C %s config extensions.worktreeConfig true`, shellx.Quote(repoPath))); err != nil {
		return fmt.Errorf("failed to enable per-worktree git config for %s: %w", repoPath, err)
	}
	if _, err := remote.Execute(ctx, fmt.Sprintf(`git -C %s sparse-checkout disable`, shellx.Quote(worktreePath))); err != nil {
		return fmt.Errorf("failed to disable sparse-checkout for worktree %s: %w", worktreePath, err)
	}
	return nil
}

// DisableSparseCheckoutLocal repairs a local synced worktree if it arrived in a
// sparse state. It is a no-op when the path isn't a git worktree or isn't sparse.
func DisableSparseCheckoutLocal(ctx context.Context, worktreePath string) error {
	if strings.TrimSpace(worktreePath) == "" {
		return nil
	}

	checkCmd := exec.CommandContext(ctx, "git", "-C", worktreePath, "rev-parse", "--is-inside-work-tree")
	checkOut, err := checkCmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(checkOut)) != "true" {
		return nil
	}

	sparseCmd := exec.CommandContext(ctx, "git", "-C", worktreePath, "config", "--bool", "core.sparseCheckout")
	sparseOut, err := sparseCmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(sparseOut)) != "true" {
		return nil
	}

	disableCmd := exec.CommandContext(ctx, "git", "-C", worktreePath, "sparse-checkout", "disable")
	if disableOut, err := disableCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to disable sparse-checkout for local worktree %s: %w, output: %s", worktreePath, err, strings.TrimSpace(string(disableOut)))
	}

	return nil
}

func blockWhenLinkedWorktreesExist(ctx context.Context, remote domain.RemoteExecutor, repoPath, action string) error {
	worktrees, err := findLinkedWorktrees(ctx, remote, repoPath)
	if err != nil {
		return err
	}
	if len(worktrees) == 0 {
		return nil
	}
	return fmt.Errorf(
		"repository at %s cannot be %s automatically because linked worktrees still exist: %s",
		repoPath, action, strings.Join(worktrees, ", "),
	)
}

func findLinkedWorktrees(ctx context.Context, remote domain.RemoteExecutor, repoPath string) ([]string, error) {
	script := linkedWorktreeScanScript(repoPath)
	out, err := remote.Execute(ctx, "bash -ce "+shellx.Quote(script))
	if err != nil {
		return nil, fmt.Errorf("failed to scan for linked worktrees for %s: %w", repoPath, err)
	}
	var worktrees []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			worktrees = append(worktrees, line)
		}
	}
	return worktrees, nil
}

// detectBaseBranch returns the best base ref to use for a new worktree.
// It checks in order: origin/HEAD symbolic ref, well-known branch names,
// then HEAD itself (useful for repos whose default branch has any name).
// remoteBranchExists reports whether the last fetch saw branch on origin. It
// reads the printed object id rather than the exit status, so an executor that
// answers an unknown command with empty output reads as "absent".
func remoteBranchExists(ctx context.Context, remote domain.RemoteExecutor, repoPath, branch string) bool {
	out, err := remote.Execute(ctx, fmt.Sprintf("git -C %s rev-parse --verify --quiet %s 2>/dev/null", shellx.Quote(repoPath), shellx.Quote("refs/remotes/origin/"+branch+"^{commit}")))
	return err == nil && strings.TrimSpace(out) != ""
}

func detectBaseBranch(ctx context.Context, remote domain.RemoteExecutor, repoPath string) string {
	// origin/HEAD is set automatically by git clone and always points to the
	// remote's real default branch — most reliable source.
	if out, err := remote.Execute(ctx, fmt.Sprintf("git -C %s rev-parse --abbrev-ref refs/remotes/origin/HEAD 2>/dev/null", shellx.Quote(repoPath))); err == nil {
		if ref := strings.TrimSpace(out); ref != "" && ref != "refs/remotes/origin/HEAD" && strings.HasPrefix(ref, "origin/") {
			return ref
		}
	}
	// Well-known names as fallback for repos where origin/HEAD is unset.
	for _, b := range []string{"origin/main", "origin/master", "main", "master"} {
		if _, err := remote.Execute(ctx, fmt.Sprintf("git -C %s rev-parse --verify %s 2>/dev/null", shellx.Quote(repoPath), b)); err == nil {
			return b
		}
	}
	// Last resort: use whatever HEAD points to — works for any non-empty repo
	// regardless of branch naming convention.
	if _, err := remote.Execute(ctx, fmt.Sprintf("git -C %s rev-parse HEAD 2>/dev/null", shellx.Quote(repoPath))); err == nil {
		return "HEAD"
	}
	return ""
}

func linkedWorktreeScanScript(repoPath string) string {
	return fmt.Sprintf(`repo=%s
parent=$(dirname "$repo")
prefix="$repo/.git/worktrees/"
if [ ! -d "$parent" ]; then exit 0; fi
find "$parent" -mindepth 2 -maxdepth 2 -type f -name .git 2>/dev/null | while read -r gitfile; do
  if grep -Fq "$prefix" "$gitfile"; then dirname "$gitfile"; fi
done | sort -u`, shellx.Quote(filepath.Clean(repoPath)))
}

// FetchOrganizations returns a list of organizations the user has access to
func FetchOrganizations(ctx context.Context) ([]string, error) {
	cmd := exec.CommandContext(ctx, "gh", "org", "list", "--limit", "100")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("failed to list organizations: %w, output: %s", err, string(output))
	}

	// Parse output - each line is an org name
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	var orgs []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			orgs = append(orgs, line)
		}
	}

	return orgs, nil
}

// CommitsAheadOfBase counts commits from the session's base ref to HEAD. It
// prefers origin/<base> and falls back to the local ref. An empty base is
// zero, not an error.
func (m *Manager) CommitsAheadOfBase(ctx context.Context, remote domain.RemoteExecutor, path, base string) (int, error) {
	if strings.TrimSpace(base) == "" {
		return 0, nil
	}
	// detectBaseBranch falls back to HEAD when no branch convention exists.
	// HEAD..HEAD is intentionally zero: without a known base there is no
	// meaningful ahead count, so the V offer stays off.
	// base and path come from stored session fields, so both are quoted for
	// the remote shell.
	dir, ref := shellx.Quote(path), shellx.Quote("origin/"+base)
	cmd := fmt.Sprintf(`git -C %s rev-list --count "$(git -C %s rev-parse -q --verify %s || printf '%%s' %s)..HEAD"`, dir, dir, ref, shellx.Quote(base))
	out, err := remote.Execute(ctx, cmd)
	if err != nil {
		return 0, fmt.Errorf("count commits ahead of %s: %w", base, err)
	}
	var n int
	if _, err := fmt.Sscanf(strings.TrimSpace(out), "%d", &n); err != nil {
		return 0, fmt.Errorf("count commits ahead of %s: %w", base, err)
	}
	return n, nil
}

func (m *Manager) GetGitStatus(ctx context.Context, remote domain.RemoteExecutor, path string) (domain.GitStatus, error) {
	status := domain.GitStatus{}

	// 1. Get branch and counts via git status --porcelain=v2 --branch
	// v2 is easier to parse for these specific requirements
	cmd := fmt.Sprintf("git -C %s status --porcelain=v2 --branch", shellx.Quote(path))
	output, err := remote.Execute(ctx, cmd)
	if err != nil {
		return status, fmt.Errorf("failed to get git status: %w", err)
	}

	lines := strings.Split(output, "\n")
	for _, line := range lines {
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "# branch.head "):
			status.Branch = strings.TrimPrefix(line, "# branch.head ")
		case strings.HasPrefix(line, "# branch.upstream "):
			status.TrackingRemote = strings.TrimPrefix(line, "# branch.upstream ")
			status.HasUpstream = true
		case strings.HasPrefix(line, "# branch.ab "):
			parts := strings.Fields(line)
			if len(parts) >= 4 {
				_, _ = fmt.Sscanf(parts[2], "+%d", &status.Ahead)
				_, _ = fmt.Sscanf(parts[3], "-%d", &status.Behind)
			}
		case strings.HasPrefix(line, "? "):
			status.UntrackedCount++
		case len(line) > 3:
			// v2 porcelain lines start with 1 (tracked) or 2 (renamed/copied)
			// Character at index 2 is staged change, index 3 is unstaged change
			if line[0] == '1' || line[0] == '2' {
				if line[2] != '.' {
					status.StagedCount++
				}
				if line[3] != '.' {
					status.UnstagedCount++
				}
			}
		}
	}

	// 2. Get unpushed commits count (more reliable than porcelain if multiple remotes involved)
	if status.HasUpstream {
		cmd = fmt.Sprintf("git -C %s rev-list --count @{u}..HEAD", shellx.Quote(path))
		out, err := remote.Execute(ctx, cmd)
		if err == nil {
			_, _ = fmt.Sscanf(strings.TrimSpace(out), "%d", &status.UnpushedCommits)
		}
	}

	// 3. Pull request via gh (current branch, with --repo/--head fallback)
	originOut, _ := remote.Execute(ctx, fmt.Sprintf("git -C %s remote get-url origin", shellx.Quote(path)))
	owner, repo, ok := parseGitHubOwnerRepo(strings.TrimSpace(originOut))
	status.PullRequest = resolvePullRequestForBranch(ctx, remote, path, owner, repo, ok, status.Branch)

	return status, nil
}
