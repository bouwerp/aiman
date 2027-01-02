package usecase

import (
	"context"
	"errors"
	"testing"
	"time"
)

// waitRemote answers like ssh.Manager: ExecuteWithTimeout, with output and an
// error, and records the limit it was given.
type waitRemote struct {
	createRemote
	gotTimeout time.Duration
	gotCtxWait time.Duration
	out        string
	err        error
	block      bool
}

func (r *waitRemote) ExecuteWithTimeout(ctx context.Context, _ string, timeout time.Duration) (string, error) {
	r.gotTimeout = timeout
	if dl, ok := ctx.Deadline(); ok {
		r.gotCtxWait = time.Until(dl)
	}
	if r.block {
		<-ctx.Done()
		return "", errors.New("signal: killed")
	}
	return r.out, r.err
}

func TestCreateSessionOnRemoteWaitsLongerThanServe(t *testing.T) {
	r := &waitRemote{out: okCreateResponse}
	if _, err := CreateSessionOnRemote(context.Background(), r, RemoteCreateSpec{Repo: "o/r", Branch: "b"}); err != nil {
		t.Fatal(err)
	}
	// Serve's own client waits 5 minutes; the laptop must outlast it, and
	// never the 30-second ssh default.
	if r.gotCtxWait < 5*time.Minute || r.gotTimeout <= r.gotCtxWait {
		t.Fatalf("wait %s, inner timeout %s: want a wait over 5m and a longer inner limit", r.gotCtxWait, r.gotTimeout)
	}
}

func TestRemoteCreateErrorSortsAnswers(t *testing.T) {
	cases := []struct {
		name, out string
		wait      error
		refused   string
	}{
		{"serve refused", `{"error":{"code":"worktree_exists","message":"branch in use"}}` + "\nError: branch in use", nil, "worktree_exists"},
		{"serve not running", `{"error":{"code":"server_not_running","message":"dial unix: no such file"}}`, nil, "server_not_running"},
		{"cli wait ran out", `{"error":{"code":"invalid_params","message":"read unix @->/x.sock: i/o timeout"}}`, nil, ""},
		{"connection ended", `{"error":{"code":"invalid_params","message":"EOF"}}`, nil, ""},
		{"laptop wait ran out", "", context.DeadlineExceeded, ""},
		{"ssh dropped", "Connection to host closed by remote host.", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := remoteCreateError(tc.out, errors.New("exit status 1"), tc.wait)
			var refused *RemoteCreateRefused
			if tc.refused != "" {
				if !errors.As(err, &refused) || refused.Code != tc.refused {
					t.Fatalf("err %v, want a refusal %s", err, tc.refused)
				}
				if errors.Is(err, ErrRemoteCreatePending) {
					t.Fatal("a refusal must not read as pending")
				}
				return
			}
			if errors.As(err, &refused) || !errors.Is(err, ErrRemoteCreatePending) {
				t.Fatalf("err %v, want ErrRemoteCreatePending", err)
			}
		})
	}
}

func TestCreateSessionOnRemoteTimeoutIsPending(t *testing.T) {
	r := &waitRemote{block: true}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := CreateSessionOnRemote(ctx, r, RemoteCreateSpec{Repo: "o/r", Branch: "b"})
	if !errors.Is(err, ErrRemoteCreatePending) {
		t.Fatalf("err %v, want ErrRemoteCreatePending", err)
	}
}
