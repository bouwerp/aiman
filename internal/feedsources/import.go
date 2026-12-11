package feedsources

import (
	"slices"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// ImportLegacy turns the feed.sessions, feed.github and feed.slack blocks
// into the subscriptions aiman/local, github/notifications and, with a Slack
// login, slack/main, then marks the file imported. Once Imported is set it
// changes nothing, so a subscription the operator removed stays removed.
func ImportLegacy(store Store, cfg config.FeedConfig, slackLoggedIn bool) error {
	return store.Update(func(f *File) error {
		if f.Imported {
			return nil
		}
		add := func(s Subscription) {
			if !slices.ContainsFunc(f.Subscriptions, func(o Subscription) bool { return o.ID == s.ID }) {
				f.Subscriptions = append(f.Subscriptions, s)
			}
		}
		add(Subscription{
			ID: "aiman/local", Kind: domain.FeedKindAiman, Name: "local", Account: "local",
			Enabled: cfg.SourceOn(config.FeedSourceAiman),
			Scope:   Scope{Groups: slices.Clone(cfg.Sessions.Groups)},
		})
		add(Subscription{
			ID: "github/notifications", Kind: domain.FeedKindGitHub, Name: "notifications", Account: "github.com",
			Enabled: cfg.SourceOn(config.FeedSourceGitHub),
			Scope:   Scope{Repos: slices.Clone(cfg.GitHub.Repos)},
		})
		if slackLoggedIn {
			add(Subscription{
				ID: "slack/main", Kind: domain.FeedKindSlack, Name: "main", Account: "main",
				Enabled: cfg.SourceOn(config.FeedSourceSlack),
				Scope:   Scope{Exclude: slices.Clone(cfg.Slack.Exclude), Bots: slices.Clone(cfg.Slack.Bots)},
			})
		}
		f.Imported = true
		return nil
	})
}

// LegacySet reports whether any of the blocks ImportLegacy reads is set, so
// serve can warn that they no longer apply after the import.
func LegacySet(cfg config.FeedConfig) bool {
	return cfg.Sessions.Enabled != nil || len(cfg.Sessions.Groups) > 0 ||
		cfg.GitHub.Enabled != nil || len(cfg.GitHub.Repos) > 0 ||
		cfg.Slack.Enabled != nil || len(cfg.Slack.Exclude) > 0 || len(cfg.Slack.Bots) > 0
}
