package usecase

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/bouwerp/aiman/internal/domain"
	infraGit "github.com/bouwerp/aiman/internal/infra/git"
	"github.com/bouwerp/aiman/internal/infra/graphify"
	"github.com/bouwerp/aiman/internal/shellx"
)

// repoBaseName is the repository name of an owner/name slug, lower case.
func repoBaseName(slug string) string {
	return strings.ToLower(slug[strings.LastIndex(slug, "/")+1:])
}

// AttachedMemberDir is the directory name of the worktree a repository
// attached to sess gets. A plain session gets a sibling of its own worktree,
// <name>@<branch>; a workspace session gets <name> under its workspace
// directory. A name equal, ignoring case, to the repository name of the
// session's own repository or of any member becomes <owner>-<name>.
func AttachedMemberDir(sess domain.Session, slug string) (string, error) {
	owner, name, ok := strings.Cut(slug, "/")
	if !ok || owner == "" || name == "" {
		return "", fmt.Errorf("repository %q is not owner/name", slug)
	}
	clash := sess.RepoName != "" && repoBaseName(sess.RepoName) == strings.ToLower(name)
	for _, m := range sess.Members {
		if repoBaseName(m.Repo) == strings.ToLower(name) {
			clash = true
		}
	}
	dirName := name
	if clash {
		dirName = owner + "-" + name
	}
	if sess.IsWorkspace() {
		return dirName, nil
	}
	return infraGit.ScopedWorktreeDir(dirName, sess.Branch)
}

// AttachRepo makes a worktree of spec.Repo on the session's branch beside the
// session's own worktree (or under its workspace directory), prepares it as a
// member and rewrites the task file's repositories section. The returned
// member is not stored. Any failure after the worktree exists removes it.
func (m *FlowManager) AttachRepo(ctx context.Context, remote domain.RemoteExecutor, sess domain.Session, spec domain.RepoSpec) (domain.SessionRepo, error) {
	wg, ok := m.gitManager.(domain.WorkspaceGit)
	if !ok {
		return domain.SessionRepo{}, errors.New("attaching a repository is not supported by this git manager")
	}
	if sess.Branch == "" {
		return domain.SessionRepo{}, errors.New("the session has no branch")
	}
	dir, err := AttachedMemberDir(sess, spec.Repo)
	if err != nil {
		return domain.SessionRepo{}, err
	}
	var memberPath string
	if sess.IsWorkspace() {
		memberPath = sess.WorktreePath + "/" + dir
	} else {
		root := remote.GetRoot()
		if root == "" {
			root = path.Dir(sess.WorktreePath)
		}
		memberPath = strings.TrimSuffix(root, "/") + "/" + dir
	}
	repo := domain.Repo{Name: spec.Repo}

	busy, err := wg.BranchCheckedOut(ctx, remote, repo, sess.Branch)
	if err != nil {
		return domain.SessionRepo{}, fmt.Errorf("check branch %s in %s: %w", sess.Branch, spec.Repo, err)
	}
	if busy {
		return domain.SessionRepo{}, fmt.Errorf("WORKTREE_EXISTS: branch %s is checked out in %s", sess.Branch, spec.Repo)
	}
	out, err := remote.Execute(ctx, fmt.Sprintf("if [ -e %s ]; then echo EXISTS; fi", shellx.Quote(memberPath)))
	if err != nil {
		return domain.SessionRepo{}, fmt.Errorf("check %s: %w", memberPath, err)
	}
	if strings.Contains(out, "EXISTS") {
		return domain.SessionRepo{}, fmt.Errorf("WORKTREE_EXISTS: %s already exists", memberPath)
	}

	wt, err := wg.SetupWorkspaceMember(ctx, remote, repo, sess.Branch, spec.Base, memberPath)
	if err != nil {
		return domain.SessionRepo{}, fmt.Errorf("set up %s: %w", spec.Repo, err)
	}
	member := domain.SessionRepo{
		Repo:         spec.Repo,
		Branch:       sess.Branch,
		BaseBranch:   sessionBaseBranch(spec.Base, wt.Base),
		WorktreePath: memberPath,
		Ord:          len(sess.Members),
	}
	fail := func(err error) (domain.SessionRepo, error) {
		// The caller's context may be the one that failed.
		if rerr := wg.RemoveWorkspaceMember(context.WithoutCancel(ctx), remote, repo, memberPath); rerr != nil {
			infraGit.ReportProgress(ctx, fmt.Sprintf("Member %s not removed: %v", spec.Repo, rerr))
		}
		return domain.SessionRepo{}, err
	}
	if _, err := m.prepareMember(ctx, remote, domain.SessionConfig{}, repo, memberPath, sess.ID); err != nil {
		return fail(fmt.Errorf("mark %s as a member: %w", spec.Repo, err))
	}
	TrustWorkspacePaths(ctx, remote, memberPath, "")
	if _, err := remote.Execute(ctx, graphify.BackgroundUpdateScript(memberPath)); err != nil {
		infraGit.ReportProgress(ctx, fmt.Sprintf("graphify update not started: %v", err))
	}
	if dir := sess.WorkingDirectory; dir != "" {
		members := append(append([]domain.SessionRepo(nil), sess.Members...), member)
		if err := ReplaceWorkspaceRepositories(ctx, remote, dir, sess, members); err != nil {
			return fail(fmt.Errorf("write the repositories to the task file: %w", err))
		}
	}
	return member, nil
}

// RemoveAttachedRepo removes the worktree of an attached member.
func (m *FlowManager) RemoveAttachedRepo(ctx context.Context, remote domain.RemoteExecutor, member domain.SessionRepo) error {
	wg, ok := m.gitManager.(domain.WorkspaceGit)
	if !ok {
		return errors.New("removing an attached repository is not supported by this git manager")
	}
	return wg.RemoveWorkspaceMember(ctx, remote, domain.Repo{Name: member.Repo}, member.WorktreePath)
}
