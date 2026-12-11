package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bouwerp/aiman/internal/infra/jira"
)

func init() {
	registerJira("search", jiraCommand{run: runJiraSearch, usage: "'<JQL>' [--fields a,b] [--limit N] [--next TOKEN] [--raw]\n\n  search issues with JQL; --fields adds fields to the default five"})
	registerJira("mine", jiraCommand{run: runJiraMine, usage: "[--limit N] [--next TOKEN] [--raw]\n\n  open issues assigned to the token's user"})
	registerJira("issue", jiraCommand{run: runJiraIssue, usage: "[KEY] [--comments] [--raw]\n\n  show an issue as JSON and markdown; KEY defaults to $AIMAN_ISSUE"})
	registerJira("comments", jiraCommand{run: runJiraComments, usage: "KEY [--raw]\n\n  list an issue's comments, oldest first"})
	registerJira("transitions", jiraCommand{run: runJiraTransitions, usage: "KEY [--raw]\n\n  list the transitions available now"})
	registerJira("fields", jiraCommand{run: runJiraFields, usage: "[--project P] [--raw]\n\n  list fields; --project lists the fields of its issue types"})
	registerJira("projects", jiraCommand{run: runJiraProjects, usage: "[--raw]\n\n  list projects"})
	registerJira("types", jiraCommand{run: runJiraTypes, usage: "--project P [--raw]\n\n  list a project's issue types"})
	registerJira("user", jiraCommand{run: runJiraUser, usage: "QUERY [--raw]\n\n  find users by name or email"})
	registerJira("links", jiraCommand{run: runJiraLinks, usage: "KEY [--raw]\n\n  list an issue's links and remote links"})
	registerJira("attach", jiraCommand{run: runJiraAttach, usage: "get KEY [--name N] --out DIR [--raw]\n\n  download an issue's attachments into DIR (never overwrites)"})
}

// Issue shapes.

type jiraIssueIn struct {
	Key    string `json:"key"`
	Fields struct {
		Summary   string                 `json:"summary"`
		Status    *struct{ Name string } `json:"status"`
		IssueType *struct{ Name string } `json:"issuetype"`
		Assignee  *struct {
			DisplayName string `json:"displayName"`
		} `json:"assignee"`
		Updated     string          `json:"updated"`
		Description json.RawMessage `json:"description"`
		Parent      *struct {
			Key    string `json:"key"`
			Fields struct {
				Summary string `json:"summary"`
			} `json:"fields"`
		} `json:"parent"`
		Subtasks []struct {
			Key    string `json:"key"`
			Fields struct {
				Summary string                 `json:"summary"`
				Status  *struct{ Name string } `json:"status"`
			} `json:"fields"`
		} `json:"subtasks"`
		IssueLinks []struct {
			Type struct {
				Name    string `json:"name"`
				Inward  string `json:"inward"`
				Outward string `json:"outward"`
			} `json:"type"`
			InwardIssue  *jiraLinkedIn `json:"inwardIssue"`
			OutwardIssue *jiraLinkedIn `json:"outwardIssue"`
		} `json:"issuelinks"`
		Attachment []struct {
			ID       string `json:"id"`
			Filename string `json:"filename"`
			Size     int64  `json:"size"`
		} `json:"attachment"`
	} `json:"fields"`
}

type jiraLinkedIn struct {
	Key    string `json:"key"`
	Fields struct {
		Summary string                 `json:"summary"`
		Status  *struct{ Name string } `json:"status"`
	} `json:"fields"`
}

type jiraLinkOut struct {
	Type     string `json:"type"`
	Relation string `json:"relation"`
	Key      string `json:"key"`
	Summary  string `json:"summary"`
	Status   string `json:"status"`
}

type jiraRemoteOut struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

type jiraCommentOut struct {
	ID      string `json:"id"`
	Author  string `json:"author"`
	Created string `json:"created"`
	Updated string `json:"updated"`
	Body    string `json:"body"`
}

