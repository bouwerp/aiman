package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// bankPrefix is the tenant prefix of every bank path.
const bankPrefix = "/v1/default/banks"

// maxReply bounds a Hindsight answer the client reads.
const maxReply = 16 << 20

// Client speaks the Hindsight 1.3.2 HTTP API (spec 4.8). Every request carries
// the key as a bearer token; no error or log quotes it.
type Client struct {
	base string
	key  string
	hc   *http.Client
}

// NewClient returns a client of the engine at baseURL. A nil hc is a client
// with a 30s timeout.
func NewClient(baseURL, key string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{base: strings.TrimRight(baseURL, "/"), key: key, hc: hc}
}

// httpError is a non-2xx answer. Body is cut and never holds the key.
type httpError struct {
	Status int
	Path   string
}

func (e *httpError) Error() string { return fmt.Sprintf("hindsight %s: HTTP %d", e.Path, e.Status) }

// Is makes a 404 answer match ErrNotFound.
func (e *httpError) Is(target error) bool {
	return target == ErrNotFound && e.Status == http.StatusNotFound
}

// Capabilities: Hindsight has every optional part.
func (c *Client) Capabilities() Caps {
	return Caps{Reflect: true, Overview: true, Pages: true, Spend: true}
}

// bankPath is the escaped path of a bank, plus escaped segments.
func bankPath(bank string, segs ...string) string {
	p := bankPrefix + "/" + url.PathEscape(bank)
	for _, s := range segs {
		p += "/" + url.PathEscape(s)
	}
	return p
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("hindsight %s %s: %w", method, logPath(path), unwrapURL(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return &httpError{Status: resp.StatusCode, Path: method + " " + logPath(path)}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxReply))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxReply)).Decode(out); err != nil {
		return fmt.Errorf("hindsight %s %s: decoding answer: %w", method, logPath(path), err)
	}
	return nil
}

// logPath is path without a memory id or page id, which are not secret but
// are noise in a log line.
func logPath(path string) string {
	if i := strings.Index(path, "?"); i >= 0 {
		path = path[:i]
	}
	return path
}

// unwrapURL drops the *url.Error wrapper, whose text repeats the URL.
func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// Health reports whether GET /health answers 200.
func (c *Client) Health(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, "/health", nil, nil)
}

// Version is the engine's api_version.
func (c *Client) Version(ctx context.Context) (string, error) {
	var out struct {
		APIVersion string `json:"api_version"`
	}
	err := c.do(ctx, http.MethodGet, "/version", nil, &out)
	return out.APIVersion, err
}

// Banks lists every bank id.
func (c *Client) Banks(ctx context.Context) ([]string, error) {
	var out struct {
		Banks []struct {
			BankID string `json:"bank_id"`
		} `json:"banks"`
	}
	if err := c.do(ctx, http.MethodGet, bankPrefix, nil, &out); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(out.Banks))
	for _, b := range out.Banks {
		ids = append(ids, b.BankID)
	}
	return ids, nil
}

// CreateBank makes bank with the mission, its config and, for a repo bank,
// the overview page (spec 4.1).
func (c *Client) CreateBank(ctx context.Context, bank string) error {
	if err := c.do(ctx, http.MethodPut, bankPath(bank), map[string]any{
		"retain_mission":         Mission,
		"reflect_mission":        Mission,
		"retain_extraction_mode": "concise",
	}, nil); err != nil {
		return err
	}
	if err := c.do(ctx, http.MethodPatch, bankPath(bank, "config"), map[string]any{"updates": map[string]any{
		"memory_defense": map[string]any{
			"enabled": true,
			"rules":   []map[string]string{{"on": "sensitive_data", "action": "redact"}},
		},
		"retain_strategies": map[string]any{"notes": map[string]any{"retain_extraction_mode": "chunks"}},
	}}, nil); err != nil {
		return err
	}
	if bank == HostBank {
		return nil
	}
	c.ensureOverview(ctx, bank)
	return nil
}

