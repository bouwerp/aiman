package feedcollect

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedsources"
	"github.com/bouwerp/aiman/internal/server"
)

// MeetEvery is how often the Meet source polls.
const MeetEvery = 10 * time.Minute

const (
	meetCursor      = "end"
	meetListLimit   = 100
	meetMaxPages    = 5
	meetDocMax      = 256 << 10
	meetMaxIssues   = 20
	meetTranscripts = 50 // transcript reads per poll
)

var meetIssueRe = regexp.MustCompile(`\b[A-Z][A-Z0-9_]*-[0-9]+\b`)

type meetSource struct {
	sub feedsources.Subscription
	rpc RPCFunc
	now func() time.Time
}

func init() { RegisterKind(domain.FeedKindMeet, newMeetFromSub) }

func newMeetFromSub(sub feedsources.Subscription, d Deps) (Source, error) {
	if d.RPC == nil {
		return nil, fmt.Errorf("%s: no serve connection for the Meet source", sub.ID)
	}
	now := d.Now
	if now == nil {
		now = time.Now
	}
	return &meetSource{sub: sub, rpc: d.RPC, now: now}, nil
}

func (m *meetSource) Sub() feedsources.Subscription { return m.sub }
func (m *meetSource) Every() time.Duration          { return everyOr(m.sub, MeetEvery) }

type meetRecord struct {
	Name        string `json:"name"`
	MeetingCode string `json:"meeting_code"`
	Start       string `json:"start"`
	End         string `json:"end"`
}

type meetEntry struct {
	Speaker string `json:"speaker"`
	Text    string `json:"text"`
}

// call runs one serve method and maps Google refusals to the collector's
// needs_auth and needs_permission states.
func (m *meetSource) call(ctx context.Context, method string, params, out any) error {
	err := m.rpc(ctx, method, params, out)
	var se *server.Error
	if errors.As(err, &se) {
		switch se.Code {
		case "google_unconfigured":
			return fmt.Errorf("%s: %s: %w", method, se.Message, ErrNeedsAuth)
		case "google_scope":
			return fmt.Errorf("%s: %s: %w", method, se.Message, ErrNeedsPermission)
		}
	}
	return err
}

func (m *meetSource) Poll(ctx context.Context, cursors map[string]string) ([]domain.FeedEvent, map[string]string, error) {
	now := m.now().UTC()
	since := now.Add(-FirstPollWindow)
	var last time.Time
	if v := cursors[meetCursor]; v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			last, since = t, t
		}
	}
	var recs []meetRecord
	page := ""
	for i := 0; i < meetMaxPages; i++ {
		var ans struct {
			Records []meetRecord `json:"records"`
			Next    string       `json:"next"`
		}
		p := map[string]any{"since": since.Format(time.RFC3339), "limit": meetListLimit}
		if page != "" {
			p["page"] = page
		}
		if err := m.call(ctx, "google.meet_list", p, &ans); err != nil {
			return nil, nil, err
		}
		recs = append(recs, ans.Records...)
		if page = ans.Next; page == "" {
			break
		}
	}
	var evs []domain.FeedEvent
	newest := last
	reads := 0
	for _, r := range recs {
		end, err := time.Parse(time.RFC3339, r.End)
		if r.End == "" || err != nil || !end.After(last) {
			continue
		}
		if reads++; reads > meetTranscripts {
			break
		}
		start, _ := time.Parse(time.RFC3339, r.Start)
		text, err := m.transcript(ctx, r.Name)
		if err != nil {
			return nil, nil, err
		}
		if text != "" {
			evs = append(evs, m.event(ctx, r, start, end, text))
		}
		if end.After(newest) {
			newest = end
		}
	}
	next := map[string]string{}
	if !newest.IsZero() {
		next[meetCursor] = newest.UTC().Format(time.RFC3339)
	}
	return evs, next, nil
}

