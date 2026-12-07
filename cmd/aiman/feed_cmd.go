package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/bouwerp/aiman/internal/domain"
)

const feedUsage = `Usage: aiman feed status [--json]
       aiman feed batches [--limit N] [--before ID] [--json]
       aiman feed events [--batch N] [--digest] [--limit N] [--json]
`

// feedBoolFlags take no value.
var feedBoolFlags = map[string]bool{"json": true, "digest": true}

// parseFeedFlags splits args into flags and positionals; a value flag takes
// the next argument whatever it starts with.
func parseFeedFlags(args []string) (map[string]string, []string, error) {
	flags := map[string]string{}
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			rest = append(rest, a)
			continue
		}
		key := strings.TrimPrefix(a, "--")
		if feedBoolFlags[key] {
			flags[key] = "1"
			continue
		}
		switch key {
		case "limit", "batch", "before":
		default:
			return nil, nil, fmt.Errorf("unknown flag %s", a)
		}
		if i+1 >= len(args) {
			return nil, nil, fmt.Errorf("%s needs a value", a)
		}
		flags[key] = args[i+1]
		i++
	}
	return flags, rest, nil
}

func feedUsageErr(msg string) error {
	if msg != "" {
		fmt.Fprintln(os.Stderr, "aiman feed:", msg)
	}
	fmt.Fprint(os.Stderr, feedUsage)
	return errUsage
}

// runFeed is `aiman feed`: reads through serve's feed.* RPCs.
func runFeed(args []string, out io.Writer) error {
	if len(args) == 0 {
		return feedUsageErr("")
	}
	sub := args[0]
	flags, rest, err := parseFeedFlags(args[1:])
	if err != nil {
		return feedUsageErr(err.Error())
	}
	intFlag := func(k string) (int, bool, error) {
		v, ok := flags[k]
		if !ok {
			return 0, false, nil
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return 0, true, fmt.Errorf("--%s must be a positive number", k)
		}
		return n, true, nil
	}
	params := map[string]any{}
	var method string
	switch sub {
	case "status":
		if len(rest) != 0 {
			return feedUsageErr("")
		}
		method = "feed." + sub
	case "batches":
		if len(rest) != 0 {
			return feedUsageErr("")
		}
		method = "feed.batches"
		for _, name := range []string{"limit", "before"} {
			n, ok, err := intFlag(name)
			if err != nil {
				return feedUsageErr(err.Error())
			}
			if ok {
				params[name] = n
			}
		}
	case "events":
		if len(rest) != 0 {
			return feedUsageErr("")
		}
		method = "feed.events"
		n, ok, err := intFlag("batch")
		if err != nil {
			return feedUsageErr(err.Error())
		}
		if ok {
			params["batch"] = n
		}
		if flags["digest"] == "1" {
			params["digest"] = true
		}
		if !ok && flags["digest"] != "1" {
			return feedUsageErr("events needs --batch or --digest")
		}
		if l, ok, err := intFlag("limit"); err != nil {
			return feedUsageErr(err.Error())
		} else if ok {
			params["limit"] = l
		}
	default:
		return feedUsageErr("unknown subcommand " + sub)
	}
	sock, err := socketPath()
	if err != nil {
		writeCLIError("server_not_running", err.Error())
		return err
	}
	res, err := callOverview(sock, method, params)
	if err != nil {
		return err
	}
	if flags["json"] == "1" {
		return writeJSON(res)
	}
	return printFeed(out, sub, res)
}

func printFeed(out io.Writer, sub string, res any) error {
	switch sub {
	case "batches":
		var r struct {
			Batches    []domain.FeedBatch `json:"batches"`
			NextBefore int64              `json:"next_before"`
		}
		if err := decodeInto(res, &r); err != nil {
			return err
		}
		for _, b := range r.Batches {
			fmt.Fprintf(out, "%d  %s  %d attempts  %s  %d events  %s\n", b.ID, b.State, b.Attempts,
				b.StartedAt.Local().Format("2006-01-02 15:04"), len(b.EventIDs), firstFeedLine(b.Summary))
		}
		if len(r.Batches) == 0 {
			fmt.Fprintln(out, "no batches")
		}
		if r.NextBefore > 0 {
			fmt.Fprintf(out, "more: --before %d\n", r.NextBefore)
		}
	case "events":
		var r struct {
			Events []domain.FeedEvent `json:"events"`
		}
		if err := decodeInto(res, &r); err != nil {
			return err
		}
		for _, e := range r.Events {
			fmt.Fprintf(out, "%d  %s  %s\n", e.ID, e.Source, e.Title)
		}
		if len(r.Events) == 0 {
			fmt.Fprintln(out, "no events")
		}
	default:
		return writeJSON(res)
	}
	return nil
}

// firstFeedLine is the first line of s.
func firstFeedLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
