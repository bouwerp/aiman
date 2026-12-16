package main

import (
	"fmt"
	"io"
)

// feedStatsCall is `aiman feed stats [--days N]`.
func feedStatsCall(flags feedFlags, rest []string) (feedCall, error) {
	c := feedCall{method: "feed.stats", params: map[string]any{}, print: printFeedStats}
	if err := feedNoArgs(rest); err != nil {
		return c, err
	}
	if n, ok, err := flags.posInt("days"); err != nil {
		return c, err
	} else if ok {
		c.params["days"] = n
	}
	return c, nil
}

type feedStatsRow struct {
	CostUSD      float64  `json:"cost_usd"`
	Batches      int      `json:"batches"`
	CostUnpriced int      `json:"cost_unpriced_batches"`
	Pushes       int      `json:"pushes"`
	Opened       int      `json:"opened"`
	Referenced   int      `json:"referenced"`
	Ignored      int      `json:"ignored"`
	Pending      int      `json:"pending"`
	Excluded     int      `json:"excluded"`
	ActedRate    *float64 `json:"acted_rate"`
	Quiet        []string `json:"quiet"`
}

func (r feedStatsRow) cost() string {
	if r.CostUSD == 0 && r.CostUnpriced > 0 {
		return "-"
	}
	return fmt.Sprintf("$%.2f", r.CostUSD)
}

func (r feedStatsRow) acted() string {
	rated := r.Opened + r.Referenced + r.Ignored
	if rated == 0 {
		return "-"
	}
	return fmt.Sprintf("%d/%d", r.Opened, rated)
}

func printFeedStats(out io.Writer, res any) error {
	var r struct {
		Days  int `json:"days"`
		Total struct {
			feedStatsRow
			IntelReads   int      `json:"intel_reads"`
			CostPerActed *float64 `json:"cost_per_acted"`
		} `json:"total"`
		Subs []struct {
			ID string `json:"id"`
			feedStatsRow
		} `json:"subs"`
	}
	if err := decodeInto(res, &r); err != nil {
		return err
	}
	t := r.Total
	fmt.Fprintf(out, "last %dd: cost %s · %s acted · %d intel reads", r.Days, t.cost(), t.acted(), t.IntelReads)
	if t.CostPerActed != nil {
		fmt.Fprintf(out, " · $%.2f per acted", *t.CostPerActed)
	}
	fmt.Fprintf(out, "\npushes %d (opened %d, referenced %d, ignored %d, pending %d, excluded %d)\n",
		t.Pushes, t.Opened, t.Referenced, t.Ignored, t.Pending, t.Excluded)
	for _, s := range r.Subs {
		line := fmt.Sprintf("  %-28s %8s  acted %-6s pushes %d", s.ID, s.cost(), s.acted(), s.Pushes)
		if len(s.Quiet) > 0 {
			line += fmt.Sprintf("  quiet: %v", s.Quiet)
		}
		fmt.Fprintln(out, line)
	}
	return nil
}