func nameOf(n *struct{ Name string }) string {
	if n == nil {
		return ""
	}
	return n.Name
}

func (i *jiraIssueIn) assignee() string {
	if i.Fields.Assignee == nil {
		return ""
	}
	return i.Fields.Assignee.DisplayName
}

func (i *jiraIssueIn) links() []jiraLinkOut {
	out := []jiraLinkOut{}
	for _, l := range i.Fields.IssueLinks {
		var o *jiraLinkedIn
		rel := ""
		switch {
		case l.OutwardIssue != nil:
			o, rel = l.OutwardIssue, l.Type.Outward
		case l.InwardIssue != nil:
			o, rel = l.InwardIssue, l.Type.Inward
		default:
			continue
		}
		out = append(out, jiraLinkOut{Type: l.Type.Name, Relation: rel, Key: o.Key, Summary: o.Fields.Summary, Status: nameOf(o.Fields.Status)})
	}
	return out
}

func jiraRemoteLinks(ctx context.Context, s *jiraSession, key string) ([]jiraRemoteOut, error) {
	var raw []struct {
		Object struct {
			Title string `json:"title"`
			URL   string `json:"url"`
		} `json:"object"`
	}
	if err := jiraGet(ctx, s, "/rest/api/3/issue/"+key+"/remotelink", &raw); err != nil {
		return nil, err
	}
	out := []jiraRemoteOut{}
	for _, r := range raw {
		out = append(out, jiraRemoteOut{Title: r.Object.Title, URL: r.Object.URL})
	}
	return out, nil
}

func jiraComments(ctx context.Context, s *jiraSession, key string) ([]jiraCommentOut, error) {
	out := []jiraCommentOut{}
	for start := 0; ; {
		var page struct {
			Total    int `json:"total"`
			Comments []struct {
				ID     string `json:"id"`
				Author struct {
					DisplayName string `json:"displayName"`
				} `json:"author"`
				Created string          `json:"created"`
				Updated string          `json:"updated"`
				Body    json.RawMessage `json:"body"`
			} `json:"comments"`
		}
		path := fmt.Sprintf("/rest/api/3/issue/%s/comment?orderBy=created&startAt=%d&maxResults=100", key, start)
		if err := jiraGet(ctx, s, path, &page); err != nil {
			return nil, err
		}
		for _, c := range page.Comments {
			out = append(out, jiraCommentOut{ID: c.ID, Author: c.Author.DisplayName, Created: c.Created, Updated: c.Updated, Body: jira.ADFToMarkdown(c.Body)})
		}
		start += len(page.Comments)
		if len(page.Comments) == 0 || start >= page.Total {
			return out, nil
		}
	}
}

// search and mine

func shapeSearch(res jira.SearchResult, extra []string) map[string]any {
	issues := []map[string]any{}
	for _, raw := range res.Issues {
		var is jiraIssueIn
		_ = json.Unmarshal(raw, &is)
		m := map[string]any{
			"key": is.Key, "summary": is.Fields.Summary, "status": nameOf(is.Fields.Status),
			"type": nameOf(is.Fields.IssueType), "assignee": is.assignee(), "updated": is.Fields.Updated,
		}
		if len(extra) > 0 {
			var all struct {
				Fields map[string]json.RawMessage `json:"fields"`
			}
			_ = json.Unmarshal(raw, &all)
			f := map[string]any{}
			for _, n := range extra {
				if v, ok := all.Fields[n]; ok {
					f[n] = v
				} else {
					f[n] = nil
				}
			}
			m["fields"] = f
		}
		issues = append(issues, m)
	}
	out := map[string]any{"issues": issues}
	if res.NextPageToken != "" {
		out["next_page_token"] = res.NextPageToken
	}
	return out
}

