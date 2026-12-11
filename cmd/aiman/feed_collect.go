package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/bouwerp/aiman/internal/feedcollect"
	"github.com/bouwerp/aiman/internal/feeddb"
	"github.com/bouwerp/aiman/internal/feedsources"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/server"
	"gopkg.in/yaml.v3"
)

// runFeedCollect is `aiman feed collect` (hidden): the feed collector daemon.
// It runs one source per subscription in ~/.aiman/feed-sources.yaml and
// reloads that file while it runs, until SIGINT or SIGTERM. It exits 0 at
// once when feed.enabled is not true.
func runFeedCollect(args []string) error {
	if len(args) > 0 {
		if args[0] == "--help" || args[0] == "-h" {
			fmt.Println("usage: aiman feed collect (run by aiman-feed.service)")
			return nil
		}
		return fmt.Errorf("aiman feed collect takes no arguments")
	}
	dir, err := config.GetDir()
	if err != nil {
		return err
	}
	cfg, err := readFeedCollectConfig(filepath.Join(dir, config.ConfigName))
	if err != nil {
		return err
	}
	if !cfg.Feed.EnabledOrDefault() {
		log.Printf("feed: feed.enabled is not true; the collector does not run")
		return nil
	}
	retention := cfg.Feed.RetentionOrDefault()

	db, err := feeddb.OpenWriter(feeddb.Path(dir))
	if err != nil {
		return err
	}
	defer db.Close()

	home := filepath.Dir(dir)
	store := feedsources.Store{Path: feedsources.Path(home)}
	c, err := feedcollect.New(feedcollect.Options{
		DB:    db,
		Store: store,
		Deps: feedcollect.Deps{
			Home:  home,
			Serve: &cfg,
			RPC:   feedServeRPC(server.SocketPath(dir)),
			GH:    feedGH,
			HTTP:  &http.Client{Timeout: feedHTTPTimeout},
			Log:   log.Printf,
		},
		DefaultRetention: retention,
		Log:              log.Printf,
	})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Printf("feed: collector started (%s, default retention %s)", store.Path, retention)
	if err := c.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	log.Printf("feed: collector stopped")
	return nil
}

// feedHTTPTimeout bounds one HTTP call a feed source makes.
const feedHTTPTimeout = 30 * time.Second

// readFeedCollectConfig reads the host's config.yaml as serve does; a
// missing file is the zero config.
func readFeedCollectConfig(path string) (config.Config, error) {
	var cfg config.Config
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// feedServeRPC calls serve's socket as the operator (no caller), whatever
// AIMAN_ID the collector's environment holds.
func feedServeRPC(sock string) feedcollect.RPCFunc {
	client := server.Client{Socket: sock}
	return func(ctx context.Context, method string, params any, out any) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := os.Stat(sock); err != nil {
			return fmt.Errorf("%w: %s", server.ErrServerNotRunning, sock)
		}
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		resp, err := client.CallRaw(method, raw)
		if err != nil {
			return err
		}
		if resp.Error != nil {
			return resp.Error
		}
		b, err := json.Marshal(resp.Result)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, out)
	}
}

// feedGH runs the host's gh and returns its stdout even on a non-zero exit,
// because `gh api --include` prints a 304's status line before it exits 1.
func feedGH(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if msg := strings.TrimSpace(string(exit.Stderr)); msg != "" {
			err = fmt.Errorf("%w: %s", err, strings.SplitN(msg, "\n", 2)[0])
		}
	}
	return out, err
}
