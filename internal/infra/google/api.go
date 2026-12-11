package google

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Page is one page of a list call. Next is the page token for the next one.
type Page[T any] struct {
	Items []T    `json:"items"`
	Next  string `json:"next,omitempty"`
}

// MeetRecord is one conference record.
type MeetRecord struct {
	Name        string     `json:"name"`
	Space       string     `json:"space"`
	MeetingCode string     `json:"meeting_code,omitempty"`
	Start       time.Time  `json:"start"`
	End         *time.Time `json:"end"`
}

// TranscriptEntry is one spoken entry of a transcript.
type TranscriptEntry struct {
	Start   time.Time `json:"start"`
	Speaker string    `json:"speaker"`
	Text    string    `json:"text"`
}

// CalendarEvent is one event of the primary calendar.
type CalendarEvent struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	Attendees   []string  `json:"attendees"`
	MeetingCode string    `json:"meeting_code,omitempty"`
	Link        string    `json:"link,omitempty"`
}

// DriveFile is one file a Drive search found.
type DriveFile struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Mime     string    `json:"mime"`
	Modified time.Time `json:"modified"`
	Link     string    `json:"link,omitempty"`
}

// DriveText is a page of a file's text.
type DriveText struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Mime   string `json:"mime"`
	Offset int    `json:"offset"`
	Data   string `json:"data"`
	EOF    bool   `json:"eof"`
}

// GmailThread is one thread a Gmail search found.
type GmailThread struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
	From    string `json:"from"`
	Date    string `json:"date"`
	Snippet string `json:"snippet"`
}

// GmailMessage is one message of a thread, as text.
type GmailMessage struct {
	ID      string `json:"id"`
	From    string `json:"from"`
	To      string `json:"to"`
	Date    string `json:"date"`
	Subject string `json:"subject"`
	Text    string `json:"text"`
}

// GmailThreadText is a whole thread as text, cut at GmailThreadMax bytes.
type GmailThreadText struct {
	ID        string         `json:"id"`
	Messages  []GmailMessage `json:"messages"`
	Truncated bool           `json:"truncated"`
}

// Limits of what one call reads.
const (
	DriveReadMax     = 262144   // bytes of text per drive read
	driveDownloadMax = 16 << 20 // bytes read from Drive for one call
	GmailThreadMax   = 1 << 20  // bytes of message text per thread
	gmailSearchMax   = 25       // threads per search page
	apiReadMax       = 8 << 20  // bytes of one JSON answer
)

// ErrBinary is a Drive file whose content is not text.
var ErrBinary = errors.New("google drive: the file is not text")

// API calls Google's read-only APIs with the login's access token.
type API struct {
	tokens interface {
		Token(context.Context) (string, error)
	}
	hc *http.Client
}

// NewAPI returns an API that asks tokens for every call. A nil hc is
// http.DefaultClient.
func NewAPI(tokens interface {
	Token(context.Context) (string, error)
}, hc *http.Client) *API {
	if hc == nil {
		hc = http.DefaultClient
	}
	return &API{tokens: tokens, hc: hc}
}

// get reads base+path?q into out (JSON) or returns the raw body when out is
// nil. scope names the short scope the call needs, for a ScopeError.
func (a *API) get(ctx context.Context, scope, base, path string, q url.Values, max int64, out any) ([]byte, error) {
	token, err := a.tokens.Token(ctx)
	if err != nil {
		return nil, err
	}
	u := base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("google api: bad request for %s", path)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := a.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("google api: %w", redactURLError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, apiFailure(resp, scope)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, fmt.Errorf("google api: %w", err)
	}
	if out == nil {
		return raw, nil
	}
	if int64(len(raw)) > max {
		return nil, &APIError{Status: resp.StatusCode, Message: "answer too large"}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return nil, &APIError{Status: resp.StatusCode, Message: "bad JSON answer"}
	}
	return raw, nil
}