// ensureOverview makes a repo bank's overview page unless the tree has one.
// It is best effort: Hindsight 1.3.2 stores the page and then answers 500
// when its first refresh cannot reach an LLM (provider none), and a bank
// without the page still takes retains.
func (c *Client) ensureOverview(ctx context.Context, bank string) {
	if tree, err := c.PageTree(ctx, bank); err == nil {
		for _, p := range tree {
			if p.Name == overviewName {
				return
			}
		}
	}
	if err := c.do(ctx, http.MethodPost, bankPath(bank, "pages"), map[string]any{
		"name":         overviewName,
		"source_query": overviewQuery,
	}, nil); err != nil {
		log.Printf("memory: overview page of %s: %v", bank, err)
	}
}

// Retain posts one item to POST .../memories; op is the broker's operation id.
func (c *Client) Retain(ctx context.Context, bank, op string, item RetainItem) error {
	return c.do(ctx, http.MethodPost, bankPath(bank, "memories"), map[string]any{
		"items":        []RetainItem{item},
		"async":        true,
		"operation_id": op,
	}, nil)
}

// Operation is an async operation's status: pending, processing, completed,
// failed, cancelled or not_found.
func (c *Client) Operation(ctx context.Context, bank, op string) (string, error) {
	var out struct {
		Status string `json:"status"`
	}
	err := c.do(ctx, http.MethodGet, bankPath(bank, "operations", op), nil, &out)
	if errors.Is(err, ErrNotFound) {
		return "not_found", nil
	}
	return out.Status, err
}

type recallBody struct {
	Query     string   `json:"query"`
	Types     []string `json:"types,omitempty"`
	MaxTokens int      `json:"max_tokens,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	TagsMatch string   `json:"tags_match,omitempty"`
}

type recallHit struct {
	ID          string   `json:"id"`
	Text        string   `json:"text"`
	Type        string   `json:"type"`
	Tags        []string `json:"tags"`
	MentionedAt string   `json:"mentioned_at"`
	Scores      struct {
		Final float64 `json:"final"`
	} `json:"scores"`
}

// Recall asks one bank; Score is Hindsight's final score.
func (c *Client) Recall(ctx context.Context, bank string, q RecallQuery) ([]Hit, error) {
	body := recallBody(q)
	var out struct {
		Results []recallHit `json:"results"`
	}
	if err := c.do(ctx, http.MethodPost, bankPath(bank, "memories", "recall"), body, &out); err != nil {
		return nil, err
	}
	hits := make([]Hit, 0, len(out.Results))
	for _, h := range out.Results {
		hits = append(hits, Hit{ID: h.ID, Text: h.Text, Type: h.Type, Tags: h.Tags,
			MentionedAt: parseTime(h.MentionedAt), Score: h.Scores.Final})
	}
	return hits, nil
}

// Reflect asks a bank a question.
func (c *Client) Reflect(ctx context.Context, bank, query string, tags []string) (ReflectResult, error) {
	body := map[string]any{"query": query, "budget": "low", "include": map[string]any{"facts": map[string]any{}}}
	if len(tags) > 0 {
		body["tags"] = tags
		body["tags_match"] = "all"
	}
	var out struct {
		Text    string `json:"text"`
		BasedOn struct {
			Memories []struct {
				ID string `json:"id"`
			} `json:"memories"`
		} `json:"based_on"`
	}
	if err := c.do(ctx, http.MethodPost, bankPath(bank, "reflect"), body, &out); err != nil {
		return ReflectResult{}, err
	}
	res := ReflectResult{Answer: out.Text, Cited: []string{}}
	for _, m := range out.BasedOn.Memories {
		res.Cited = append(res.Cited, m.ID)
	}
	return res, nil
}

type pageNode struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind"`
	Name      string     `json:"name"`
	Timestamp string     `json:"timestamp"`
	Children  []pageNode `json:"children"`
}

