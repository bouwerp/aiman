//go:build acceptance_p1

// Acceptance tests for intel-feed P1 (docs/specs/intel-feed.md §4). Do not edit: the piece's child must make them pass.

package feeddb_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feeddb"
)

var v2T0 = time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

type v2DB struct {
	path string
	w    *feeddb.Writer
	r    *feeddb.Reader
}

func v2Open(t *testing.T) v2DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "feed.db")
	w, err := feeddb.OpenWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	r, err := feeddb.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return v2DB{path: path, w: w, r: r}
}

func v2Event(sub, ext string, at time.Time, title, body string, ents ...domain.FeedEntity) domain.FeedEvent {
	kind, account, _ := strings.Cut(sub, "/")
	return domain.FeedEvent{
		Source: domain.FeedSource(kind), Sub: sub, Account: account, ExternalID: ext, At: at,
		Actor: "u1", Kind: "issue.updated", Title: title, Body: body, ThreadKey: "t:" + ext, Class: "direct",
		Entities: ents,
	}
}

func issue(k string) domain.FeedEntity {
	return domain.FeedEntity{Kind: domain.FeedEntityIssue, Value: k}
}
func repo(r string) domain.FeedEntity {
	return domain.FeedEntity{Kind: domain.FeedEntityRepo, Value: r}
}