// apiFailure turns a non-2xx answer into a ScopeError or an APIError.
func apiFailure(resp *http.Response, scope string) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var body struct {
		Error struct {
			Message string `json:"message"`
			Status  string `json:"status"`
			Details []struct {
				Reason string `json:"reason"`
			} `json:"details"`
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &body)
	if resp.StatusCode == http.StatusForbidden {
		insufficient := strings.Contains(resp.Header.Get("WWW-Authenticate"), "insufficient_scope")
		for _, d := range body.Error.Details {
			insufficient = insufficient || d.Reason == "ACCESS_TOKEN_SCOPE_INSUFFICIENT"
		}
		for _, d := range body.Error.Errors {
			insufficient = insufficient || d.Reason == "insufficientPermissions"
		}
		if insufficient {
			return &ScopeError{Scope: scope}
		}
	}
	msg := body.Error.Message
	if len(msg) > 500 {
		msg = msg[:500]
	}
	return &APIError{Status: resp.StatusCode, Message: msg}
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// MeetRecords lists conference records that ended at or after since (zero:
// all), newest first.
func (a *API) MeetRecords(ctx context.Context, since time.Time, page string) (Page[MeetRecord], error) {
	return a.MeetRecordsN(ctx, since, page, 0)
}

// MeetRecordsN is MeetRecords with a page size (0 is Google's default).
func (a *API) MeetRecordsN(ctx context.Context, since time.Time, page string, limit int) (Page[MeetRecord], error) {
	q := url.Values{}
	if !since.IsZero() {
		q.Set("filter", `end_time>="`+since.UTC().Format(time.RFC3339)+`"`)
	}
	if page != "" {
		q.Set("pageToken", page)
	}
	if limit > 0 {
		q.Set("pageSize", strconv.Itoa(limit))
	}
	var ans struct {
		Records []struct {
			Name      string `json:"name"`
			StartTime string `json:"startTime"`
			EndTime   string `json:"endTime"`
			Space     string `json:"space"`
		} `json:"conferenceRecords"`
		Next string `json:"nextPageToken"`
	}
	if _, err := a.get(ctx, "meet", MeetBase, "/v2/conferenceRecords", q, apiReadMax, &ans); err != nil {
		return Page[MeetRecord]{}, err
	}
	out := Page[MeetRecord]{Items: []MeetRecord{}, Next: ans.Next}
	codes := map[string]string{}
	for _, r := range ans.Records {
		rec := MeetRecord{Name: r.Name, Space: r.Space, Start: parseTime(r.StartTime)}
		if r.EndTime != "" {
			end := parseTime(r.EndTime)
			rec.End = &end
		}
		if r.Space != "" {
			code, seen := codes[r.Space]
			if !seen {
				code = a.meetingCode(ctx, r.Space)
				codes[r.Space] = code
			}
			rec.MeetingCode = code
		}
		out.Items = append(out.Items, rec)
	}
	return out, nil
}

// meetingCode reads a space's meeting code; a failure leaves it empty.
func (a *API) meetingCode(ctx context.Context, space string) string {
	if !validName(space) {
		return ""
	}
	var sp struct {
		MeetingCode string `json:"meetingCode"`
	}
	if _, err := a.get(ctx, "meet", MeetBase, "/v2/"+space, nil, apiReadMax, &sp); err != nil {
		return ""
	}
	return sp.MeetingCode
}

// nameRe is a Google resource name: segments of letters, digits, - and _.
var nameRe = regexp.MustCompile(`^[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)*$`)

func validName(s string) bool { return nameRe.MatchString(s) }

// MeetTranscript reads the entries of a record's transcripts. page is an
// opaque token: the transcript index and that transcript's page token.
func (a *API) MeetTranscript(ctx context.Context, record, page string) (Page[TranscriptEntry], error) {
	if !strings.HasPrefix(record, "conferenceRecords/") || !validName(record) {
		return Page[TranscriptEntry]{}, fmt.Errorf("google meet: %q is not a conference record name", record)
	}
	var list struct {
		Transcripts []struct {
			Name string `json:"name"`
		} `json:"transcripts"`
	}
	if _, err := a.get(ctx, "meet", MeetBase, "/v2/"+record+"/transcripts", nil, apiReadMax, &list); err != nil {
		return Page[TranscriptEntry]{}, err
	}
	idx, token := 0, ""
	if page != "" {
		i, tok, ok := strings.Cut(page, ":")
		n, err := strconv.Atoi(i)
		if !ok || err != nil || n < 0 {
			return Page[TranscriptEntry]{}, fmt.Errorf("google meet: bad page token")
		}
		idx, token = n, tok
	}
	out := Page[TranscriptEntry]{Items: []TranscriptEntry{}}
	if idx >= len(list.Transcripts) {
		return out, nil
	}
	tr := list.Transcripts[idx].Name
	if !validName(tr) {
		return out, &APIError{Status: http.StatusOK, Message: "bad transcript name"}
	}
	q := url.Values{}
	q.Set("pageSize", "100")
	if token != "" {
		q.Set("pageToken", token)
	}
	var ans struct {
		Entries []struct {
			Participant string `json:"participant"`
			Text        string `json:"text"`
			StartTime   string `json:"startTime"`
		} `json:"transcriptEntries"`
		Next string `json:"nextPageToken"`
	}
	if _, err := a.get(ctx, "meet", MeetBase, "/v2/"+tr+"/entries", q, apiReadMax, &ans); err != nil {
		return out, err
	}
	names := map[string]string{}
	for _, e := range ans.Entries {
		speaker, seen := names[e.Participant]
		if !seen {
			speaker = a.participantName(ctx, e.Participant)
			names[e.Participant] = speaker
		}
		out.Items = append(out.Items, TranscriptEntry{Start: parseTime(e.StartTime), Speaker: speaker, Text: e.Text})
	}
	switch {
	case ans.Next != "":
		out.Next = strconv.Itoa(idx) + ":" + ans.Next
	case idx+1 < len(list.Transcripts):
		out.Next = strconv.Itoa(idx+1) + ":"
	}
	return out, nil
}

// participantName reads a participant's display name; a failure leaves the
// resource name.
func (a *API) participantName(ctx context.Context, name string) string {
	if !validName(name) {
		return name
	}
	var p struct {
		Signed struct {
			DisplayName string `json:"displayName"`
		} `json:"signedinUser"`
		Anon struct {
			DisplayName string `json:"displayName"`
		} `json:"anonymousUser"`
		Phone struct {
			DisplayName string `json:"displayName"`
		} `json:"phoneUser"`
	}
	if _, err := a.get(ctx, "meet", MeetBase, "/v2/"+name, nil, apiReadMax, &p); err != nil {
		return name
	}
	for _, n := range []string{p.Signed.DisplayName, p.Anon.DisplayName, p.Phone.DisplayName} {
		if n != "" {
			return n
		}
	}
	return name
}

// meetCodeRe finds a Meet code in a hangoutLink.
var meetCodeRe = regexp.MustCompile(`meet\.google\.com/([a-z]{3}-[a-z]{4}-[a-z]{3})`)

// CalendarEvents lists the primary calendar's events between from and to,
// matching q when it is set, in start order.
func (a *API) CalendarEvents(ctx context.Context, from, to time.Time, q, page string) (Page[CalendarEvent], error) {
	v := url.Values{}
	v.Set("singleEvents", "true")
	v.Set("orderBy", "startTime")
	v.Set("maxResults", "100")
	if !from.IsZero() {
		v.Set("timeMin", from.UTC().Format(time.RFC3339))
	}
	if !to.IsZero() {
		v.Set("timeMax", to.UTC().Format(time.RFC3339))
	}
	if q != "" {
		v.Set("q", q)
	}
	if page != "" {
		v.Set("pageToken", page)
	}
	type when struct {
		DateTime string `json:"dateTime"`
		Date     string `json:"date"`
	}
	var ans struct {
		Items []struct {
			ID          string `json:"id"`
			Summary     string `json:"summary"`
			Start       when   `json:"start"`
			End         when   `json:"end"`
			HTMLLink    string `json:"htmlLink"`
			HangoutLink string `json:"hangoutLink"`
			Attendees   []struct {
				Email string `json:"email"`
			} `json:"attendees"`
			Conference struct {
				ConferenceID string `json:"conferenceId"`
				Solution     struct {
					Key struct {
						Type string `json:"type"`
					} `json:"key"`
				} `json:"conferenceSolution"`
			} `json:"conferenceData"`
		} `json:"items"`
		Next string `json:"nextPageToken"`
	}
	if _, err := a.get(ctx, "calendar", APIBase, "/calendar/v3/calendars/primary/events", v, apiReadMax, &ans); err != nil {
		return Page[CalendarEvent]{}, err
	}
	at := func(w when) time.Time {
		if w.DateTime != "" {
			return parseTime(w.DateTime)
		}
		t, _ := time.Parse(time.DateOnly, w.Date)
		return t
	}
	out := Page[CalendarEvent]{Items: []CalendarEvent{}, Next: ans.Next}
	for _, e := range ans.Items {
		ev := CalendarEvent{ID: e.ID, Title: e.Summary, Start: at(e.Start), End: at(e.End), Link: e.HTMLLink, Attendees: []string{}}
		for _, at := range e.Attendees {
			if at.Email != "" {
				ev.Attendees = append(ev.Attendees, at.Email)
			}
		}
		if e.Conference.Solution.Key.Type == "hangoutsMeet" && e.Conference.ConferenceID != "" {
			ev.MeetingCode = e.Conference.ConferenceID
		} else if m := meetCodeRe.FindStringSubmatch(e.HangoutLink); m != nil {
			ev.MeetingCode = m[1]
		}
		out.Items = append(out.Items, ev)
	}
	return out, nil
}

// driveQuote escapes a value for a Drive query string literal.
func driveQuote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// DriveSearch finds files whose name or text contains q, newest first.
func (a *API) DriveSearch(ctx context.Context, q, page string) (Page[DriveFile], error) {
	v := url.Values{}
	v.Set("q", "fullText contains "+driveQuote(q)+" and trashed = false")
	v.Set("fields", "nextPageToken,files(id,name,mimeType,modifiedTime,webViewLink)")
	v.Set("pageSize", "50")
	v.Set("supportsAllDrives", "true")
	v.Set("includeItemsFromAllDrives", "true")
	if page != "" {
		v.Set("pageToken", page)
	}
	var ans struct {
		Files []struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Mime     string `json:"mimeType"`
			Modified string `json:"modifiedTime"`
			Link     string `json:"webViewLink"`
		} `json:"files"`
		Next string `json:"nextPageToken"`
	}
	if _, err := a.get(ctx, "drive", APIBase, "/drive/v3/files", v, apiReadMax, &ans); err != nil {
		return Page[DriveFile]{}, err
	}
	out := Page[DriveFile]{Items: []DriveFile{}, Next: ans.Next}
	for _, f := range ans.Files {
		out.Items = append(out.Items, DriveFile{ID: f.ID, Name: f.Name, Mime: f.Mime, Modified: parseTime(f.Modified), Link: f.Link})
	}
	return out, nil
}