func jiraSearchCommon(ctx context.Context, args []string, out, errOut io.Writer, jql string, a *jiraArgs) error {
	limit := 0
	if a.has("limit") {
		n, err := strconv.Atoi(a.str("limit"))
		if err != nil || n <= 0 {
			return jiraFail(errOut, "jira_params", "--limit takes a positive number")
		}
		limit = n
	}
	var extra []string
	fields := []string{"summary", "status", "issuetype", "assignee", "updated"}
	for _, f := range strings.Split(a.str("fields"), ",") {
		if f = strings.TrimSpace(f); f != "" {
			extra = append(extra, f)
			if !contains(fields, f) {
				fields = append(fields, f)
			}
		}
	}
	s, err := openJira(out, errOut, a.bools["raw"])
	if err != nil {
		return err
	}
	res, err := s.c.Search(ctx, jira.SearchOptions{JQL: jql, Fields: fields, Limit: limit, NextPageToken: a.str("next")})
	if err != nil {
		return jiraAPI(errOut, err)
	}
	return jiraReadOut(out, a.bools["raw"], shapeSearch(res, extra))
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func runJiraSearch(ctx context.Context, args []string, _ io.Reader, out, errOut io.Writer) error {
	a, err := parseJiraArgs(args, []string{"fields", "limit", "next"})
	if err == nil {
		err = a.maxPos(1)
	}
	if err != nil {
		return jiraParams(errOut, err)
	}
	if len(a.pos) == 0 || strings.TrimSpace(a.pos[0]) == "" {
		return jiraFail(errOut, "jira_params", "search needs a JQL query")
	}
	return jiraSearchCommon(ctx, args, out, errOut, a.pos[0], a)
}

func runJiraMine(ctx context.Context, args []string, _ io.Reader, out, errOut io.Writer) error {
	a, err := parseJiraArgs(args, []string{"fields", "limit", "next"})
	if err == nil {
		err = a.maxPos(0)
	}
	if err != nil {
		return jiraParams(errOut, err)
	}
	return jiraSearchCommon(ctx, args, out, errOut, "assignee = currentUser() AND statusCategory != Done ORDER BY updated DESC", a)
}

// issue, comments, links

const jiraIssueFields = "?fields=summary,status,issuetype,assignee,updated,description,parent,subtasks,issuelinks"

func runJiraIssue(ctx context.Context, args []string, _ io.Reader, out, errOut io.Writer) error {
	a, err := parseJiraArgs(args, nil, "comments")
	if err == nil {
		err = a.maxPos(1)
	}
	if err != nil {
		return jiraParams(errOut, err)
	}
	key := os.Getenv("AIMAN_ISSUE")
	if len(a.pos) == 1 {
		key = a.pos[0]
	} else if key == "" {
		return jiraFail(errOut, "jira_params", "issue needs a KEY or $AIMAN_ISSUE")
	}
	if err := checkJiraKey("issue", key); err != nil {
		return jiraParams(errOut, err)
	}
	s, err := openJira(out, errOut, a.bools["raw"])
	if err != nil {
		return err
	}
	var is jiraIssueIn
	if err := jiraGet(ctx, s, "/rest/api/3/issue/"+key+jiraIssueFields, &is); err != nil {
		return jiraAPI(errOut, err)
	}
	remote, err := jiraRemoteLinks(ctx, s, key)
	if err != nil {
		return jiraAPI(errOut, err)
	}
	var comments []jiraCommentOut
	if a.bools["comments"] {
		if comments, err = jiraComments(ctx, s, key); err != nil {
			return jiraAPI(errOut, err)
		}
	}
	desc := jira.ADFToMarkdown(is.Fields.Description)
	subtasks := []map[string]string{}
	for _, st := range is.Fields.Subtasks {
		subtasks = append(subtasks, map[string]string{"key": st.Key, "summary": st.Fields.Summary, "status": nameOf(st.Fields.Status)})
	}
	var parent any
	if is.Fields.Parent != nil {
		parent = map[string]string{"key": is.Fields.Parent.Key, "summary": is.Fields.Parent.Fields.Summary}
	}
	links := is.links()
	res := map[string]any{
		"key": key, "url": s.issueURL(key), "summary": is.Fields.Summary, "status": nameOf(is.Fields.Status),
		"type": nameOf(is.Fields.IssueType), "assignee": is.assignee(), "description": desc,
		"parent": parent, "subtasks": subtasks, "links": links, "remote_links": remote,
	}
	if a.bools["comments"] {
		if comments == nil {
			comments = []jiraCommentOut{}
		}
		res["comments"] = comments
	}
	res["markdown"] = jiraIssueMarkdown(key, s.issueURL(key), &is, desc, subtasks, links, remote, comments)
	return jiraReadOut(out, a.bools["raw"], res)
}

func jiraIssueMarkdown(key, u string, is *jiraIssueIn, desc string, subtasks []map[string]string, links []jiraLinkOut, remote []jiraRemoteOut, comments []jiraCommentOut) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s: %s\n\n", key, is.Fields.Summary)
	fmt.Fprintf(&b, "- URL: %s\n- Status: %s\n- Type: %s\n- Assignee: %s\n", u, nameOf(is.Fields.Status), nameOf(is.Fields.IssueType), is.assignee())
	if p := is.Fields.Parent; p != nil {
		fmt.Fprintf(&b, "- Parent: %s %s\n", p.Key, p.Fields.Summary)
	}
	if desc != "" {
		fmt.Fprintf(&b, "\n## Description\n\n%s\n", desc)
	}
	if len(subtasks) > 0 {
		b.WriteString("\n## Subtasks\n\n")
		for _, s := range subtasks {
			fmt.Fprintf(&b, "- %s %s [%s]\n", s["key"], s["summary"], s["status"])
		}
	}
	if len(links) > 0 {
		b.WriteString("\n## Links\n\n")
		for _, l := range links {
			fmt.Fprintf(&b, "- %s %s %s [%s]\n", l.Relation, l.Key, l.Summary, l.Status)
		}
	}
	if len(remote) > 0 {
		b.WriteString("\n## Remote links\n\n")
		for _, r := range remote {
			fmt.Fprintf(&b, "- [%s](%s)\n", r.Title, r.URL)
		}
	}
	if len(comments) > 0 {
		b.WriteString("\n## Comments\n")
		for _, c := range comments {
			fmt.Fprintf(&b, "\n### %s, %s\n\n%s\n", c.Author, c.Created, c.Body)
		}
	}
	return b.String()
}

