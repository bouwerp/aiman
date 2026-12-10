package main

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// feedSourceCall is `aiman feed source <op> …`.
func feedSourceCall(args []string) (feedCall, feedFlags, error) {
	if len(args) == 0 {
		return feedCall{}, nil, fmt.Errorf("source needs an op")
	}
	op := args[0]
	flags, rest, err := parseFeedFlags(args[1:])
	if err != nil {
		return feedCall{}, nil, err
	}
	if op == "add" {
		c, err := feedSourceAddCall(flags, rest)
		return c, flags, err
	}
	if len(rest) != 1 {
		return feedCall{}, flags, fmt.Errorf("source %s needs one subscription id", op)
	}
	id := rest[0]
	c, err := feedSourceOpCall(op, id, flags)
	return c, flags, err
}

func feedSourceOpCall(op, id string, flags feedFlags) (feedCall, error) {
	params := map[string]any{"id": id}
	set := feedCall{method: "feed.source_set", params: params, print: printFeedSource}
	req := func(method string) feedCall {
		return feedCall{method: method, params: params, print: printFeedRequest}
	}
	switch op {
	case "on", "off":
		params["enabled"] = op == "on"
		return set, nil
	case "pause":
		until, err := feedPauseUntil(flags)
		params["paused_until"] = until
		return set, err
	case "resume":
		params["paused_until"] = time.Time{}.Format(time.RFC3339)
		return set, nil
	case "set":
		return set, feedSetParams(flags, params)
	case "remove":
		return feedCall{method: "feed.source_remove", params: params, print: printFeedSourcesChanged, confirm: id}, nil
	case "test":
		if flags.has("wait") {
			params["wait"] = true
		}
		return req("feed.source_test"), nil
	case "backfill":
		n, ok, err := flags.posInt("days")
		if err != nil || !ok {
			return feedCall{}, fmt.Errorf("backfill needs --days N (1..30)")
		}
		params["days"] = n
		return req("feed.source_backfill"), nil
	case "purge":
		before, err := feedTimeFlag(flags, "before")
		if before != "" {
			params["before"] = before
		}
		c := req("feed.source_purge")
		c.confirm = id
		return c, err
	case "dryrun":
		n, ok, err := flags.posInt("hours")
		if err != nil {
			return feedCall{}, err
		}
		if ok {
			params["hours"] = n
		}
		if flags.has("wait") {
			params["wait"] = true
		}
		return req("feed.source_dryrun"), nil
	default:
		return feedCall{}, fmt.Errorf("unknown source op %s", op)
	}
}

// feedPauseUntil is --until, else now plus --for (default 1h).
func feedPauseUntil(flags feedFlags) (string, error) {
	if flags.has("until") {
		return feedTimeFlag(flags, "until")
	}
	d := time.Hour
	if flags.has("for") {
		v, err := time.ParseDuration(flags.one("for"))
		if err != nil || v <= 0 {
			return "", fmt.Errorf("--for must be a Go duration such as 1h")
		}
		d = v
	}
	return time.Now().Add(d).UTC().Truncate(time.Second).Format(time.RFC3339), nil
}

func feedOnOff(flags feedFlags, k string, params map[string]any) error {
	if !flags.has(k) {
		return nil
	}
	switch flags.one(k) {
	case "on":
		params[k] = true
	case "off":
		params[k] = false
	default:
		return fmt.Errorf("--%s takes on or off", k)
	}
	return nil
}

func feedSetParams(flags feedFlags, params map[string]any) error {
	for _, k := range []string{"interval", "retention"} {
		if flags.has(k) {
			params[k] = flags.one(k)
		}
	}
	for _, k := range []string{"condense", "push"} {
		if err := feedOnOff(flags, k, params); err != nil {
			return err
		}
	}
	scope, err := feedScopeFlags(flags)
	if err != nil {
		return err
	}
	if len(scope) > 0 {
		params["scope"] = scope
	}
	if len(params) == 1 {
		return fmt.Errorf("set needs a field to change")
	}
	return nil
}

func feedSourceAddCall(flags feedFlags, rest []string) (feedCall, error) {
	if len(rest) != 2 {
		return feedCall{}, fmt.Errorf("source add needs <kind|aws> <name>")
	}
	if !flags.has("account") {
		return feedCall{}, fmt.Errorf("source add needs --account")
	}
	params := map[string]any{"kind": rest[0], "name": rest[1], "account": flags.one("account")}
	scope, err := feedScopeFlags(flags)
	if err != nil {
		return feedCall{}, err
	}
	if len(scope) > 0 {
		params["scope"] = scope
	}
	return feedCall{method: "feed.source_add", params: params, print: printFeedSourcesChanged}, nil
}