// driveExport is the text type a Google document exports as.
var driveExport = map[string]string{
	"application/vnd.google-apps.document":     "text/plain",
	"application/vnd.google-apps.spreadsheet":  "text/csv",
	"application/vnd.google-apps.presentation": "text/plain",
}

var driveIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)

// DriveRead reads a page of a file's text: a Google document exported as
// text, or a plain file's bytes. limit is at most DriveReadMax; data is cut
// on a UTF-8 boundary so pages concatenate.
func (a *API) DriveRead(ctx context.Context, id string, offset, limit int) (DriveText, error) {
	if !driveIDRe.MatchString(id) {
		return DriveText{}, fmt.Errorf("google drive: %q is not a file id", id)
	}
	if limit <= 0 || limit > DriveReadMax {
		limit = DriveReadMax
	}
	if offset < 0 {
		offset = 0
	}
	meta := url.Values{}
	meta.Set("fields", "id,name,mimeType")
	meta.Set("supportsAllDrives", "true")
	var f struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Mime string `json:"mimeType"`
	}
	if _, err := a.get(ctx, "drive", APIBase, "/drive/v3/files/"+id, meta, apiReadMax, &f); err != nil {
		return DriveText{}, err
	}
	out := DriveText{ID: f.ID, Name: f.Name, Mime: f.Mime, Offset: offset}
	var raw []byte
	var err error
	if mime, ok := driveExport[f.Mime]; ok {
		v := url.Values{}
		v.Set("mimeType", mime)
		raw, err = a.get(ctx, "drive", APIBase, "/drive/v3/files/"+id+"/export", v, driveDownloadMax, nil)
	} else if strings.HasPrefix(f.Mime, "application/vnd.google-apps.") {
		return DriveText{}, fmt.Errorf("google drive: a %s cannot be read as text", f.Mime)
	} else {
		v := url.Values{}
		v.Set("alt", "media")
		v.Set("supportsAllDrives", "true")
		raw, err = a.get(ctx, "drive", APIBase, "/drive/v3/files/"+id, v, driveDownloadMax, nil)
	}
	if err != nil {
		return DriveText{}, err
	}
	head := raw
	if len(head) > 8192 {
		head = head[:8192]
	}
	if strings.IndexByte(string(head), 0) >= 0 {
		return DriveText{}, ErrBinary
	}
	cut := len(raw) > driveDownloadMax
	if cut {
		raw = raw[:driveDownloadMax]
	}
	if offset >= len(raw) {
		out.Offset, out.EOF = len(raw), !cut
		return out, nil
	}
	end := offset + limit
	if end >= len(raw) {
		end = len(raw)
		out.EOF = !cut
	} else {
		for end > offset && !utf8.RuneStart(raw[end]) {
			end--
		}
	}
	out.Data = string(raw[offset:end])
	return out, nil
}

