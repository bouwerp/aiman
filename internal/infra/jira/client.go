package jira

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// APIGateway is Atlassian's API gateway, the base of a scoped token's
// requests. Tests replace it.
var APIGateway = "https://api.atlassian.com"

const (
	maxResponseBytes  = 8 << 20
	retryAfterDefault = 5 * time.Second
	retryAfterMax     = 60 * time.Second
	maxRetries        = 2
)

// ErrUnauthorized is a 401 from Jira.
var ErrUnauthorized = errors.New("jira_unauthorized: token past its expiry date, revoked (unused) or missing a scope; run aiman jira auth set")

// APIError is a non-2xx answer other than 401.
type APIError struct {
	Status   int
	Messages []string
}

func (e *APIError) Error() string {
	text := fmt.Sprintf("jira answered %d", e.Status)
	if len(e.Messages) > 0 {
		text += ": " + strings.Join(e.Messages, "; ")
	}
	return text
}

// User is the answer of GET /rest/api/3/myself.
type User struct {
	AccountID    string `json:"accountId"`
	DisplayName  string `json:"displayName"`
	EmailAddress string `json:"emailAddress"`
}

// Client calls Jira Cloud's REST API with an Auth.
type Client struct {
	Auth Auth
	// HTTP is the transport; nil is a client with a 30s timeout.
	HTTP *http.Client
	// Sleep waits between retries; nil is a timer that honours ctx.
	Sleep func(ctx context.Context, d time.Duration) error
	// Raw, when set, gets each response body.
	Raw func(body []byte)
}

// NewClient checks a and returns a client for it.
func NewClient(a Auth) (*Client, error) {
	site, err := NormalizeSite(a.Site)
	if err != nil {
		return nil, err
	}
	a.Site = site
	if err := a.Validate(); err != nil {
		return nil, err
	}
	return &Client{Auth: a}, nil
}

// BaseURL is where requests go: the gateway for a scoped token, the site
// for a classic one.
func (a Auth) BaseURL() string {
	if a.Kind == KindScoped {
		return strings.TrimSuffix(APIGateway, "/") + "/ex/jira/" + a.CloudID
	}
	return strings.TrimSuffix(a.Site, "/")
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Do sends method path (starting /rest/) with body as JSON, and decodes a
// 2xx answer into out when out is not nil. A 429 is retried after
// Retry-After, at most twice.
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	if !strings.HasPrefix(path, "/rest/") {
		return fmt.Errorf("jira: path %q must start with /rest/", path)
	}
	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("jira: encode request: %w", err)
		}
		payload = b
	}
	for attempt := 0; ; attempt++ {
		status, header, data, err := c.send(ctx, method, path, payload)
		if err != nil {
			return c.scrub(err)
		}
		if status == http.StatusTooManyRequests && attempt < maxRetries {
			if err := c.sleep(ctx, retryAfter(header)); err != nil {
				return err
			}
			continue
		}
		return c.answer(status, data, out)
	}
}

// send makes one request and reads its body.
func (c *Client) send(ctx context.Context, method, path string, payload []byte) (int, http.Header, []byte, error) {
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Auth.BaseURL()+path, rd)
	if err != nil {
		return 0, nil, nil, err
	}
	cred := base64.StdEncoding.EncodeToString([]byte(c.Auth.Email + ":" + c.Auth.Token))
	req.Header.Set("Authorization", "Basic "+cred)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, nil, nil, err
	}
	if len(data) > maxResponseBytes {
		return 0, nil, nil, fmt.Errorf("jira: response over %d bytes", maxResponseBytes)
	}
	if c.Raw != nil {
		c.Raw(data)
	}
	return resp.StatusCode, resp.Header, data, nil
}

// answer turns a final response into the result of Do.
func (c *Client) answer(status int, data []byte, out any) error {
	switch {
	case status == http.StatusUnauthorized:
		return ErrUnauthorized
	case status/100 != 2:
		return &APIError{Status: status, Messages: c.scrubAll(errorMessages(data))}
	case out == nil || len(bytes.TrimSpace(data)) == 0:
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("jira: decode answer: %w", err)
	}
	return nil
}

// retryAfter reads Retry-After in seconds; missing or unreadable is 5s, and
// the wait is at most 60s.
func retryAfter(h http.Header) time.Duration {
	d := retryAfterDefault
	if v := strings.TrimSpace(h.Get("Retry-After")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			d = time.Duration(n) * time.Second
		} else if t, err := http.ParseTime(v); err == nil {
			d = max(time.Until(t), 0)
		}
	}
	return min(d, retryAfterMax)
}

// errorMessages reads Jira's errorMessages and errors values.
func errorMessages(data []byte) []string {
	var v struct {
		ErrorMessages []string          `json:"errorMessages"`
		Errors        map[string]string `json:"errors"`
	}
	if json.Unmarshal(data, &v) != nil {
		return nil
	}
	msgs := append([]string{}, v.ErrorMessages...)
	keys := make([]string, 0, len(v.Errors))
	for k := range v.Errors {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		msgs = append(msgs, k+": "+v.Errors[k])
	}
	return msgs
}

// scrubText removes the token from s.
func (c *Client) scrubText(s string) string {
	if c.Auth.Token == "" {
		return s
	}
	return strings.ReplaceAll(s, c.Auth.Token, "[token]")
}

func (c *Client) scrubAll(msgs []string) []string {
	for i, m := range msgs {
		msgs[i] = c.scrubText(m)
	}
	return msgs
}

func (c *Client) scrub(err error) error {
	if err == nil || !strings.Contains(err.Error(), c.Auth.Token) {
		return err
	}
	return errors.New(c.scrubText(err.Error()))
}

// Myself returns the token's user.
func (c *Client) Myself(ctx context.Context) (User, error) {
	var u User
	err := c.Do(ctx, http.MethodGet, "/rest/api/3/myself", nil, &u)
	return u, err
}