func (d v2DB) put(t *testing.T, evs ...domain.FeedEvent) []domain.FeedEvent {
	t.Helper()
	stored, err := d.w.Append(context.Background(), evs, nil)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func hitIDs(hits []feeddb.SearchHit) []int64 {
	out := make([]int64, len(hits))
	for i, h := range hits {
		out[i] = h.Event.ID
	}
	return out
}

func (d v2DB) search(t *testing.T, q feeddb.SearchQuery) ([]feeddb.SearchHit, bool) {
	t.Helper()
	hits, more, err := d.r.Search(context.Background(), q)
	if err != nil {
		t.Fatalf("Search(%+v): %v", q, err)
	}
	return hits, more
}

func TestEntitiesStoredAndRead(t *testing.T) {
	d := v2Open(t)
	ctx := context.Background()
	stored := d.put(t,
		v2Event("jira/default", "e1", v2T0, "PROJ-12 created", "b", issue("PROJ-12"), repo("o/r"), issue("PROJ-12")),
		v2Event("jira/default", "e2", v2T0.Add(time.Minute), "PROJ-13 created", "b", issue("PROJ-13")),
		v2Event("aws_stacks/prod", "e3", v2T0.Add(2*time.Minute), "api UPDATE_FAILED", "b", repo("o/r")),
	)
	if len(stored) != 3 {
		t.Fatalf("stored %d", len(stored))
	}
	ev, err := d.r.Event(ctx, stored[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Sub != "jira/default" || ev.Account != "default" || ev.Source != "jira" {
		t.Fatalf("Event sub/account/source = %q %q %q", ev.Sub, ev.Account, ev.Source)
	}
	if len(ev.Entities) != 2 || !slices.Contains(ev.Entities, issue("PROJ-12")) || !slices.Contains(ev.Entities, repo("o/r")) {
		t.Fatalf("Event entities = %+v, want PROJ-12 and o/r once each", ev.Entities)
	}
	if _, err := d.r.Event(ctx, 9999); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("Event of an unknown id: %v, want sql.ErrNoRows", err)
	}

	after, err := d.r.After(ctx, 0, 10)
	if err != nil || len(after) != 3 || len(after[2].Entities) != 1 || after[2].Sub != "aws_stacks/prod" {
		t.Fatalf("After does not fill Sub and Entities: %+v %v", after, err)
	}
	byIDs, err := d.r.ByIDs(ctx, []int64{stored[1].ID})
	if err != nil || len(byIDs) != 1 || !slices.Equal(byIDs[0].Entities, []domain.FeedEntity{issue("PROJ-13")}) {
		t.Fatalf("ByIDs does not fill Entities: %+v %v", byIDs, err)
	}

	byRepo, err := d.r.ByEntity(ctx, repo("o/r"), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := []int64{byRepo[0].ID, byRepo[1].ID}; len(byRepo) != 2 || !slices.Equal(got, []int64{stored[2].ID, stored[0].ID}) {
		t.Fatalf("ByEntity(repo o/r) = %v, want newest first", byRepo)
	}
	older, err := d.r.ByEntity(ctx, repo("o/r"), stored[2].ID, 10)
	if err != nil || len(older) != 1 || older[0].ID != stored[0].ID {
		t.Fatalf("ByEntity before %d = %+v %v", stored[2].ID, older, err)
	}
	one, err := d.r.ByEntity(ctx, repo("o/r"), 0, 1)
	if err != nil || len(one) != 1 || one[0].ID != stored[2].ID {
		t.Fatalf("ByEntity limit 1 = %+v %v", one, err)
	}
}

func TestEntitiesAppendRefusesMissingSub(t *testing.T) {
	d := v2Open(t)
	good := v2Event("jira/default", "ok", v2T0, "t", "b")
	bad := v2Event("jira/default", "bad", v2T0, "t", "b")
	bad.Sub = ""
	key := feeddb.CursorKey{Source: "jira/default", Key: "updated"}
	if _, err := d.w.Append(context.Background(), []domain.FeedEvent{good, bad}, map[feeddb.CursorKey]string{key: "x"}); err == nil {
		t.Fatal("Append accepted an event without Sub")
	}
	all, err := d.r.After(context.Background(), 0, 10)
	if err != nil || len(all) != 0 {
		t.Fatalf("refused Append wrote events: %+v %v", all, err)
	}
	curs, err := d.w.Cursors(context.Background(), "jira/default")
	if err != nil || len(curs) != 0 {
		t.Fatalf("refused Append wrote cursors: %v %v", curs, err)
	}
}

func TestSearchTextRules(t *testing.T) {
	d := v2Open(t)
	a := v2Event("jira/default", "a", v2T0, "Deploy failed on api", "rollback started")
	b := v2Event("jira/default", "b", v2T0.Add(time.Minute), "Deploy finished", "all green")
	c := v2Event("github/notifications", "c", v2T0.Add(2*time.Minute), "review", `he said "ship it" and NEAR(x) -y`)
	c.ActorName = "Ana Lima"
	c.Enrichment = "deployment checklist"
	s := d.put(t, a, b, c)

	hits, _ := d.search(t, feeddb.SearchQuery{Text: "deploy failed"})
	if !slices.Equal(hitIDs(hits), []int64{s[0].ID}) {
		t.Fatalf("AND of terms: %v", hitIDs(hits))
	}
	hits, _ = d.search(t, feeddb.SearchQuery{Text: "deploy"})
	if !slices.Equal(hitIDs(hits), []int64{s[1].ID, s[0].ID}) {
		t.Fatalf("one term, newest first: %v", hitIDs(hits))
	}
	hits, _ = d.search(t, feeddb.SearchQuery{Text: "deploy*"})
	if !slices.Equal(hitIDs(hits), []int64{s[2].ID, s[1].ID, s[0].ID}) {
		t.Fatalf("prefix term (enrichment 'deployment' included): %v", hitIDs(hits))
	}
	hits, _ = d.search(t, feeddb.SearchQuery{Text: "  lima   "})
	if !slices.Equal(hitIDs(hits), []int64{s[2].ID}) {
		t.Fatalf("actor_name match: %v", hitIDs(hits))
	}
	// FTS syntax in the text is quoted, never parsed.
	for _, q := range []string{`"ship`, `NEAR(x)`, `-y`, `AND`, `ship" OR "deploy`} {
		if _, _, err := d.r.Search(context.Background(), feeddb.SearchQuery{Text: q}); err != nil {
			t.Errorf("Search(%q) failed: %v", q, err)
		}
	}
	hits, _ = d.search(t, feeddb.SearchQuery{Text: `"ship it"`})
	if !slices.Equal(hitIDs(hits), []int64{s[2].ID}) {
		t.Fatalf("a quoted term: %v", hitIDs(hits))
	}
	hits, _ = d.search(t, feeddb.SearchQuery{Text: "rollback"})
	if len(hits) != 1 || !strings.Contains(hits[0].Snippet, "[rollback]") || len(hits[0].Snippet) > 300 {
		t.Fatalf("snippet = %q, want the match in [ ] within 300 bytes", hits[0].Snippet)
	}
	if hits[0].Event.Sub != "jira/default" {
		t.Fatalf("hit event lacks Sub: %+v", hits[0].Event)
	}
	hits, _ = d.search(t, feeddb.SearchQuery{Text: "nothingmatches"})
	if len(hits) != 0 {
		t.Fatalf("no match returned %v", hitIDs(hits))
	}
}

func TestSearchFilters(t *testing.T) {
	d := v2Open(t)
	s := d.put(t,
		v2Event("jira/default", "1", v2T0, "one", "x", issue("PROJ-1")),
		v2Event("jira/client", "2", v2T0.Add(time.Hour), "two", "x", issue("PROJ-2")),
		v2Event("aws_stacks/prod", "3", v2T0.Add(2*time.Hour), "three", "x", repo("o/r")),
		v2Event("aws_alarms/prod", "4", v2T0.Add(3*time.Hour), "four", "x", repo("o/r")),
	)
	cases := []struct {
		name string
		q    feeddb.SearchQuery
		want []int64
	}{
		{"empty text lists all", feeddb.SearchQuery{}, []int64{s[3].ID, s[2].ID, s[1].ID, s[0].ID}},
		{"kinds", feeddb.SearchQuery{Kinds: []domain.FeedSource{"jira"}}, []int64{s[1].ID, s[0].ID}},
		{"subs", feeddb.SearchQuery{Subs: []string{"aws_stacks/prod", "jira/client"}}, []int64{s[2].ID, s[1].ID}},
		{"accounts", feeddb.SearchQuery{Accounts: []string{"prod"}}, []int64{s[3].ID, s[2].ID}},
		{"entity", feeddb.SearchQuery{Entity: &domain.FeedEntity{Kind: domain.FeedEntityRepo, Value: "o/r"}}, []int64{s[3].ID, s[2].ID}},
		{"since", feeddb.SearchQuery{Since: v2T0.Add(2 * time.Hour)}, []int64{s[3].ID, s[2].ID}},
		{"until", feeddb.SearchQuery{Until: v2T0.Add(30 * time.Minute)}, []int64{s[0].ID}},
		{"before id", feeddb.SearchQuery{BeforeID: s[2].ID}, []int64{s[1].ID, s[0].ID}},
		{"text and kind", feeddb.SearchQuery{Text: "x", Kinds: []domain.FeedSource{"aws_alarms"}}, []int64{s[3].ID}},
	}
	for _, c := range cases {
		hits, more := d.search(t, c.q)
		if !slices.Equal(hitIDs(hits), c.want) || more {
			t.Errorf("%s: %v more=%v, want %v", c.name, hitIDs(hits), more, c.want)
		}
	}
	hits, more := d.search(t, feeddb.SearchQuery{Limit: 2})
	if !slices.Equal(hitIDs(hits), []int64{s[3].ID, s[2].ID}) || !more {
		t.Fatalf("limit 2: %v more=%v", hitIDs(hits), more)
	}
	hits, more = d.search(t, feeddb.SearchQuery{Limit: 2, BeforeID: hits[1].Event.ID})
	if !slices.Equal(hitIDs(hits), []int64{s[1].ID, s[0].ID}) || more {
		t.Fatalf("second page: %v more=%v", hitIDs(hits), more)
	}
}

func TestSearchLimits(t *testing.T) {
	d := v2Open(t)
	var evs []domain.FeedEvent
	for i := range 210 {
		evs = append(evs, v2Event("jira/default", fmt.Sprint(i), v2T0.Add(time.Duration(i)*time.Second), "bulk", "x"))
	}
	d.put(t, evs...)
	hits, more := d.search(t, feeddb.SearchQuery{})
	if len(hits) != 50 || !more {
		t.Fatalf("default limit: %d more=%v, want 50 and more", len(hits), more)
	}
	hits, more = d.search(t, feeddb.SearchQuery{Text: "bulk", Limit: 1000})
	if len(hits) != 200 || !more {
		t.Fatalf("limit over the max: %d more=%v, want 200 and more", len(hits), more)
	}
}

func TestDocumentsSearchAndPages(t *testing.T) {
	d := v2Open(t)
	ctx := context.Background()
	text := "Ana: the rollout of PROJ-12 is blocked\nBo: ünïcödé wörds here\n"
	ev := v2Event("meet/google", "conferenceRecords/abc", v2T0, "Standup transcript, 15 min", "Ana: the rollout")
	ev.Doc = &domain.FeedDocument{Mime: "text/plain", Text: text, Truncated: true}
	plain := v2Event("meet/google", "conferenceRecords/def", v2T0.Add(time.Minute), "Retro transcript, 5 min", "nothing")
	s := d.put(t, ev, plain)

	hits, _ := d.search(t, feeddb.SearchQuery{Text: "blocked"})
	if !slices.Equal(hitIDs(hits), []int64{s[0].ID}) {
		t.Fatalf("a document-only word: %v", hitIDs(hits))
	}
	if hits[0].Event.Doc != nil {
		t.Fatal("readers must never fill Doc")
	}

	doc, err := d.r.Document(ctx, s[0].ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if doc.EventID != s[0].ID || doc.Mime != "text/plain" || doc.Bytes != len(text) || !doc.Truncated || doc.Offset != 0 || doc.Text != text || !doc.EOF {
		t.Fatalf("whole document = %+v", doc)
	}

	// Pages cut on rune boundaries and concatenate to the text.
	var got strings.Builder
	off := 0
	for range 100 {
		p, err := d.r.Document(ctx, s[0].ID, off, 7)
		if err != nil {
			t.Fatal(err)
		}
		if p.Offset != off || len(p.Text) > 7 || !utf8.ValidString(p.Text) {
			t.Fatalf("page at %d = %+v", off, p)
		}
		got.WriteString(p.Text)
		off += len(p.Text)
		if p.EOF {
			break
		}
		if len(p.Text) == 0 {
			t.Fatalf("empty page before EOF at %d", off)
		}
	}
	if got.String() != text {
		t.Fatalf("pages concatenate to %q", got.String())
	}

	if _, err := d.r.Document(ctx, s[1].ID, 0, 0); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("event without a document: %v, want sql.ErrNoRows", err)
	}
}

func TestDocumentsLimitDefaultAndMax(t *testing.T) {
	d := v2Open(t)
	big := strings.Repeat("abcdefgh", 100<<10/8) // 100 KiB
	ev := v2Event("meet/google", "r1", v2T0, "t", "b")
	ev.Doc = &domain.FeedDocument{Mime: "text/plain", Text: big}
	s := d.put(t, ev)
	for _, limit := range []int{0, 1 << 20} {
		p, err := d.r.Document(context.Background(), s[0].ID, 0, limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Text) != 65536 || p.EOF || p.Bytes != len(big) {
			t.Fatalf("limit %d: %d bytes eof=%v", limit, len(p.Text), p.EOF)
		}
	}
	p, err := d.r.Document(context.Background(), s[0].ID, 65536, 0)
	if err != nil || len(p.Text) != len(big)-65536 || !p.EOF {
		t.Fatalf("last page: %d bytes eof=%v %v", len(p.Text), p.EOF, err)
	}
}

func TestInsightsPutAndQuery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "feed.db")
	if _, err := feeddb.OpenInsightWriter(path); !errors.Is(err, feeddb.ErrNoDatabase) {
		t.Fatalf("OpenInsightWriter before the collector made the file: %v, want ErrNoDatabase", err)
	}
	w, err := feeddb.OpenWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	iw, err := feeddb.OpenInsightWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	defer iw.Close()
	r, err := feeddb.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx := context.Background()

	put := func(in domain.FeedInsight) domain.FeedInsight {
		t.Helper()
		out, err := iw.Put(ctx, in)
		if err != nil {
			t.Fatalf("Put(%s): %v", in.Topic, err)
		}
		return out
	}
	v1 := put(domain.FeedInsight{Topic: "issue:PROJ-12", Kind: domain.FeedInsightTopic, Group: "realfi", Text: "In progress, owned by Ana.", EventIDs: []int64{1, 2}, At: v2T0, BatchID: 7})
	v2 := put(domain.FeedInsight{Topic: "issue:PROJ-12", Kind: domain.FeedInsightTopic, Group: "realfi", Text: "Blocked on the api deploy.", EventIDs: []int64{3}, At: v2T0.Add(time.Hour)})
	other := put(domain.FeedInsight{Topic: "repo:o/r", Kind: domain.FeedInsightTopic, Text: "Deploys failing since 9:00.", EventIDs: []int64{4}, At: v2T0.Add(2 * time.Hour)})
	daily := put(domain.FeedInsight{Topic: "daily:realfi:2026-12-07", Kind: domain.FeedInsightDaily, Group: "realfi", Text: "PROJ-12 blocked.", EventIDs: []int64{3}, At: v2T0.Add(3 * time.Hour)})
	if v1.Version != 1 || v2.Version != 2 || other.Version != 1 || daily.Version != 1 || v1.ID == 0 || v2.ID <= v1.ID {
		t.Fatalf("versions %d %d %d %d ids %d %d", v1.Version, v2.Version, other.Version, daily.Version, v1.ID, v2.ID)
	}

	for name, in := range map[string]domain.FeedInsight{
		"empty topic":   {Topic: "", Kind: domain.FeedInsightTopic, Text: "x", EventIDs: []int64{1}, At: v2T0},
		"empty text":    {Topic: "issue:PROJ-1", Kind: domain.FeedInsightTopic, Text: "", EventIDs: []int64{1}, At: v2T0},
		"text too long": {Topic: "issue:PROJ-1", Kind: domain.FeedInsightTopic, Text: strings.Repeat("x", 1201), EventIDs: []int64{1}, At: v2T0},
		"51 event ids":  {Topic: "issue:PROJ-1", Kind: domain.FeedInsightTopic, Text: "x", EventIDs: make([]int64, 51), At: v2T0},
	} {
		if _, err := iw.Put(ctx, in); err == nil {
			t.Errorf("%s: Put accepted", name)
		}
	}
	if _, err := iw.Put(ctx, domain.FeedInsight{Topic: "issue:PROJ-1", Kind: domain.FeedInsightTopic, Text: strings.Repeat("x", 1200), EventIDs: make([]int64, 50), At: v2T0}); err != nil {
		t.Fatalf("1200 bytes and 50 ids must pass: %v", err)
	}

	q := func(name string, in feeddb.InsightQuery, want ...int64) {
		t.Helper()
		got, err := r.Insights(ctx, in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		ids := make([]int64, len(got))
		for i, g := range got {
			ids[i] = g.ID
		}
		if !slices.Equal(ids, want) {
			t.Errorf("%s: %v, want %v", name, ids, want)
		}
	}
	q("exact topic, newest version only", feeddb.InsightQuery{Topic: "issue:PROJ-12"}, v2.ID)
	q("all versions, newest first", feeddb.InsightQuery{Topic: "issue:PROJ-12", Versions: true}, v2.ID, v1.ID)
	q("topics", feeddb.InsightQuery{Topics: []string{"issue:PROJ-12", "repo:o/r"}}, other.ID, v2.ID)
	q("daily by day", feeddb.InsightQuery{Kind: domain.FeedInsightDaily, Day: "2026-12-07"}, daily.ID)
	q("group", feeddb.InsightQuery{Group: "realfi", Kind: domain.FeedInsightTopic}, v2.ID)
	q("text", feeddb.InsightQuery{Text: "deploys"}, other.ID)
	q("limit, newest At first", feeddb.InsightQuery{Kind: domain.FeedInsightTopic, Limit: 1}, other.ID)

	got, err := r.Insights(ctx, feeddb.InsightQuery{Topic: "issue:PROJ-12", Versions: true})
	if err != nil {
		t.Fatal(err)
	}
	if g := got[1]; g.Text != v1.Text || !slices.Equal(g.EventIDs, []int64{1, 2}) || g.Group != "realfi" || g.BatchID != 7 || !g.At.Equal(v2T0) || g.Kind != domain.FeedInsightTopic {
		t.Fatalf("insight round trip: %+v", g)
	}

	n, err := iw.PruneInsights(ctx, v2T0.Add(90*time.Minute))
	if err != nil || n != 3 { // v1, v2 and the 1200-byte one
		t.Fatalf("PruneInsights = %d, %v; want 3", n, err)
	}
	q("after prune", feeddb.InsightQuery{Versions: true}, daily.ID, other.ID)
}

func TestPruneCascade(t *testing.T) {
	d := v2Open(t)
	ctx := context.Background()
	old := v2Event("jira/default", "old", v2T0.Add(-48*time.Hour), "old", "x", issue("PROJ-1"))
	old.Doc = &domain.FeedDocument{Mime: "text/plain", Text: "zebrafish transcript"}
	recent := v2Event("jira/default", "recent", v2T0, "recent", "x", issue("PROJ-1"))
	otherSub := v2Event("jira/client", "other", v2T0.Add(-48*time.Hour), "other", "x", issue("PROJ-1"))
	orphan := v2Event("slack/main", "orphan", v2T0, "orphan", "x", issue("PROJ-1"))
	s := d.put(t, old, recent, otherSub, orphan)

	n, err := d.w.PruneSub(ctx, "jira/default", v2T0.Add(-time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("PruneSub = %d, %v; want 1", n, err)
	}
	if _, err := d.r.Event(ctx, s[0].ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("pruned event still there: %v", err)
	}
	if _, err := d.r.Document(ctx, s[0].ID, 0, 0); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("pruned event's document still there: %v", err)
	}
	if hits, _ := d.search(t, feeddb.SearchQuery{Text: "zebrafish"}); len(hits) != 0 {
		t.Fatalf("pruned document still searchable: %v", hitIDs(hits))
	}
	if hits, _ := d.search(t, feeddb.SearchQuery{Text: "old"}); len(hits) != 0 {
		t.Fatalf("pruned event still searchable: %v", hitIDs(hits))
	}
	byIssue, err := d.r.ByEntity(ctx, issue("PROJ-1"), 0, 10)
	if err != nil || len(byIssue) != 3 {
		t.Fatalf("entities of the pruned event remain: %d %v", len(byIssue), err)
	}

	n, err = d.w.PruneOrphans(ctx, []string{"jira/default", "jira/client"})
	if err != nil || n != 1 {
		t.Fatalf("PruneOrphans = %d, %v; want 1", n, err)
	}
	if _, err := d.r.Event(ctx, s[3].ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("orphan event still there: %v", err)
	}

	n, err = d.w.Purge(ctx, "jira/client", time.Time{})
	if err != nil || n != 1 {
		t.Fatalf("Purge everything = %d, %v; want 1", n, err)
	}
	left, err := d.r.ByEntity(ctx, issue("PROJ-1"), 0, 10)
	if err != nil || len(left) != 1 || left[0].ID != s[1].ID {
		t.Fatalf("left after prunes: %+v %v", left, err)
	}
	n, err = d.w.Purge(ctx, "jira/default", v2T0.Add(time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("Purge before = %d, %v; want 1", n, err)
	}
}

func TestRequestsRowsAndHealth(t *testing.T) {
	d := v2Open(t)
	ctx := context.Background()
	seen, err := d.w.RequestSeen(ctx, "00000000000000a1")
	if err != nil || seen {
		t.Fatalf("RequestSeen before start = %v, %v", seen, err)
	}
	if err := d.w.StartRequest(ctx, feeddb.Request{ID: "00000000000000a1", Sub: "jira/default", Op: "test", StartedAt: v2T0}); err != nil {
		t.Fatal(err)
	}
	if err := d.w.StartRequest(ctx, feeddb.Request{ID: "00000000000000a2", Sub: "aws_trail/prod", Op: "dryrun", StartedAt: v2T0.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if seen, err := d.w.RequestSeen(ctx, "00000000000000a1"); err != nil || !seen {
		t.Fatalf("RequestSeen after start = %v, %v", seen, err)
	}
	rs, err := d.r.Requests(ctx, "jira/default")
	if err != nil || len(rs) != 1 || rs[0].State != "running" || !rs[0].EndedAt.IsZero() {
		t.Fatalf("running request: %+v %v", rs, err)
	}
	if err := d.w.FinishRequest(ctx, "00000000000000a1", "done", `{"checks":[]}`, ""); err != nil {
		t.Fatal(err)
	}
	if err := d.w.FinishRequest(ctx, "00000000000000a2", "failed", "", "dryrun not supported"); err != nil {
		t.Fatal(err)
	}
	rs, err = d.r.Requests(ctx, "")
	if err != nil || len(rs) != 2 {
		t.Fatalf("all requests: %+v %v", rs, err)
	}
	if rs[0].ID != "00000000000000a2" || rs[0].State != "failed" || rs[0].Error != "dryrun not supported" || rs[0].EndedAt.IsZero() {
		t.Fatalf("newest first, failed: %+v", rs[0])
	}
	if rs[1].State != "done" || rs[1].Result != `{"checks":[]}` || rs[1].Op != "test" || rs[1].Sub != "jira/default" || !rs[1].StartedAt.Equal(v2T0) {
		t.Fatalf("done request: %+v", rs[1])
	}

	h := feeddb.Health{Source: "aws_stacks/prod", LastPoll: v2T0, Error: "AccessDenied", Calls: 4, State: "needs_permission", Detail: "cloudformation:DescribeStacks", Fails: 4}
	if err := d.w.SetHealth(ctx, h); err != nil {
		t.Fatal(err)
	}
	hs, err := d.r.Health(ctx)
	if err != nil || len(hs) != 1 {
		t.Fatalf("health: %+v %v", hs, err)
	}
	if g := hs[0]; g.State != "needs_permission" || g.Detail != "cloudformation:DescribeStacks" || g.Fails != 4 || string(g.Source) != "aws_stacks/prod" {
		t.Fatalf("health round trip: %+v", g)
	}
}

func TestSearchCounts(t *testing.T) {
	d := v2Open(t)
	d.put(t,
		v2Event("jira/default", "1", v2T0.Add(-10*24*time.Hour), "a", "x"),
		v2Event("jira/default", "2", v2T0.Add(-time.Hour), "b", "x"),
		v2Event("jira/default", "3", v2T0, "c", "x"),
		v2Event("aws_stacks/prod", "4", v2T0.Add(-2*time.Hour), "d", "x"),
	)
	counts, err := d.r.Counts(context.Background(), v2T0.Add(-7*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if c := counts["jira/default"]; c.Events != 2 || !c.Last.Equal(v2T0) {
		t.Fatalf("jira/default count = %+v", c)
	}
	if c := counts["aws_stacks/prod"]; c.Events != 1 || !c.Last.Equal(v2T0.Add(-2*time.Hour)) {
		t.Fatalf("aws_stacks/prod count = %+v", c)
	}
}

// v1Schema is feed.db as the event-feed collector wrote it before intel-feed.
const v1Schema = `
CREATE TABLE events(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  source TEXT NOT NULL, external_id TEXT NOT NULL,
  at INTEGER NOT NULL, actor TEXT NOT NULL, actor_name TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL, title TEXT NOT NULL, body TEXT NOT NULL, url TEXT NOT NULL DEFAULT '',
  thread_key TEXT NOT NULL, class TEXT NOT NULL, urgent INTEGER NOT NULL DEFAULT 0,
  own INTEGER NOT NULL DEFAULT 0, enrichment TEXT NOT NULL DEFAULT '', channel TEXT NOT NULL DEFAULT '',
  stored_at INTEGER NOT NULL,
  UNIQUE(source, external_id));
CREATE INDEX events_thread ON events(thread_key, id);
CREATE TABLE cursors(source TEXT NOT NULL, key TEXT NOT NULL, value TEXT NOT NULL, PRIMARY KEY(source, key));
CREATE TABLE health(source TEXT PRIMARY KEY, last_poll INTEGER, last_ok INTEGER, error TEXT NOT NULL DEFAULT '', calls INTEGER NOT NULL DEFAULT 0);
CREATE TABLE mutes(scope TEXT NOT NULL, key TEXT NOT NULL, until INTEGER NOT NULL, action_id INTEGER NOT NULL, PRIMARY KEY(scope, key));
CREATE TABLE floor(id INTEGER PRIMARY KEY CHECK(id = 1), min_event_id INTEGER NOT NULL);
INSERT INTO events(source, external_id, at, actor, kind, title, body, thread_key, class, stored_at) VALUES
  ('aiman', 'notify:1', 1765098000000, 's1', 'ended', 'session ended', 'aardvark', 'aiman:s1', 'direct', 1),
  ('slack', 'C1/1.0', 1765098000000, 'U1', 'message', 'hello', 'bonobo', 'slack:C1/1.0', 'ambient', 1),
  ('github', '9@2026', 1765098000000, 'octo', 'mention', 'PR mention', 'capybara', 'gh:o/r#1', 'direct', 1);
INSERT INTO cursors VALUES ('aiman', 'notify', '1'), ('slack', 'C1', '1.0'), ('github', 'since', 'x');
INSERT INTO health(source, last_poll, last_ok, error, calls) VALUES ('github', 1, 1, '', 3);
`

func TestSearchAfterMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "feed.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(v1Schema); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	for range 2 { // a second open migrates nothing again
		w, err := feeddb.OpenWriter(path)
		if err != nil {
			t.Fatalf("OpenWriter on a v1 file: %v", err)
		}
		_ = w.Close()
	}
	w, err := feeddb.OpenWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	r, err := feeddb.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx := context.Background()

	all, err := r.After(ctx, 0, 10)
	if err != nil || len(all) != 3 {
		t.Fatalf("migrated events: %+v %v", all, err)
	}
	want := map[domain.FeedSource][2]string{
		"aiman":  {"aiman/local", "local"},
		"slack":  {"slack/main", "main"},
		"github": {"github/notifications", "github.com"},
	}
	for _, ev := range all {
		if w := want[ev.Source]; ev.Sub != w[0] || ev.Account != w[1] {
			t.Errorf("%s event migrated to sub %q account %q, want %v", ev.Source, ev.Sub, ev.Account, w)
		}
	}
	for word, src := range map[string]string{"aardvark": "aiman", "bonobo": "slack", "capybara": "github"} {
		hits, _, err := r.Search(ctx, feeddb.SearchQuery{Text: word})
		if err != nil || len(hits) != 1 || string(hits[0].Event.Source) != src {
			t.Errorf("FTS after migration, %q: %+v %v", word, hits, err)
		}
	}
	for sub, key := range map[string]string{"aiman/local": "notify", "slack/main": "C1", "github/notifications": "since"} {
		curs, err := w.Cursors(ctx, domain.FeedSource(sub))
		if err != nil || curs[key] == "" {
			t.Errorf("cursors of %s after migration: %v %v", sub, curs, err)
		}
	}
	hs, err := r.Health(ctx)
	if err != nil || len(hs) != 1 || string(hs[0].Source) != "github/notifications" || hs[0].Calls != 3 {
		t.Fatalf("health after migration: %+v %v", hs, err)
	}
	// New events land beside the migrated ones and dedupe as before.
	stored, err := w.Append(ctx, []domain.FeedEvent{v2Event("slack/main", "C1/1.0", v2T0, "dup", "x")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 0 {
		t.Fatalf("a migrated event's (source, external_id) did not dedupe: %+v", stored)
	}
}