// GmailSearch finds threads matching a Gmail query, with the first
// message's subject, sender and date.
func (a *API) GmailSearch(ctx context.Context, q, page string) (Page[GmailThread], error) {
	v := url.Values{}
	v.Set("q", q)
	v.Set("maxResults", strconv.Itoa(gmailSearchMax))
	if page != "" {
		v.Set("pageToken", page)
	}
	var ans struct {
		Threads []struct {
			ID      string `json:"id"`
			Snippet string `json:"snippet"`
		} `json:"threads"`
		Next string `json:"nextPageToken"`
	}
	if _, err := a.get(ctx, "gmail", APIBase, "/gmail/v1/users/me/threads", v, apiReadMax, &ans); err != nil {
		return Page[GmailThread]{}, err
	}
	out := Page[GmailThread]{Items: []GmailThread{}, Next: ans.Next}
	for _, t := range ans.Threads {
		th := GmailThread{ID: t.ID, Snippet: html.UnescapeString(t.Snippet)}
		if driveIDRe.MatchString(t.ID) {
			mv := url.Values{}
			mv.Set("format", "metadata")
			mv["metadataHeaders"] = []string{"Subject", "From", "Date"}
			var full gmailThreadJSON
			if _, err := a.get(ctx, "gmail", APIBase, "/gmail/v1/users/me/threads/"+t.ID, mv, apiReadMax, &full); err != nil {
				return Page[GmailThread]{}, err
			}
			if len(full.Messages) > 0 {
				h := full.Messages[0].Payload.headers()
				th.Subject, th.From, th.Date = h["subject"], h["from"], h["date"]
			}
		}
		out.Items = append(out.Items, th)
	}
	return out, nil
}