// keyArg parses a command that takes one KEY.
func keyArg(args []string, errOut io.Writer, values []string) (*jiraArgs, string, error) {
	a, err := parseJiraArgs(args, values)
	if err == nil {
		err = a.maxPos(1)
	}
	if err == nil && len(a.pos) == 0 {
		err = fmt.Errorf("missing KEY")
	}
	if err == nil {
		err = checkJiraKey("issue", a.pos[0])
	}
	if err != nil {
		return nil, "", jiraParams(errOut, err)
	}
	return a, a.pos[0], nil
}

func runJiraComments(ctx context.Context, args []string, _ io.Reader, out, errOut io.Writer) error {
	a, key, err := keyArg(args, errOut, nil)
	if err != nil {
		return err
	}
	s, err := openJira(out, errOut, a.bools["raw"])
	if err != nil {
		return err
	}
	cs, err := jiraComments(ctx, s, key)
	if err != nil {
		return jiraAPI(errOut, err)
	}
	return jiraReadOut(out, a.bools["raw"], map[string]any{"key": key, "comments": cs})
}

func runJiraLinks(ctx context.Context, args []string, _ io.Reader, out, errOut io.Writer) error {
	a, key, err := keyArg(args, errOut, nil)
	if err != nil {
		return err
	}
	s, err := openJira(out, errOut, a.bools["raw"])
	if err != nil {
		return err
	}
	var is jiraIssueIn
	if err := jiraGet(ctx, s, "/rest/api/3/issue/"+key+jiraIssueFields, &is); err != nil {
		return jiraAPI(errOut, err)
	}
	remote, err := jiraRemoteLinks(ctx, s, key)
	if err != nil {
		return jiraAPI(errOut, err)
	}
	return jiraReadOut(out, a.bools["raw"], map[string]any{"key": key, "links": is.links(), "remote_links": remote})
}

