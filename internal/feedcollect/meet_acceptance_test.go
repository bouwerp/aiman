//go:build acceptance_p4b

// Acceptance tests for intel-feed P4b (docs/specs/intel-feed.md §6.5). Do not edit: the piece's child must make them pass.

package feedcollect_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedcollect"
	"github.com/bouwerp/aiman/internal/feedsources"
	"github.com/bouwerp/aiman/internal/server"
)

var mt0 = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

type mtCall struct {
	Method string
	Params map[string]any
}

// mtRecord is one Meet conference record; an empty End is a meeting still
// running.
type mtRecord struct {
	Name, Code string
	Start, End time.Time
	Pages      [][]map[string]any // transcript entries per page
}

// mtServe is serve's google.* RPCs as Deps.RPC sees them.
type mtServe struct {
	mu       sync.Mutex
	calls    []mtCall
	records  []mtRecord
	calendar []map[string]any // google_calendar_events events
	errs     map[string]*server.Error
}

func (s *mtServe) rpc(_ context.Context, method string, params any, out any) error {
	raw, _ := json.Marshal(params)
	p := map[string]any{}
	_ = json.Unmarshal(raw, &p)
	s.mu.Lock()
	s.calls = append(s.calls, mtCall{Method: method, Params: p})
	recs, cal, e := s.records, s.calendar, s.errs[method]
	s.mu.Unlock()
	if e != nil {
		return e
	}
	var ans any
	switch method {
	case "google.meet_list":
		since, _ := time.Parse(time.RFC3339, fmt.Sprint(p["since"]))
		var rows []map[string]any
		for _, r := range recs {
			last := r.End
			if last.IsZero() {
				last = r.Start
			}
			if !since.IsZero() && last.Before(since) {
				continue
			}
			row := map[string]any{"name": r.Name, "space": "spaces/x", "meeting_code": r.Code, "start": r.Start.Format(time.RFC3339)}
			if !r.End.IsZero() {
				row["end"] = r.End.Format(time.RFC3339)
			}
			rows = append(rows, row)
		}
		ans = map[string]any{"type": "google_meet_records", "records": rows}
	case "google.meet_transcript":
		name, _ := p["record"].(string)
		i := slices.IndexFunc(recs, func(r mtRecord) bool { return r.Name == name })
		if i < 0 {
			return &server.Error{Code: server.CodeNotFound, Message: "no record " + name}
		}
		page := 0
		if v, _ := p["page"].(string); v != "" {
			fmt.Sscanf(v, "p%d", &page)
		}
		entries := []map[string]any{}
		if page < len(recs[i].Pages) {
			entries = recs[i].Pages[page]
		}
		a := map[string]any{"type": "google_meet_transcript", "record": name, "entries": entries}
		if page+1 < len(recs[i].Pages) {
			a["next"] = fmt.Sprintf("p%d", page+1)
		}
		ans = a
	case "google.calendar_list":
		ans = map[string]any{"type": "google_calendar_events", "events": cal}
	default:
		return &server.Error{Code: server.CodeInvalidParams, Message: "unknown method " + method}
	}
	b, _ := json.Marshal(ans)
	return json.Unmarshal(b, out)
}

func (s *mtServe) methods() []mtCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]mtCall(nil), s.calls...)
}

func mtEntry(at time.Time, speaker, text string) map[string]any {
	return map[string]any{"start": at.Format(time.RFC3339), "speaker": speaker, "text": text}
}

// mtFixture is one ended meeting with a two-page transcript, one ended
// meeting with no transcript and one still running.
func mtFixture() *mtServe {
	start := mt0.Add(-2 * time.Hour)
	return &mtServe{
		records: []mtRecord{
			{Name: "conferenceRecords/abc", Code: "abc-defg-hij", Start: start, End: start.Add(45 * time.Minute), Pages: [][]map[string]any{
				{mtEntry(start.Add(time.Minute), "Ana", "We should ship PROJ-12 today")},
				{mtEntry(start.Add(2*time.Minute), "Bo", "the token xoxb-1234-abcdefabcdef leaked, OPS-7 tracks it")},
			}},
			{Name: "conferenceRecords/def", Code: "def-ghij-klm", Start: start, End: start.Add(30 * time.Minute)},
			{Name: "conferenceRecords/ghi", Code: "ghi-jklm-nop", Start: mt0.Add(-10 * time.Minute)},
		},
		calendar: []map[string]any{{
			"id": "ev1", "title": "Sprint review PROJ-40", "start": start.Format(time.RFC3339), "end": start.Add(time.Hour).Format(time.RFC3339),
			"meeting_code": "abc-defg-hij", "link": "https://meet.google.com/abc-defg-hij",
		}},
	}
}

func mtSub() feedsources.Subscription {
	return feedsources.Subscription{ID: "meet/team", Kind: domain.FeedKindMeet, Name: "team", Account: "google", Enabled: true}
}