// feedScopeFlags turns the scope flags into the scope param.
func feedScopeFlags(flags feedFlags) (map[string]any, error) {
	scope := map[string]any{}
	for flag, key := range map[string]string{"regions": "regions", "projects": "projects", "repos": "repos", "groups": "groups"} {
		if v := flags.list(flag); len(v) > 0 {
			scope[key] = v
		}
	}
	for _, k := range []string{"jql", "folder"} {
		if v := flags.one(k); v != "" {
			scope[k] = v
		}
	}
	maps := []struct{ flag, key, left string }{{"stacks", "stacks", "glob"}, {"alarms", "alarms", "prefix"}, {"log-groups", "log_groups", "name"}}
	for _, m := range maps {
		var items []map[string]string
		for _, pair := range flags.list(m.flag) {
			left, repo, _ := strings.Cut(pair, "=")
			if left == "" {
				return nil, fmt.Errorf("--%s takes %s=repo pairs", m.flag, m.left)
			}
			items = append(items, map[string]string{m.left: left, "repo": repo})
		}
		if len(items) > 0 {
			scope[m.key] = items
		}
	}
	trail := map[string]any{}
	if v := flags.list("trail-sources"); len(v) > 0 {
		trail["sources"] = v
	}
	if v := flags.list("trail-names"); len(v) > 0 {
		trail["names"] = v
	}
	if len(trail) > 0 {
		scope["trail"] = trail
	}
	return scope, nil
}

func printFeedSourcesChanged(out io.Writer, res any) error {
	var r struct {
		IDs      []string `json:"ids"`
		Requests []string `json:"requests"`
	}
	if err := decodeInto(res, &r); err != nil {
		return err
	}
	fmt.Fprintf(out, "changed: %s\n", strings.Join(r.IDs, ", "))
	if len(r.Requests) > 0 {
		fmt.Fprintf(out, "requests queued: %s\n", strings.Join(r.Requests, ", "))
	}
	return nil
}

// feedSourceRow is one feed.sources subscription as the CLI prints it.
type feedSourceRow struct {
	ID          string     `json:"id"`
	Account     string     `json:"account"`
	Enabled     bool       `json:"enabled"`
	PausedUntil *time.Time `json:"paused_until"`
	Interval    string     `json:"interval"`
	Retention   string     `json:"retention"`
	Condense    bool       `json:"condense"`
	Push        bool       `json:"push"`
	State       string     `json:"state"`
	Detail      string     `json:"detail"`
	Events7d    int        `json:"events_7d"`
	Health      struct {
		Error string `json:"error"`
	} `json:"health"`
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func printFeedSourceRow(out io.Writer, s feedSourceRow) {
	state := s.State
	if s.Detail != "" {
		state += " (" + oneLine(s.Detail) + ")"
	}
	retention := s.Retention
	if retention == "" {
		retention = "default"
	}
	fmt.Fprintf(out, "%-28s %-14s %-6s every %-5s keep %-8s condense %-3s push %-3s %4d/7d  %s\n", s.ID, s.Account,
		onOff(s.Enabled), s.Interval, retention, onOff(s.Condense), onOff(s.Push), s.Events7d, state)
	if s.PausedUntil != nil {
		fmt.Fprintf(out, "%28s paused until %s\n", "", s.PausedUntil.Local().Format("2006-01-02 15:04"))
	}
	if s.Health.Error != "" {
		fmt.Fprintf(out, "%28s last error: %s\n", "", oneLine(s.Health.Error))
	}
}

func printFeedSources(out io.Writer, res any) error {
	var r struct {
		Subscriptions []feedSourceRow `json:"subscriptions"`
		Accounts      []struct {
			Kind       string `json:"kind"`
			Name       string `json:"name"`
			Subscribed bool   `json:"subscribed"`
			Detail     string `json:"detail"`
		} `json:"accounts"`
	}
	if err := decodeInto(res, &r); err != nil {
		return err
	}
	if len(r.Subscriptions) == 0 {
		fmt.Fprintln(out, "no subscriptions")
	}
	for _, s := range r.Subscriptions {
		printFeedSourceRow(out, s)
	}
	if len(r.Accounts) > 0 {
		fmt.Fprintln(out, "\naccounts:")
	}
	for _, a := range r.Accounts {
		mark := "  "
		if a.Subscribed {
			mark = "✓ "
		}
		fmt.Fprintf(out, "%s%s/%s  %s\n", mark, a.Kind, a.Name, a.Detail)
	}
	return nil
}

func printFeedSource(out io.Writer, res any) error {
	var r struct {
		Subscription feedSourceRow `json:"subscription"`
	}
	if err := decodeInto(res, &r); err != nil {
		return err
	}
	printFeedSourceRow(out, r.Subscription)
	return nil
}

func printFeedRequest(out io.Writer, res any) error {
	var r struct {
		Request struct {
			ID     string `json:"id"`
			Sub    string `json:"sub"`
			Op     string `json:"op"`
			State  string `json:"state"`
			Result any    `json:"result"`
			Error  string `json:"error"`
		} `json:"request"`
	}
	if err := decodeInto(res, &r); err != nil {
		return err
	}
	q := r.Request
	fmt.Fprintf(out, "request %s  %s %s  %s\n", q.ID, q.Op, q.Sub, q.State)
	if q.Error != "" {
		fmt.Fprintf(out, "error: %s\n", oneLine(q.Error))
	}
	if q.Result != nil {
		return writeJSON(q.Result)
	}
	return nil
}