func runJiraTransitions(ctx context.Context, args []string, _ io.Reader, out, errOut io.Writer) error {
	a, key, err := keyArg(args, errOut, nil)
	if err != nil {
		return err
	}
	s, err := openJira(out, errOut, a.bools["raw"])
	if err != nil {
		return err
	}
	trs, err := jiraTransitions(ctx, s, key)
	if err != nil {
		return jiraAPI(errOut, err)
	}
	return jiraReadOut(out, a.bools["raw"], map[string]any{"key": key, "transitions": trs})
}

type jiraTransitionOut struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	To   string `json:"to"`
}

func jiraTransitions(ctx context.Context, s *jiraSession, key string) ([]jiraTransitionOut, error) {
	var res struct {
		Transitions []struct {
			ID   string                 `json:"id"`
			Name string                 `json:"name"`
			To   *struct{ Name string } `json:"to"`
		} `json:"transitions"`
	}
	if err := jiraGet(ctx, s, "/rest/api/3/issue/"+key+"/transitions", &res); err != nil {
		return nil, err
	}
	out := []jiraTransitionOut{}
	for _, t := range res.Transitions {
		out = append(out, jiraTransitionOut{ID: t.ID, Name: t.Name, To: nameOf(t.To)})
	}
	return out, nil
}

// fields, projects, types, user

type jiraMetaField struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Custom bool   `json:"custom"`
}

type jiraTypeIn struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Subtask bool   `json:"subtask"`
}

func runJiraFields(ctx context.Context, args []string, _ io.Reader, out, errOut io.Writer) error {
	a, err := parseJiraArgs(args, []string{"project"})
	if err == nil {
		err = a.maxPos(0)
	}
	if err == nil && a.has("project") {
		err = checkJiraProject(a.str("project"))
	}
	if err != nil {
		return jiraParams(errOut, err)
	}
	s, err := openJira(out, errOut, a.bools["raw"])
	if err != nil {
		return err
	}
	raw := a.bools["raw"]
	if !a.has("project") {
		var list []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Custom bool   `json:"custom"`
			Schema struct {
				Type string `json:"type"`
			} `json:"schema"`
		}
		if err := jiraGet(ctx, s, "/rest/api/3/field", &list); err != nil {
			return jiraAPI(errOut, err)
		}
		fs := []jiraMetaField{}
		for _, f := range list {
			fs = append(fs, jiraMetaField{ID: f.ID, Name: f.Name, Type: f.Schema.Type, Custom: f.Custom})
		}
		return jiraReadOut(out, raw, map[string]any{"fields": fs})
	}
	project := a.str("project")
	types, err := jiraProjectTypes(ctx, s, project)
	if err != nil {
		return jiraAPI(errOut, err)
	}
	type entry struct {
		jiraMetaField
		Types []string `json:"types"`
	}
	var order []string
	byID := map[string]*entry{}
	for _, t := range types {
		for start := 0; ; {
			var page struct {
				Total   int               `json:"total"`
				Fields  []jiraCreateField `json:"fields"`
				Results []jiraCreateField `json:"results"`
			}
			path := fmt.Sprintf("/rest/api/3/issue/createmeta/%s/issuetypes/%s?startAt=%d&maxResults=50", project, url.PathEscape(t.ID), start)
			if err := jiraGet(ctx, s, path, &page); err != nil {
				return jiraAPI(errOut, err)
			}
			items := page.Fields
			if len(items) == 0 {
				items = page.Results
			}
			for _, f := range items {
				e := byID[f.FieldID]
				if e == nil {
					e = &entry{jiraMetaField: jiraMetaField{ID: f.FieldID, Name: f.Name, Type: f.Schema.Type,
						Custom: strings.HasPrefix(f.FieldID, "customfield_") || f.Schema.Custom != ""}, Types: []string{}}
					byID[f.FieldID] = e
					order = append(order, f.FieldID)
				}
				e.Types = append(e.Types, t.Name)
			}
			start += len(items)
			if len(items) == 0 || start >= page.Total {
				break
			}
		}
	}
	fs := []*entry{}
	for _, id := range order {
		fs = append(fs, byID[id])
	}
	return jiraReadOut(out, raw, map[string]any{"project": project, "fields": fs})
}