func mtDeps(t *testing.T, s *mtServe, now *time.Time) feedcollect.Deps {
	t.Helper()
	return feedcollect.Deps{
		Home: t.TempDir(),
		RPC:  s.rpc,
		Now:  func() time.Time { return *now },
		Log:  func(string, ...any) {},
	}
}

func mtBuild(t *testing.T, d feedcollect.Deps) feedcollect.Source {
	t.Helper()
	sub := mtSub()
	srcs, errs := feedcollect.SourcesFromConfig([]feedsources.Subscription{sub}, d)
	if err := errs[sub.ID]; err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(srcs) != 1 {
		t.Fatalf("built %d sources, want 1", len(srcs))
	}
	return srcs[0]
}

func mtPoll(t *testing.T, src feedcollect.Source, cursors map[string]string) ([]domain.FeedEvent, map[string]string) {
	t.Helper()
	evs, next, err := src.Poll(context.Background(), cursors)
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	return evs, next
}

func mtValues(ev domain.FeedEvent, kind domain.FeedEntityKind) []string {
	var out []string
	for _, e := range ev.Entities {
		if e.Kind == kind {
			out = append(out, e.Value)
		}
	}
	slices.Sort(out)
	return out
}

func TestMeetTranscriptEvent(t *testing.T) {
	s := mtFixture()
	now := mt0
	evs, _ := mtPoll(t, mtBuild(t, mtDeps(t, s, &now)), map[string]string{})
	if len(evs) != 1 {
		t.Fatalf("%d events, want one: only the ended record with a transcript", len(evs))
	}
	ev := evs[0]
	if ev.Kind != "meeting.transcript" || ev.Title != "Sprint review PROJ-40 transcript, 45 min" {
		t.Errorf("kind %q title %q", ev.Kind, ev.Title)
	}
	if ev.ExternalID != "conferenceRecords/abc" || ev.ThreadKey != "meeting:conferenceRecords/abc" {
		t.Errorf("external id %q thread key %q", ev.ExternalID, ev.ThreadKey)
	}
	if ev.Source != domain.FeedKindMeet || ev.Sub != "meet/team" || ev.Account != "google" || ev.Class != "ambient" || ev.Urgent {
		t.Errorf("event %+v", ev)
	}
	if ev.Doc == nil {
		t.Fatal("no document")
	}
	if ev.Doc.Mime != "text/plain" || ev.Doc.Truncated {
		t.Errorf("document mime %q truncated %v", ev.Doc.Mime, ev.Doc.Truncated)
	}
	for _, want := range []string{"Ana: We should ship PROJ-12 today", "Bo: the token "} {
		if !strings.Contains(ev.Doc.Text, want) {
			t.Errorf("document %q lacks the line %q (both transcript pages)", ev.Doc.Text, want)
		}
	}
	if strings.Contains(ev.Doc.Text+ev.Body, "xoxb-1234-abcdefabcdef") {
		t.Error("a token in the transcript was not redacted")
	}
	if ev.Body == "" || !strings.HasPrefix(ev.Doc.Text, ev.Body) {
		t.Errorf("body %q is not the start of the document", ev.Body)
	}
	if got := mtValues(ev, domain.FeedEntityMeeting); !slices.Equal(got, []string{"conferenceRecords/abc"}) {
		t.Errorf("meeting entities %v", got)
	}
	if got := mtValues(ev, domain.FeedEntityIssue); !slices.Equal(got, []string{"OPS-7", "PROJ-12", "PROJ-40"}) {
		t.Errorf("issue entities %v, want those of the title and the transcript", got)
	}
}

func TestMeetReadsOnlyThroughServe(t *testing.T) {
	s := mtFixture()
	now := mt0
	mtPoll(t, mtBuild(t, mtDeps(t, s, &now)), map[string]string{})
	allowed := []string{"google.meet_list", "google.meet_transcript", "google.calendar_list"}
	var list *mtCall
	for _, c := range s.methods() {
		if !slices.Contains(allowed, c.Method) {
			t.Errorf("called %s", c.Method)
		}
		if c.Method == "google.meet_list" && list == nil {
			c := c
			list = &c
		}
		if c.Method == "google.meet_transcript" && c.Params["record"] != "conferenceRecords/abc" && c.Params["record"] != "conferenceRecords/def" {
			t.Errorf("transcript read for %v, which has not ended", c.Params["record"])
		}
	}
	if list == nil {
		t.Fatal("no google.meet_list call")
	}
	since, err := time.Parse(time.RFC3339, fmt.Sprint(list.Params["since"]))
	if err != nil || since.Before(mt0.Add(-feedcollect.FirstPollWindow-time.Minute)) || since.After(mt0) {
		t.Errorf("first since %v, want within the first-poll window", list.Params["since"])
	}
}