// PageTree is every node of kind page in bank's tree, flattened in order.
func (c *Client) PageTree(ctx context.Context, bank string) ([]Page, error) {
	var out struct {
		Roots []pageNode `json:"roots"`
	}
	if err := c.do(ctx, http.MethodGet, bankPath(bank, "pages", "tree"), nil, &out); err != nil {
		return nil, err
	}
	var pages []Page
	var walk func([]pageNode, int)
	walk = func(nodes []pageNode, depth int) {
		if depth > 32 {
			return
		}
		for _, n := range nodes {
			if n.Kind == "page" {
				pages = append(pages, Page{ID: n.ID, Bank: bank, Name: n.Name, UpdatedAt: parseTime(n.Timestamp)})
			}
			walk(n.Children, depth+1)
		}
	}
	walk(out.Roots, 0)
	return pages, nil
}

// ReadPage reads one page.
func (c *Client) ReadPage(ctx context.Context, bank, id string) (Page, error) {
	var out struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Body      string `json:"body"`
		Timestamp string `json:"timestamp"`
	}
	if err := c.do(ctx, http.MethodGet, bankPath(bank, "pages", id), nil, &out); err != nil {
		return Page{}, err
	}
	return Page{ID: out.ID, Bank: bank, Name: out.Name, Text: out.Body, UpdatedAt: parseTime(out.Timestamp)}, nil
}

// Forget invalidates one memory (Hindsight 1.3.2 has no delete).
func (c *Client) Forget(ctx context.Context, bank, id string) error {
	return c.do(ctx, http.MethodPatch, bankPath(bank, "memories", id), map[string]any{
		"state":  "invalidated",
		"reason": "aiman memory forget",
	}, nil)
}

// BankStats counts a bank's documents and facts.
func (c *Client) BankStats(ctx context.Context, bank string) (BankStatus, error) {
	var out struct {
		TotalDocuments int `json:"total_documents"`
		TotalNodes     int `json:"total_nodes"`
	}
	err := c.do(ctx, http.MethodGet, bankPath(bank, "stats"), nil, &out)
	return BankStatus{ID: bank, Documents: out.TotalDocuments, Facts: out.TotalNodes}, err
}

// LLMTokensSince is bank's LLM spend (tokens.total plus thoughts) in the
// buckets of llm-requests/stats?call_type=llm&period=1d that end after since.
//
// Read rule (spec 4.8): Hindsight 1.3.2 truncates each bucket's time to the
// hour (trunc "hour" for period 1d), so a bucket is counted when it overlaps
// [since, now], never by its start alone: a bucket that starts before since
// holds the calls made after it too. The count can therefore include up to an
// hour before since, which errs toward the cap. Trace rows are flushed within
// half a second and kept one day (retention_days 1), so there is no lag worth
// waiting for and since must be under a day old.
func (c *Client) LLMTokensSince(ctx context.Context, bank string, since time.Time) (int, error) {
	var out llmStats
	if err := c.do(ctx, http.MethodGet, bankPath(bank, "llm-requests", "stats")+"?call_type=llm&period=1d", nil, &out); err != nil {
		return 0, err
	}
	return out.tokensSince(since), nil
}

// llmStats is the part of Hindsight's LLMRequestStatsResponse the cap reads.
type llmStats struct {
	Trunc   string `json:"trunc"`
	Buckets []struct {
		Time   string `json:"time"`
		Tokens struct {
			Total    int `json:"total"`
			Thoughts int `json:"thoughts"`
		} `json:"tokens"`
	} `json:"buckets"`
}

func (s llmStats) tokensSince(since time.Time) int {
	width := time.Hour
	if s.Trunc == "day" {
		width = 24 * time.Hour
	}
	total := 0
	for _, b := range s.Buckets {
		if t := parseTime(b.Time); !t.IsZero() && t.Add(width).After(since) {
			total += b.Tokens.Total + b.Tokens.Thoughts
		}
	}
	return total
}

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999", "2006-01-02 15:04:05.999999-07:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
