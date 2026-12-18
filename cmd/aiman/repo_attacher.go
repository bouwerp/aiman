package main

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/usecase"
)

// repoReachableTimeout bounds the gh lookup that checks a repository exists.
const repoReachableTimeout = 15 * time.Second

// repoAttacher is serve's server.RepoAttacher: it attaches over the flow
// manager on the host's own executor.
type repoAttacher struct {
	flow   *usecase.FlowManager
	remote domain.RemoteExecutor
}

func newRepoAttacher(flow *usecase.FlowManager, remote domain.RemoteExecutor) *repoAttacher {
	return &repoAttacher{flow: flow, remote: remote}
}

func (a *repoAttacher) Reachable(ctx context.Context, slug string) error {
	ctx, cancel := context.WithTimeout(ctx, repoReachableTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "repo", "view", slug, "--json", "name").CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		if i := strings.IndexByte(msg, '\n'); i >= 0 {
			msg = msg[:i]
		}
		return fmt.Errorf("gh repo view %s: %s", slug, msg)
	}
	return nil
}

func (a *repoAttacher) Attach(ctx context.Context, sess domain.Session, spec domain.RepoSpec) (domain.SessionRepo, error) {
	return a.flow.AttachRepo(ctx, a.remote, sess, spec)
}

func (a *repoAttacher) Remove(ctx context.Context, _ domain.Session, m domain.SessionRepo) error {
	return a.flow.RemoveAttachedRepo(ctx, a.remote, m)
}