func TestMeetCursor(t *testing.T) {
	s := mtFixture()
	now := mt0
	src := mtBuild(t, mtDeps(t, s, &now))
	first, next := mtPoll(t, src, map[string]string{})
	if len(first) != 1 {
		t.Fatalf("%d events", len(first))
	}
	// The running meeting ends with a transcript.
	s.mu.Lock()
	s.records[2].End = mt0.Add(5 * time.Minute)
	s.records[2].Pages = [][]map[string]any{{mtEntry(mt0, "Cy", "standup notes")}}
	s.mu.Unlock()
	now = mt0.Add(15 * time.Minute)
	again, _ := mtPoll(t, src, next)
	if len(again) != 1 || again[0].ExternalID != "conferenceRecords/ghi" {
		t.Fatalf("second poll %+v, want only the meeting that ended since", again)
	}
	calls := s.methods()
	var lastSince string
	for _, c := range calls {
		if c.Method == "google.meet_list" {
			lastSince = fmt.Sprint(c.Params["since"])
		}
	}
	since, err := time.Parse(time.RFC3339, lastSince)
	if newest := s.records[0].End; err != nil || since.Before(newest.Add(-time.Second)) {
		t.Errorf("second since %q, want the end of the newest record handled (%s)", lastSince, newest.Format(time.RFC3339))
	}
}

func TestMeetTitleFallsBackToCode(t *testing.T) {
	for name, mut := range map[string]func(*mtServe){
		"no calendar event": func(s *mtServe) { s.calendar = nil },
		"calendar refused": func(s *mtServe) {
			s.errs = map[string]*server.Error{"google.calendar_list": {Code: "google_scope", Message: "no calendar scope"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := mtFixture()
			mut(s)
			now := mt0
			evs, _ := mtPoll(t, mtBuild(t, mtDeps(t, s, &now)), map[string]string{})
			if len(evs) != 1 || evs[0].Title != "abc-defg-hij transcript, 45 min" {
				t.Fatalf("events %+v, want title abc-defg-hij transcript, 45 min", evs)
			}
		})
	}
}

func TestMeetDocumentCap(t *testing.T) {
	start := mt0.Add(-3 * time.Hour)
	line := strings.Repeat("é", 500) // 1000 bytes of two-byte runes
	var pages [][]map[string]any
	for p := 0; p < 3; p++ {
		var page []map[string]any
		for i := 0; i < 100; i++ {
			page = append(page, mtEntry(start, "Ana", line))
		}
		pages = append(pages, page)
	}
	s := &mtServe{records: []mtRecord{{Name: "conferenceRecords/big", Code: "big-code-xyz", Start: start, End: start.Add(time.Hour), Pages: pages}}}
	now := mt0
	evs, _ := mtPoll(t, mtBuild(t, mtDeps(t, s, &now)), map[string]string{})
	if len(evs) != 1 || evs[0].Doc == nil {
		t.Fatalf("events %+v", evs)
	}
	doc := evs[0].Doc
	if !doc.Truncated || len(doc.Text) > 256<<10 || !utf8.ValidString(doc.Text) {
		t.Errorf("document %d bytes truncated %v valid %v, want cut to at most 256 KiB on a rune boundary", len(doc.Text), doc.Truncated, utf8.ValidString(doc.Text))
	}
	if b := evs[0].Body; len(b) > 4<<10 || !utf8.ValidString(b) || !strings.HasPrefix(doc.Text, b) {
		t.Errorf("body %d bytes, want the first 4 KiB of the document", len(b))
	}
}

func TestMeetIssueCap(t *testing.T) {
	start := mt0.Add(-time.Hour)
	var entries []map[string]any
	for i := 1; i <= 30; i++ {
		entries = append(entries, mtEntry(start, "Ana", fmt.Sprintf("look at PROJ-%d", i)))
	}
	s := &mtServe{records: []mtRecord{{Name: "conferenceRecords/many", Code: "man-yyyy-zzz", Start: start, End: start.Add(20 * time.Minute), Pages: [][]map[string]any{entries}}}}
	now := mt0
	evs, _ := mtPoll(t, mtBuild(t, mtDeps(t, s, &now)), map[string]string{})
	if len(evs) != 1 {
		t.Fatalf("%d events", len(evs))
	}
	if n := len(mtValues(evs[0], domain.FeedEntityIssue)); n == 0 || n > 20 {
		t.Errorf("%d issue entities, want between 1 and 20", n)
	}
}

func TestMeetErrors(t *testing.T) {
	for code, want := range map[string]error{
		"google_unconfigured": feedcollect.ErrNeedsAuth,
		"google_scope":        feedcollect.ErrNeedsPermission,
	} {
		s := mtFixture()
		s.errs = map[string]*server.Error{"google.meet_list": {Code: code, Message: "refused", Data: map[string]any{"scope": "meet"}}}
		now := mt0
		_, _, err := mtBuild(t, mtDeps(t, s, &now)).Poll(context.Background(), map[string]string{})
		if !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", code, err, want)
		}
	}
}