type gmailPart struct {
	MimeType string `json:"mimeType"`
	Headers  []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"headers"`
	Body struct {
		Data string `json:"data"`
	} `json:"body"`
	Parts []gmailPart `json:"parts"`
}

func (p gmailPart) headers() map[string]string {
	out := map[string]string{}
	for _, h := range p.Headers {
		k := strings.ToLower(h.Name)
		if _, ok := out[k]; !ok {
			out[k] = h.Value
		}
	}
	return out
}

// text finds the first part of the given type, depth first.
func (p gmailPart) text(mime string) (string, bool) {
	if p.MimeType == mime && p.Body.Data != "" {
		raw, err := base64.URLEncoding.DecodeString(padBase64(p.Body.Data))
		if err != nil {
			return "", false
		}
		return string(raw), true
	}
	for _, c := range p.Parts {
		if t, ok := c.text(mime); ok {
			return t, true
		}
	}
	return "", false
}

func padBase64(s string) string {
	if m := len(s) % 4; m != 0 {
		s += strings.Repeat("=", 4-m)
	}
	return s
}

type gmailThreadJSON struct {
	ID       string `json:"id"`
	Messages []struct {
		ID      string    `json:"id"`
		Payload gmailPart `json:"payload"`
	} `json:"messages"`
}

var (
	htmlDropRe  = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	htmlBreakRe = regexp.MustCompile(`(?i)<(br|/p|/div|/tr|/li|/h[1-6])[^>]*>`)
	htmlTagRe   = regexp.MustCompile(`<[^>]*>`)
	blankRunRe  = regexp.MustCompile(`\n{3,}`)
)

// htmlText is a rough plain-text form of an HTML body.
func htmlText(s string) string {
	s = htmlDropRe.ReplaceAllString(s, "")
	s = htmlBreakRe.ReplaceAllString(s, "\n")
	s = htmlTagRe.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.TrimSpace(blankRunRe.ReplaceAllString(s, "\n\n"))
}

// GmailThread reads a thread's messages as text, at most GmailThreadMax
// bytes in all.
func (a *API) GmailThread(ctx context.Context, id string) (GmailThreadText, error) {
	if !driveIDRe.MatchString(id) {
		return GmailThreadText{}, fmt.Errorf("google gmail: %q is not a thread id", id)
	}
	v := url.Values{}
	v.Set("format", "full")
	var full gmailThreadJSON
	if _, err := a.get(ctx, "gmail", APIBase, "/gmail/v1/users/me/threads/"+id, v, 32<<20, &full); err != nil {
		return GmailThreadText{}, err
	}
	out := GmailThreadText{ID: id, Messages: []GmailMessage{}}
	budget := GmailThreadMax
	for _, m := range full.Messages {
		h := m.Payload.headers()
		text, ok := m.Payload.text("text/plain")
		if !ok {
			if t, ok := m.Payload.text("text/html"); ok {
				text = htmlText(t)
			}
		}
		if len(text) > budget {
			cut := budget
			for cut > 0 && !utf8.RuneStart(text[cut]) {
				cut--
			}
			text = text[:cut]
			out.Truncated = true
		}
		budget -= len(text)
		out.Messages = append(out.Messages, GmailMessage{ID: m.ID, From: h["from"], To: h["to"], Date: h["date"], Subject: h["subject"], Text: text})
		if budget <= 0 {
			out.Truncated = out.Truncated || len(out.Messages) < len(full.Messages)
			break
		}
	}
	return out, nil
}
