//go:build acceptance_p0

// Acceptance tests for intel-feed P0 (docs/specs/intel-feed.md §2). Do not edit: the piece's child must make them pass.

package feedsources_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedsources"
	"github.com/bouwerp/aiman/internal/infra/config"
)

func storeHome(t *testing.T) (string, feedsources.Store) {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".aiman"), 0o700); err != nil {
		t.Fatal(err)
	}
	return home, feedsources.Store{Path: feedsources.Path(home)}
}

func boolp(b bool) *bool { return &b }

func jiraSub(name string) feedsources.Subscription {
	return feedsources.Subscription{
		ID: "jira/" + name, Kind: domain.FeedKindJira, Name: name, Account: "default", Enabled: true,
		Scope: feedsources.Scope{Projects: []string{"PROJ"}},
	}
}

func TestStorePaths(t *testing.T) {
	if got, want := feedsources.Path("/h"), filepath.Join("/h", ".aiman", "feed-sources.yaml"); got != want {
		t.Fatalf("Path = %q, want %q", got, want)
	}
	if got, want := feedsources.AccountsPath("/h"), filepath.Join("/h", ".aiman", "feed-accounts.yaml"); got != want {
		t.Fatalf("AccountsPath = %q, want %q", got, want)
	}
}

func TestStoreMissingFile(t *testing.T) {
	_, st := storeHome(t)
	f, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	if f.Version != 1 || f.Imported || len(f.Subscriptions) != 0 || len(f.Requests) != 0 {
		t.Fatalf("missing file loads as %+v, want the zero File with Version 1", f)
	}
	mt, err := st.ModTime()
	if err != nil || !mt.IsZero() {
		t.Fatalf("ModTime of a missing file = %v, %v; want zero, nil", mt, err)
	}
}