// transcript reads every page of a record's transcript as "speaker: text"
// lines, stopping once the document cap is reached.
func (m *meetSource) transcript(ctx context.Context, record string) (string, error) {
	var b strings.Builder
	page := ""
	for i := 0; i < 50 && b.Len() <= meetDocMax; i++ {
		var ans struct {
			Entries []meetEntry `json:"entries"`
			Next    string      `json:"next"`
		}
		p := map[string]any{"record": record}
		if page != "" {
			p["page"] = page
		}
		if err := m.call(ctx, "google.meet_transcript", p, &ans); err != nil {
			return "", err
		}
		for _, e := range ans.Entries {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(oneLine(e.Speaker) + ": " + oneLine(e.Text))
		}
		if page = ans.Next; page == "" {
			break
		}
	}
	return b.String(), nil
}

func (m *meetSource) event(ctx context.Context, r meetRecord, start, end time.Time, text string) domain.FeedEvent {
	title := m.title(ctx, r, start, end)
	full := redactText(text)
	doc := &domain.FeedDocument{Mime: "text/plain", Text: full}
	if len(full) > meetDocMax {
		doc.Text, doc.Truncated = cut(full, meetDocMax), true
	}
	mins := int(end.Sub(start).Round(time.Minute) / time.Minute)
	title = fmt.Sprintf("%s transcript, %d min", title, mins)
	ev := domain.FeedEvent{
		Source:     domain.FeedKindMeet,
		ExternalID: r.Name,
		At:         end,
		Kind:       "meeting.transcript",
		Title:      title,
		Body:       cut(doc.Text, MaxBodyBytes),
		ThreadKey:  "meeting:" + r.Name,
		Class:      domain.FeedEventClass("ambient"),
		Sub:        m.sub.ID,
		Account:    m.sub.Account,
		Doc:        doc,
		Entities:   []domain.FeedEntity{{Kind: domain.FeedEntityMeeting, Value: r.Name}},
	}
	seen := map[string]bool{}
	for _, k := range meetIssueRe.FindAllString(redactText(title)+"\n"+doc.Text, -1) {
		if e, ok := domain.NormalizeFeedEntity(domain.FeedEntity{Kind: domain.FeedEntityIssue, Value: k}); ok && !seen[e.Value] && len(seen) < meetMaxIssues {
			seen[e.Value] = true
			ev.Entities = append(ev.Entities, e)
		}
	}
	return ev
}

// title is the calendar event's title for the record's meeting code, else the
// code. A failed calendar read is not an error.
func (m *meetSource) title(ctx context.Context, r meetRecord, start, end time.Time) string {
	fallback := r.MeetingCode
	if fallback == "" {
		fallback = r.Name
	}
	if r.MeetingCode == "" {
		return fallback
	}
	var ans struct {
		Events []struct {
			Title       string `json:"title"`
			MeetingCode string `json:"meeting_code"`
		} `json:"events"`
	}
	p := map[string]any{"from": start.Add(-time.Hour).Format(time.RFC3339), "to": end.Add(time.Hour).Format(time.RFC3339)}
	if err := m.rpc(ctx, "google.calendar_list", p, &ans); err != nil {
		return fallback
	}
	for _, e := range ans.Events {
		if e.MeetingCode == r.MeetingCode && strings.TrimSpace(e.Title) != "" {
			return oneLine(e.Title)
		}
	}
	return fallback
}

// Test checks that serve can list Meet records.
func (m *meetSource) Test(ctx context.Context) ([]TestCheck, error) {
	c := TestCheck{Name: "meet:ConferenceRecords"}
	var ans struct{}
	p := map[string]any{"since": m.now().UTC().Format(time.RFC3339), "limit": 1}
	if err := m.call(ctx, "google.meet_list", p, &ans); err != nil {
		c.Error = oneLine(err.Error())
		if errors.Is(err, ErrNeedsPermission) {
			c.Permission = "meet"
		}
	} else {
		c.OK = true
	}
	return []TestCheck{c}, nil
}
