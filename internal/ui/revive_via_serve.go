package ui

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/ssh"
	"github.com/bouwerp/aiman/internal/usecase"
)

// reviveCallTimeout covers serve's boot wait plus the SSH round trip.
const reviveCallTimeout = 90 * time.Second

// reviveRPC calls a method on a remote's serve. Tests replace it.
var reviveRPC = func(ctx context.Context, r config.Remote, method string, params any) (json.RawMessage, error) {
	return usecase.ServeRPC(ctx, dialRemoteSSH(r), method, params)
}

// laptopRevive revives a session over ssh from the laptop. It is the path for
// a serve without session.revive. Tests replace it.
var laptopRevive = func(ctx context.Context, r config.Remote, s *domain.Session, opts usecase.ReviveOptions) (bool, error) {
	mgr := ssh.NewManager(ssh.Config{Host: r.Host, User: r.User, Root: r.Root})
	return usecase.ReviveIfNeeded(ctx, mgr, s, opts)
}

// reviveForAttach revives s through serve's session.revive. An old serve
// (ErrRPCUnsupported) gets the laptop revive. After a serve revive the TUI
// does nothing else: serve queues the handover pointer itself. It reports
// whether the laptop path revived the session, which needs a boot pause.
func reviveForAttach(r config.Remote, s *domain.Session, opts usecase.ReviveOptions) (laptopRevived bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), reviveCallTimeout)
	defer cancel()
	_, err = reviveRPC(ctx, r, "session.revive", map[string]any{"session": s.ID})
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, usecase.ErrRPCUnsupported) {
		return false, err
	}
	return laptopRevive(ctx, r, s, opts)
}
