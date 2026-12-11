package jira

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
)

// MaxSearchPages caps the requests of one Search.
const MaxSearchPages = 20

const (
	searchDefaultLimit = 50
	searchPageMax      = 100
)

// searchDefaultFields are the fields a search asks for when none are named.
var searchDefaultFields = []string{"summary", "status", "issuetype", "assignee", "updated"}

// SearchOptions is one JQL search.
type SearchOptions struct {
	JQL string
	// Fields to return; empty is summary, status, issuetype, assignee, updated.
	Fields []string
	// Limit is the most issues to return; 0 is 50.
	Limit int
	// NextPageToken continues an earlier search.
	NextPageToken string
}

// SearchResult holds the issues as Jira sent them.
type SearchResult struct {
	Issues []json.RawMessage `json:"issues"`
	// NextPageToken continues the search when it stopped early.
	NextPageToken string `json:"next_page_token,omitempty"`
	Pages         int    `json:"pages"`
}

type searchRequest struct {
	JQL           string   `json:"jql"`
	Fields        []string `json:"fields"`
	MaxResults    int      `json:"maxResults"`
	NextPageToken string   `json:"nextPageToken,omitempty"`
}

type searchPage struct {
	Issues        []json.RawMessage `json:"issues"`
	NextPageToken string            `json:"nextPageToken"`
}

// Search runs POST /rest/api/3/search/jql, following nextPageToken until it
// has Limit issues, Jira has no more, or it sent MaxSearchPages requests.
func (c *Client) Search(ctx context.Context, opts SearchOptions) (SearchResult, error) {
	if opts.JQL == "" {
		return SearchResult{}, errors.New("jira: search needs JQL")
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = searchDefaultLimit
	}
	fields := opts.Fields
	if len(fields) == 0 {
		fields = searchDefaultFields
	}
	res := SearchResult{Issues: []json.RawMessage{}}
	token := opts.NextPageToken
	for res.Pages < MaxSearchPages && len(res.Issues) < limit {
		req := searchRequest{JQL: opts.JQL, Fields: fields, MaxResults: min(limit-len(res.Issues), searchPageMax), NextPageToken: token}
		var page searchPage
		if err := c.Do(ctx, http.MethodPost, "/rest/api/3/search/jql", req, &page); err != nil {
			return SearchResult{}, err
		}
		res.Pages++
		room := limit - len(res.Issues)
		res.Issues = append(res.Issues, page.Issues[:min(room, len(page.Issues))]...)
		token = page.NextPageToken
		if token == "" {
			break
		}
	}
	res.NextPageToken = token
	return res, nil
}