func TestStoreUpdateRoundTripAndMode(t *testing.T) {
	_, st := storeHome(t)
	paused := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	aws := feedsources.Subscription{
		ID: "aws_stacks/prod", Kind: domain.FeedKindAWSStacks, Name: "prod", Account: "prod", Enabled: true,
		PausedUntil: paused, Interval: "10m", Retention: "90d", Condense: boolp(false), Push: boolp(true),
		Scope: feedsources.Scope{
			Regions: []string{"eu-west-1"},
			Stacks:  []feedsources.StackMap{{Glob: "api-*", Repo: "realfi-co/api"}, {Glob: "web"}},
		},
	}
	err := st.Update(func(f *feedsources.File) error {
		f.Subscriptions = append(f.Subscriptions, aws, jiraSub("work"))
		f.Requests = append(f.Requests, feedsources.Request{
			ID: "0123456789abcdef", Sub: "aws_stacks/prod", Op: feedsources.RequestBackfill, Days: 3, At: paused,
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(st.Path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("feed-sources.yaml mode %v, want 0600", info.Mode().Perm())
	}
	lock, err := os.Stat(st.Path + ".lock")
	if err != nil {
		t.Fatalf("lock file: %v", err)
	}
	if lock.Mode().Perm() != 0o600 {
		t.Fatalf("lock file mode %v, want 0600", lock.Mode().Perm())
	}
	mt, err := st.ModTime()
	if err != nil || mt.IsZero() {
		t.Fatalf("ModTime after a write = %v, %v", mt, err)
	}

	f, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	if f.Version != 1 || len(f.Subscriptions) != 2 || len(f.Requests) != 1 {
		t.Fatalf("loaded %+v", f)
	}
	got := f.Subscriptions[0]
	if got.ID != aws.ID || got.Kind != aws.Kind || got.Account != "prod" || !got.Enabled ||
		!got.PausedUntil.Equal(paused) || got.Interval != "10m" || got.Retention != "90d" ||
		got.Condense == nil || *got.Condense || got.Push == nil || !*got.Push {
		t.Fatalf("subscription round trip: %+v", got)
	}
	if !slices.Equal(got.Scope.Regions, []string{"eu-west-1"}) || len(got.Scope.Stacks) != 2 ||
		got.Scope.Stacks[0] != (feedsources.StackMap{Glob: "api-*", Repo: "realfi-co/api"}) || got.Scope.Stacks[1].Glob != "web" {
		t.Fatalf("scope round trip: %+v", got.Scope)
	}
	r := f.Requests[0]
	if r.ID != "0123456789abcdef" || r.Op != feedsources.RequestBackfill || r.Days != 3 || !r.At.Equal(paused) {
		t.Fatalf("request round trip: %+v", r)
	}
}

func TestStoreUpdateRefusesAndKeepsTheFile(t *testing.T) {
	_, st := storeHome(t)
	if err := st.Update(func(f *feedsources.File) error {
		f.Subscriptions = append(f.Subscriptions, jiraSub("work"))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(st.Path)
	if err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	for name, fn := range map[string]func(*feedsources.File) error{
		"duplicate id": func(f *feedsources.File) error {
			f.Subscriptions = append(f.Subscriptions, jiraSub("work"))
			return nil
		},
		"invalid subscription": func(f *feedsources.File) error {
			bad := jiraSub("other")
			bad.Scope = feedsources.Scope{}
			f.Subscriptions = append(f.Subscriptions, bad)
			return nil
		},
		"fn error": func(f *feedsources.File) error {
			f.Subscriptions = nil
			return boom
		},
	} {
		err := st.Update(fn)
		if err == nil {
			t.Fatalf("%s: Update succeeded", name)
		}
		if name == "fn error" && !errors.Is(err, boom) {
			t.Fatalf("fn error: got %v, want the fn's error", err)
		}
		after, rerr := os.ReadFile(st.Path)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if string(after) != string(before) {
			t.Fatalf("%s: refused Update changed the file:\n%s", name, after)
		}
	}
}

func TestStoreConcurrentUpdatesKeepEveryWrite(t *testing.T) {
	_, st := storeHome(t)
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- st.Update(func(f *feedsources.File) error {
				f.Subscriptions = append(f.Subscriptions, jiraSub(fmt.Sprintf("w%02d", i)))
				return nil
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	f, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Subscriptions) != 12 {
		t.Fatalf("subscriptions after 12 concurrent updates = %d, want 12", len(f.Subscriptions))
	}
}

func TestStoreKindDefaults(t *testing.T) {
	type row struct {
		interval                time.Duration
		enabled, condense, push bool
	}
	want := map[domain.FeedSource]row{
		domain.FeedKindAiman:     {time.Minute, true, true, false},
		domain.FeedKindSlack:     {time.Minute, true, true, false},
		domain.FeedKindGitHub:    {2 * time.Minute, true, true, true},
		domain.FeedKindJira:      {5 * time.Minute, true, true, true},
		domain.FeedKindAWSStacks: {5 * time.Minute, true, true, true},
		domain.FeedKindAWSAlarms: {5 * time.Minute, true, true, true},
		domain.FeedKindAWSLogs:   {5 * time.Minute, false, true, true},
		domain.FeedKindAWSTrail:  {15 * time.Minute, false, false, false},
		domain.FeedKindMeet:      {15 * time.Minute, true, true, false},
	}
	if len(domain.FeedKinds()) != len(want) {
		t.Fatalf("FeedKinds() = %v", domain.FeedKinds())
	}
	for _, k := range domain.FeedKinds() {
		w, ok := want[k]
		if !ok {
			t.Fatalf("unexpected kind %q", k)
		}
		d := feedsources.KindDefaults(k)
		if d.Interval != w.interval || d.Enabled != w.enabled || d.Condense != w.condense || d.Push != w.push {
			t.Errorf("KindDefaults(%s) = %+v, want %+v", k, d, w)
		}
		s := feedsources.Subscription{Kind: k}
		if s.IntervalOrDefault() != w.interval || s.CondenseOn() != w.condense || s.PushOn() != w.push {
			t.Errorf("%s: unset fields do not follow the kind defaults", k)
		}
	}
}

func TestStoreSubscriptionAccessors(t *testing.T) {
	s := jiraSub("work")
	s.Interval = "12m"
	s.Condense = boolp(false)
	s.Push = boolp(false)
	if s.IntervalOrDefault() != 12*time.Minute || s.CondenseOn() || s.PushOn() {
		t.Fatalf("set fields ignored: interval %v condense %v push %v", s.IntervalOrDefault(), s.CondenseOn(), s.PushOn())
	}
	def := 30 * 24 * time.Hour
	for v, want := range map[string]time.Duration{
		"":     def,
		"90d":  90 * 24 * time.Hour,
		"48h":  48 * time.Hour,
		"1h":   24 * time.Hour,       // clamped up to 1d
		"400d": 180 * 24 * time.Hour, // clamped down to 180d
	} {
		s.Retention = v
		if got := s.RetentionOr(def); got != want {
			t.Errorf("RetentionOr(%q) = %v, want %v", v, got, want)
		}
	}
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	if s.Paused(now) {
		t.Fatal("zero PausedUntil is paused")
	}
	s.PausedUntil = now.Add(time.Hour)
	if !s.Paused(now) {
		t.Fatal("PausedUntil in the future is not paused")
	}
	if s.Paused(now.Add(2 * time.Hour)) {
		t.Fatal("PausedUntil in the past is still paused")
	}
}

func TestStoreValidate(t *testing.T) {
	ok := func(s feedsources.Subscription) feedsources.Subscription { return s }
	aws := func(kind domain.FeedSource, enabled bool, sc feedsources.Scope) feedsources.Subscription {
		return feedsources.Subscription{ID: string(kind) + "/prod", Kind: kind, Name: "prod", Account: "prod", Enabled: enabled, Scope: sc}
	}
	eu := []string{"eu-west-1"}
	valid := map[string]feedsources.Subscription{
		"aiman":            {ID: "aiman/local", Kind: domain.FeedKindAiman, Name: "local", Account: "local", Enabled: true, Scope: feedsources.Scope{Groups: []string{"wtb"}}},
		"slack":            {ID: "slack/main", Kind: domain.FeedKindSlack, Name: "main", Account: "main", Scope: feedsources.Scope{Exclude: []string{"C9"}, DMs: boolp(false)}},
		"github empty":     {ID: "github/notifications", Kind: domain.FeedKindGitHub, Name: "notifications", Account: "github.com"},
		"jira projects":    ok(jiraSub("work")),
		"jira jql":         {ID: "jira/q", Kind: domain.FeedKindJira, Name: "q", Account: "default", Scope: feedsources.Scope{JQL: "assignee = currentUser()"}},
		"stacks":           aws(domain.FeedKindAWSStacks, true, feedsources.Scope{Regions: eu}),
		"logs off":         aws(domain.FeedKindAWSLogs, false, feedsources.Scope{Regions: eu}),
		"logs on":          aws(domain.FeedKindAWSLogs, true, feedsources.Scope{Regions: eu, LogGroups: []feedsources.LogGroupMap{{Name: "/aws/lambda/api"}}}),
		"trail off":        aws(domain.FeedKindAWSTrail, false, feedsources.Scope{Regions: eu}),
		"trail on":         aws(domain.FeedKindAWSTrail, true, feedsources.Scope{Regions: eu, Trail: feedsources.TrailScope{Sources: []string{"iam.amazonaws.com"}}}),
		"meet folder":      {ID: "meet/google", Kind: domain.FeedKindMeet, Name: "google", Account: "google", Scope: feedsources.Scope{Folder: "1AbC"}},
		"interval bounds":  {ID: "github/a", Kind: domain.FeedKindGitHub, Name: "a", Account: "github.com", Interval: "60m"},
		"retention days":   {ID: "github/b.c-d_e", Kind: domain.FeedKindGitHub, Name: "b.c-d_e", Account: "github.com", Retention: "180d"},
		"retention go dur": {ID: "github/c", Kind: domain.FeedKindGitHub, Name: "c", Account: "github.com", Retention: "72h"},
	}
	for name, s := range valid {
		if err := s.Validate(); err != nil {
			t.Errorf("%s: Validate = %v, want nil", name, err)
		}
	}

	gh := func(mod func(*feedsources.Subscription)) feedsources.Subscription {
		s := feedsources.Subscription{ID: "github/n", Kind: domain.FeedKindGitHub, Name: "n", Account: "github.com"}
		mod(&s)
		return s
	}
	invalid := map[string]feedsources.Subscription{
		"id not kind/name":   gh(func(s *feedsources.Subscription) { s.ID = "github/other" }),
		"unknown kind":       {ID: "fax/n", Kind: "fax", Name: "n", Account: "x"},
		"upper case name":    gh(func(s *feedsources.Subscription) { s.ID, s.Name = "github/N", "N" }),
		"name too long":      gh(func(s *feedsources.Subscription) { n := strings.Repeat("a", 41); s.ID, s.Name = "github/"+n, n }),
		"name leading dash":  gh(func(s *feedsources.Subscription) { s.ID, s.Name = "github/-n", "-n" }),
		"interval too short": gh(func(s *feedsources.Subscription) { s.Interval = "30s" }),
		"interval too long":  gh(func(s *feedsources.Subscription) { s.Interval = "61m" }),
		"interval garbage":   gh(func(s *feedsources.Subscription) { s.Interval = "soon" }),
		"retention garbage":  gh(func(s *feedsources.Subscription) { s.Retention = "forever" }),
		"foreign scope":      gh(func(s *feedsources.Subscription) { s.Scope.Regions = eu }),
		"foreign jql":        gh(func(s *feedsources.Subscription) { s.Scope.JQL = "x" }),
		"jira no scope":      {ID: "jira/n", Kind: domain.FeedKindJira, Name: "n", Account: "default"},
		"jira both":          {ID: "jira/n", Kind: domain.FeedKindJira, Name: "n", Account: "default", Scope: feedsources.Scope{Projects: []string{"P"}, JQL: "x"}},
		"stacks no regions":  aws(domain.FeedKindAWSStacks, true, feedsources.Scope{}),
		"alarms no regions":  aws(domain.FeedKindAWSAlarms, false, feedsources.Scope{}),
		"logs on no groups":  aws(domain.FeedKindAWSLogs, true, feedsources.Scope{Regions: eu}),
		"trail on no source": aws(domain.FeedKindAWSTrail, true, feedsources.Scope{Regions: eu}),
		"stacks with alarms": aws(domain.FeedKindAWSStacks, true, feedsources.Scope{Regions: eu, Alarms: []feedsources.AlarmMap{{Prefix: "x"}}}),
		"slack with repos":   {ID: "slack/main", Kind: domain.FeedKindSlack, Name: "main", Account: "main", Scope: feedsources.Scope{Repos: []string{"o/r"}}},
		"aiman with folder":  {ID: "aiman/local", Kind: domain.FeedKindAiman, Name: "local", Account: "local", Scope: feedsources.Scope{Folder: "x"}},
	}
	for name, s := range invalid {
		if err := s.Validate(); err == nil {
			t.Errorf("%s: Validate accepted %+v", name, s)
		}
	}
}

func TestStoreLoadAccounts(t *testing.T) {
	home, _ := storeHome(t)
	a, err := feedsources.LoadAccounts(home)
	if err != nil || len(a.Jira) != 0 {
		t.Fatalf("missing accounts file = %+v, %v; want the zero value", a, err)
	}
	raw := "jira:\n  - name: client\n    url: https://client.atlassian.net\n    email: me@x.com\n    token: tok-1\n"
	if err := os.WriteFile(feedsources.AccountsPath(home), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err = feedsources.LoadAccounts(home)
	if err != nil {
		t.Fatal(err)
	}
	want := feedsources.JiraAccount{Name: "client", URL: "https://client.atlassian.net", Email: "me@x.com", Token: "tok-1"}
	if len(a.Jira) != 1 || a.Jira[0] != want {
		t.Fatalf("accounts = %+v, want %+v", a.Jira, want)
	}
}

func subByID(f feedsources.File, id string) (feedsources.Subscription, bool) {
	for _, s := range f.Subscriptions {
		if s.ID == id {
			return s, true
		}
	}
	return feedsources.Subscription{}, false
}

func TestStoreImportLegacy(t *testing.T) {
	off := false
	cfg := config.FeedConfig{
		Sessions: config.FeedSessionsConfig{Groups: []string{"wtb", "realfi"}},
		GitHub:   config.FeedGitHubConfig{Enabled: &off, Repos: []string{"realfi-co/realfi"}},
		Slack:    config.FeedSlackConfig{Exclude: []string{"C9"}, Bots: []string{"B1"}},
	}

	t.Run("with a Slack login", func(t *testing.T) {
		_, st := storeHome(t)
		if err := feedsources.ImportLegacy(st, cfg, true); err != nil {
			t.Fatal(err)
		}
		f, err := st.Load()
		if err != nil {
			t.Fatal(err)
		}
		if !f.Imported || len(f.Subscriptions) != 3 {
			t.Fatalf("after import: %+v", f)
		}
		a, ok := subByID(f, "aiman/local")
		if !ok || a.Kind != domain.FeedKindAiman || a.Account != "local" || !a.Enabled || !slices.Equal(a.Scope.Groups, []string{"wtb", "realfi"}) {
			t.Fatalf("aiman/local = %+v", a)
		}
		g, ok := subByID(f, "github/notifications")
		if !ok || g.Kind != domain.FeedKindGitHub || g.Account != "github.com" || g.Enabled || !slices.Equal(g.Scope.Repos, []string{"realfi-co/realfi"}) {
			t.Fatalf("github/notifications = %+v", g)
		}
		s, ok := subByID(f, "slack/main")
		if !ok || s.Kind != domain.FeedKindSlack || s.Account != "main" || !s.Enabled ||
			!slices.Equal(s.Scope.Exclude, []string{"C9"}) || !slices.Equal(s.Scope.Bots, []string{"B1"}) {
			t.Fatalf("slack/main = %+v", s)
		}

		// A second run changes nothing, even after the operator removed a subscription.
		if err := st.Update(func(f *feedsources.File) error {
			f.Subscriptions = slices.DeleteFunc(f.Subscriptions, func(s feedsources.Subscription) bool { return s.ID == "github/notifications" })
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := feedsources.ImportLegacy(st, cfg, true); err != nil {
			t.Fatal(err)
		}
		f, err = st.Load()
		if err != nil {
			t.Fatal(err)
		}
		if _, back := subByID(f, "github/notifications"); back || len(f.Subscriptions) != 2 {
			t.Fatalf("second import re-added subscriptions: %+v", f.Subscriptions)
		}
	})

	t.Run("without a Slack login", func(t *testing.T) {
		_, st := storeHome(t)
		if err := feedsources.ImportLegacy(st, config.FeedConfig{}, false); err != nil {
			t.Fatal(err)
		}
		f, err := st.Load()
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := subByID(f, "slack/main"); ok {
			t.Fatal("slack/main imported without a Slack login")
		}
		a, ok := subByID(f, "aiman/local")
		g, ok2 := subByID(f, "github/notifications")
		if !ok || !ok2 || !a.Enabled || !g.Enabled || !f.Imported {
			t.Fatalf("unset feed.* switches must import as enabled: %+v", f)
		}
	})
}
