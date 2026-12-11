package jira

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
)

// ErrTooLarge means a download passed its size limit.
var ErrTooLarge = errors.New("jira: download over the size limit")

// Download sends GET path (starting /rest/) and copies a 2xx body to dst,
// at most limit bytes. A 429 is retried like Do. It returns the bytes
// written; ErrTooLarge when the body is longer than limit. The body is not
// passed to Raw.
func (c *Client) Download(ctx context.Context, path string, limit int64, dst io.Writer) (int64, error) {
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Auth.BaseURL()+path, nil)
		if err != nil {
			return 0, err
		}
		cred := base64.StdEncoding.EncodeToString([]byte(c.Auth.Email + ":" + c.Auth.Token))
		req.Header.Set("Authorization", "Basic "+cred)
		resp, err := c.httpClient().Do(req)
		if err != nil {
			return 0, c.scrub(err)
		}
		if resp.StatusCode == http.StatusTooManyRequests && attempt < maxRetries {
			h := resp.Header
			_ = resp.Body.Close()
			if err := c.sleep(ctx, retryAfter(h)); err != nil {
				return 0, err
			}
			continue
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode/100 != 2 {
			data, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
			return 0, c.answer(resp.StatusCode, data, nil)
		}
		n, err := io.Copy(dst, io.LimitReader(resp.Body, limit+1))
		if err != nil {
			return n, c.scrub(err)
		}
		if n > limit {
			return n, ErrTooLarge
		}
		return n, nil
	}
}
