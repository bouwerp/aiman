package feed

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/redact"
)

// InsightStore is feed.db's insights table as serve uses it.
type InsightStore interface {
	// Put stores in as the topic's next version.
	Put(ctx context.Context, in domain.FeedInsight) (domain.FeedInsight, error)
	// Current is the newest version of each named topic that has one.
	Current(ctx context.Context, topics []string) ([]domain.FeedInsight, error)
}

// Limits on what one batch writes.
const (
	maxInsightBytes  = 1200
	maxInsightEvents = 50
	maxBatchTopics   = 20
)

// batchTopics are the normalised topics the events name, in first-seen order.
func batchTopics(events []domain.FeedEvent) []string {
	var out []string
	for _, e := range events {
		for _, en := range e.Entities {
			n, ok := domain.NormalizeFeedEntity(en)
			if ok && !slices.Contains(out, n.Topic()) {
				out = append(out, n.Topic())
			}
		}
	}
	return out
}

// condensed is one reply's writes after the checks.
type condensed struct {
	insights []domain.FeedInsight
	dropped  []string // one line per dropped update
}

// condenseReply checks the reply against the batch (raw, before digest
// folding) and returns the insights to store. now dates the daily topics.
func condenseReply(r Reply, b domain.FeedBatch, raw []domain.FeedEvent, groups []string, now time.Time) condensed {
	ids := map[int64]bool{}
	for _, e := range raw {
		if e.ID > 0 {
			ids[e.ID] = true
		}
	}
	named := batchTopics(raw)
	var c condensed
	var order []string
	byTopic := map[string]domain.FeedInsight{}
	keep := func(in domain.FeedInsight) {
		if _, ok := byTopic[in.Topic]; !ok {
			order = append(order, in.Topic)
		}
		byTopic[in.Topic] = in
	}
	for _, u := range r.Topics {
		ent, err := domain.ParseFeedTopic(strings.TrimSpace(u.Topic))
		if err != nil {
			c.dropped = append(c.dropped, "topic "+quoteCut(u.Topic)+": not a topic")
			continue
		}
		topic := ent.Topic()
		if !slices.Contains(named, topic) {
			c.dropped = append(c.dropped, "topic "+quoteCut(topic)+": no batch event names it")
			continue
		}
		text, evs, why := checkUpdate(u.Text, u.Events, ids)
		if why != "" {
			c.dropped = append(c.dropped, "topic "+quoteCut(topic)+": "+why)
			continue
		}
		group := u.Group
		if !slices.Contains(groups, group) {
			group = ""
		}
		keep(domain.FeedInsight{Topic: topic, Kind: domain.FeedInsightTopic, Group: group, Text: text, EventIDs: evs, At: now, BatchID: b.ID})
	}
	if len(order) > maxBatchTopics {
		for _, t := range order[maxBatchTopics:] {
			c.dropped = append(c.dropped, "topic "+quoteCut(t)+": over 20 topics in one batch")
		}
		order = order[:maxBatchTopics]
	}
	for _, t := range order {
		c.insights = append(c.insights, byTopic[t])
	}
	var dorder []string
	daily := map[string]domain.FeedInsight{}
	for _, u := range r.Daily {
		group := strings.TrimSpace(u.Group)
		if group != "" && !slices.Contains(groups, group) {
			c.dropped = append(c.dropped, "daily "+quoteCut(group)+": not a known group")
			continue
		}
		text, evs, why := checkUpdate(u.Text, u.Events, ids)
		if why != "" {
			c.dropped = append(c.dropped, "daily "+quoteCut(group)+": "+why)
			continue
		}
		topic := domain.DailyTopic(group, now)
		if _, ok := daily[topic]; !ok {
			dorder = append(dorder, topic)
		}
		daily[topic] = domain.FeedInsight{Topic: topic, Kind: domain.FeedInsightDaily, Group: group, Text: text, EventIDs: evs, At: now, BatchID: b.ID}
	}
	for _, t := range dorder {
		c.insights = append(c.insights, daily[t])
	}
	return c
}

// checkUpdate redacts and cuts text and keeps the batch's event ids (at most
// 50, duplicates removed); why is non-empty when the update must be dropped.
func checkUpdate(text string, events []int64, ids map[int64]bool) (string, []int64, string) {
	lines, _ := redact.Lines(strings.Split(strings.TrimSpace(text), "\n"), nil)
	text = strings.TrimSpace(cutBytes(strings.Join(lines, "\n"), maxInsightBytes))
	if text == "" {
		return "", nil, "empty text"
	}
	var keep []int64
	for _, id := range events {
		if ids[id] && !slices.Contains(keep, id) && len(keep) < maxInsightEvents {
			keep = append(keep, id)
		}
	}
	if len(keep) == 0 {
		return "", nil, "no event id of this batch"
	}
	return text, keep, ""
}

// quoteCut is a short, one-line form of agent text for a log line.
func quoteCut(s string) string { return "\"" + cutBytes(oneLine(s), 80) + "\"" }

// currentInsights reads the newest version of each topic the batch names.
func (m *Manager) currentInsights(ctx context.Context, raw []domain.FeedEvent) ([]domain.FeedInsight, error) {
	if m.o.Insights == nil {
		return nil, nil
	}
	topics := batchTopics(raw)
	if len(topics) == 0 {
		return nil, nil
	}
	return m.o.Insights.Current(ctx, topics)
}

// storeInsights writes the reply's checked updates and returns how many were
// stored. A failed write is logged and the rest still go.
func (m *Manager) storeInsights(ctx context.Context, b domain.FeedBatch, r Reply, raw []domain.FeedEvent, groups []string) int {
	c := condenseReply(r, b, raw, groups, m.o.Now())
	for _, d := range c.dropped {
		m.o.Log("feed: batch %d: dropped %s", b.ID, d)
	}
	if m.o.Insights == nil {
		return 0
	}
	n := 0
	for _, in := range c.insights {
		if _, err := m.o.Insights.Put(ctx, in); err != nil {
			m.o.Log("feed: batch %d: store insight %s: %v", b.ID, in.Topic, err)
			continue
		}
		n++
	}
	return n
}