type jiraCreateField struct {
	FieldID string `json:"fieldId"`
	Name    string `json:"name"`
	Schema  struct {
		Type   string `json:"type"`
		Custom string `json:"custom"`
	} `json:"schema"`
}

func jiraProjectTypes(ctx context.Context, s *jiraSession, project string) ([]jiraTypeIn, error) {
	out := []jiraTypeIn{}
	for start := 0; ; {
		var page struct {
			Total      int          `json:"total"`
			IssueTypes []jiraTypeIn `json:"issueTypes"`
			Values     []jiraTypeIn `json:"values"`
		}
		path := fmt.Sprintf("/rest/api/3/issue/createmeta/%s/issuetypes?startAt=%d&maxResults=50", project, start)
		if err := jiraGet(ctx, s, path, &page); err != nil {
			return nil, err
		}
		items := page.IssueTypes
		if len(items) == 0 {
			items = page.Values
		}
		out = append(out, items...)
		start += len(items)
		if len(items) == 0 || start >= page.Total {
			return out, nil
		}
	}
}

func runJiraTypes(ctx context.Context, args []string, _ io.Reader, out, errOut io.Writer) error {
	a, err := parseJiraArgs(args, []string{"project"})
	if err == nil {
		err = a.maxPos(0)
	}
	if err == nil && a.str("project") == "" {
		err = fmt.Errorf("types needs --project")
	}
	if err == nil {
		err = checkJiraProject(a.str("project"))
	}
	if err != nil {
		return jiraParams(errOut, err)
	}
	s, err := openJira(out, errOut, a.bools["raw"])
	if err != nil {
		return err
	}
	ts, err := jiraProjectTypes(ctx, s, a.str("project"))
	if err != nil {
		return jiraAPI(errOut, err)
	}
	return jiraReadOut(out, a.bools["raw"], map[string]any{"project": a.str("project"), "types": ts})
}

func runJiraProjects(ctx context.Context, args []string, _ io.Reader, out, errOut io.Writer) error {
	a, err := parseJiraArgs(args, nil)
	if err == nil {
		err = a.maxPos(0)
	}
	if err != nil {
		return jiraParams(errOut, err)
	}
	s, err := openJira(out, errOut, a.bools["raw"])
	if err != nil {
		return err
	}
	type project struct {
		ID   string `json:"id"`
		Key  string `json:"key"`
		Name string `json:"name"`
	}
	all := []project{}
	for start := 0; ; {
		var page struct {
			IsLast bool      `json:"isLast"`
			Values []project `json:"values"`
		}
		if err := jiraGet(ctx, s, fmt.Sprintf("/rest/api/3/project/search?startAt=%d&maxResults=50", start), &page); err != nil {
			return jiraAPI(errOut, err)
		}
		all = append(all, page.Values...)
		start += len(page.Values)
		if page.IsLast || len(page.Values) == 0 {
			break
		}
	}
	return jiraReadOut(out, a.bools["raw"], map[string]any{"projects": all})
}

func runJiraUser(ctx context.Context, args []string, _ io.Reader, out, errOut io.Writer) error {
	a, err := parseJiraArgs(args, nil)
	if err == nil {
		err = a.maxPos(1)
	}
	if err == nil && (len(a.pos) == 0 || strings.TrimSpace(a.pos[0]) == "") {
		err = fmt.Errorf("user needs a QUERY")
	}
	if err != nil {
		return jiraParams(errOut, err)
	}
	s, err := openJira(out, errOut, a.bools["raw"])
	if err != nil {
		return err
	}
	var list []struct {
		AccountID   string `json:"accountId"`
		DisplayName string `json:"displayName"`
		Active      bool   `json:"active"`
		Email       string `json:"emailAddress"`
	}
	if err := jiraGet(ctx, s, "/rest/api/3/user/search?query="+url.QueryEscape(a.pos[0]), &list); err != nil {
		return jiraAPI(errOut, err)
	}
	type user struct {
		AccountID string `json:"account_id"`
		Name      string `json:"name"`
		Active    bool   `json:"active"`
		Email     string `json:"email,omitempty"`
	}
	users := []user{}
	for _, u := range list {
		users = append(users, user{u.AccountID, u.DisplayName, u.Active, u.Email})
	}
	return jiraReadOut(out, a.bools["raw"], map[string]any{"users": users})
}

// attach get

const jiraAttachMax = 100 << 20

func runJiraAttach(ctx context.Context, args []string, _ io.Reader, out, errOut io.Writer) error {
	if len(args) == 0 || args[0] != "get" {
		return jiraFail(errOut, "jira_params", "attach takes the subcommand get")
	}
	a, key, err := keyArg(args[1:], errOut, []string{"name", "out"})
	if err != nil {
		return err
	}
	dir := a.str("out")
	if dir == "" {
		return jiraFail(errOut, "jira_params", "attach get needs --out DIR")
	}
	s, err := openJira(out, errOut, a.bools["raw"])
	if err != nil {
		return err
	}
	var is jiraIssueIn
	if err := jiraGet(ctx, s, "/rest/api/3/issue/"+key+"?fields=attachment", &is); err != nil {
		return jiraAPI(errOut, err)
	}
	atts := is.Fields.Attachment
	if a.has("name") {
		var sel []int
		var names []string
		for i, at := range atts {
			names = append(names, strconv.Quote(at.Filename))
			if at.Filename == a.str("name") {
				sel = append(sel, i)
			}
		}
		if len(sel) == 0 {
			return jiraFail(errOut, "jira_params", fmt.Sprintf("no attachment named %q; attachments: %s", a.str("name"), strings.Join(names, ", ")))
		}
		kept := atts[:0:0]
		for _, i := range sel {
			kept = append(kept, atts[i])
		}
		atts = kept
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return jiraFail(errOut, "jira_params", "cannot create "+dir+": "+err.Error())
	}
	type fileOut struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Path string `json:"path"`
		Size int64  `json:"size"`
	}
	type refusedOut struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Reason string `json:"reason"`
	}
	files, refused := []fileOut{}, []refusedOut{}
	for _, at := range atts {
		refuse := func(reason string) { refused = append(refused, refusedOut{at.ID, at.Filename, reason}) }
		if !jiraValidName(at.Filename) {
			refuse("unsafe file name")
			continue
		}
		if at.Size > jiraAttachMax {
			refuse("larger than 100 MiB")
			continue
		}
		if !jiraDigitsRe.MatchString(at.ID) {
			refuse("unusable attachment id")
			continue
		}
		path := filepath.Join(dir, at.Filename)
		if _, err := os.Lstat(path); err == nil {
			refuse("file exists")
			continue
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			refuse("cannot create file: " + err.Error())
			continue
		}
		n, derr := s.c.Download(ctx, "/rest/api/3/attachment/content/"+at.ID, jiraAttachMax, f)
		_ = f.Close()
		if derr != nil {
			_ = os.Remove(path)
			if derr == jira.ErrTooLarge {
				refuse("larger than 100 MiB")
				continue
			}
			return jiraAPI(errOut, derr)
		}
		files = append(files, fileOut{at.ID, at.Filename, path, n})
	}
	return jiraReadOut(out, a.bools["raw"], map[string]any{"key": key, "dir": dir, "files": files, "refused": refused})
}
