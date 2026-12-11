package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

func jiraIsWrite([]string) bool { return true }

func init() {
	registerJira("create", jiraCommand{run: runJiraCreate, write: jiraIsWrite, usage: "--project P --type T --summary S [--file F | --adf F] [--parent K] [--field k=v | k:=JSON]…\n\n  create an issue; --file is markdown (- reads stdin), --adf a ready ADF document"})
	registerJira("edit", jiraCommand{run: runJiraEdit, write: jiraIsWrite, usage: "KEY [--summary S] [--file F | --adf F] [--field k=v | k:=JSON]… [--labels +a,-b]\n\n  change only the named fields"})
	registerJira("comment", jiraCommand{run: runJiraComment, write: jiraIsWrite, usage: "KEY (--file F | --text T | --adf F)\n\n  add a comment"})
	registerJira("transition", jiraCommand{run: runJiraTransition, write: jiraIsWrite, usage: "KEY <name|id> [--comment-file F]\n\n  move an issue; the argument is a transition id, name or target status"})
	registerJira("assign", jiraCommand{run: runJiraAssign, write: jiraIsWrite, usage: "KEY <accountId|me|none>\n\n  set the assignee"})
	registerJira("link", jiraCommand{run: runJiraLink, write: jiraIsWrite, usage: "KEY --to K --type T\n\n  link issues so Jira shows \"KEY <T's outward text> K\" (link A --to B --type Blocks: A blocks B)"})
	registerJira("worklog", jiraCommand{run: runJiraWorklog, write: jiraIsWrite, usage: "KEY --time D [--comment T]\n\n  log work; D is like 1h30m, 45m or 1d4h (units w d h m, in that order)"})
}

// writeArgs parses a write and refuses --raw.
func writeArgs(args []string, values []string) (*jiraArgs, error) {
	a, err := parseJiraArgs(args, values)
	if err == nil {
		err = jiraNoRaw(a)
	}
	return a, err
}

// writeKey is writeArgs plus the KEY positional; more positionals are allowed up to max.
func writeKey(args []string, values []string, max int) (*jiraArgs, string, error) {
	a, err := writeArgs(args, values)
	if err == nil {
		err = a.maxPos(max)
	}
	if err == nil && len(a.pos) == 0 {
		err = fmt.Errorf("missing KEY")
	}
	if err == nil {
		err = checkJiraKey("issue", a.pos[0])
	}
	if err != nil {
		return nil, "", err
	}
	return a, a.pos[0], nil
}

func runJiraCreate(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	a, err := writeArgs(args, []string{"project", "type", "summary", "file", "adf", "parent", "field"})
	if err == nil {
		err = a.maxPos(0)
	}
	if err != nil {
		return jiraParams(errOut, err)
	}
	project, typ, summary := a.str("project"), a.str("type"), a.str("summary")
	if project == "" || typ == "" || strings.TrimSpace(summary) == "" {
		return jiraFail(errOut, "jira_params", "create needs --project, --type and --summary")
	}
	if err := checkJiraProject(project); err != nil {
		return jiraParams(errOut, err)
	}
	if a.has("parent") {
		if err := checkJiraKey("--parent", a.str("parent")); err != nil {
			return jiraParams(errOut, err)
		}
	}
	extra, err := jiraFieldPairs(a.vals["field"])
	if err != nil {
		return jiraParams(errOut, err)
	}
	doc, ok, err := jiraDoc(a, in, "file", "", "adf")
	if err != nil {
		return jiraParams(errOut, err)
	}
	fields := map[string]any{"project": map[string]string{"key": project}, "summary": summary}
	if jiraDigitsRe.MatchString(typ) {
		fields["issuetype"] = map[string]string{"id": typ}
	} else {
		fields["issuetype"] = map[string]string{"name": typ}
	}
	if ok {
		fields["description"] = doc
	}
	if a.has("parent") {
		fields["parent"] = map[string]string{"key": a.str("parent")}
	}
	for k, v := range extra {
		fields[k] = v
	}
	s, err := openJira(out, errOut, false)
	if err != nil {
		return err
	}
	var res struct{ ID, Key string }
	if err := s.c.Do(ctx, http.MethodPost, "/rest/api/3/issue", map[string]any{"fields": fields}, &res); err != nil {
		return jiraAPI(errOut, err)
	}
	return jiraWrite(out, map[string]any{"key": res.Key, "id": res.ID, "url": s.issueURL(res.Key)})
}

func runJiraEdit(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	a, key, err := writeKey(args, []string{"summary", "file", "adf", "field", "labels"}, 1)
	if err != nil {
		return jiraParams(errOut, err)
	}
	fields := map[string]any{}
	if a.has("summary") {
		if strings.TrimSpace(a.str("summary")) == "" {
			return jiraFail(errOut, "jira_params", "--summary is empty")
		}
		fields["summary"] = a.str("summary")
	}
	doc, ok, err := jiraDoc(a, in, "file", "", "adf")
	if err != nil {
		return jiraParams(errOut, err)
	}
	if ok {
		fields["description"] = doc
	}
	extra, err := jiraFieldPairs(a.vals["field"])
	if err != nil {
		return jiraParams(errOut, err)
	}
	for k, v := range extra {
		fields[k] = v
	}
	body := map[string]any{}
	if a.has("labels") {
		var ops []map[string]string
		for _, l := range strings.Split(a.str("labels"), ",") {
			l = strings.TrimSpace(l)
			if len(l) < 2 || (l[0] != '+' && l[0] != '-') {
				return jiraFail(errOut, "jira_params", fmt.Sprintf("--labels entry %q must be +label or -label", l))
			}
			op := "add"
			if l[0] == '-' {
				op = "remove"
			}
			ops = append(ops, map[string]string{op: l[1:]})
		}
		body["update"] = map[string]any{"labels": ops}
	}
	if len(fields) > 0 {
		body["fields"] = fields
	}
	if len(body) == 0 {
		return jiraFail(errOut, "jira_params", "edit needs something to change")
	}
	s, err := openJira(out, errOut, false)
	if err != nil {
		return err
	}
	if err := s.c.Do(ctx, http.MethodPut, "/rest/api/3/issue/"+key, body, nil); err != nil {
		return jiraAPI(errOut, err)
	}
	names := []string{}
	for k := range fields {
		names = append(names, k)
	}
	sort.Strings(names)
	return jiraWrite(out, map[string]any{"ok": true, "key": key, "fields": names})
}

func runJiraComment(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	a, key, err := writeKey(args, []string{"file", "text", "adf"}, 1)
	if err != nil {
		return jiraParams(errOut, err)
	}
	doc, ok, err := jiraDoc(a, in, "file", "text", "adf")
	if err == nil && !ok {
		err = fmt.Errorf("comment needs one of --file, --text or --adf")
	}
	if err != nil {
		return jiraParams(errOut, err)
	}
	s, err := openJira(out, errOut, false)
	if err != nil {
		return err
	}
	var res struct{ ID string }
	if err := s.c.Do(ctx, http.MethodPost, "/rest/api/3/issue/"+key+"/comment", map[string]any{"body": doc}, &res); err != nil {
		return jiraAPI(errOut, err)
	}
	return jiraWrite(out, map[string]any{"ok": true, "key": key, "id": res.ID, "url": s.issueURL(key) + "?focusedCommentId=" + res.ID})
}

// matchTransition applies the matching order: id, name, target status.
func matchTransition(trs []jiraTransitionOut, arg string) (jiraTransitionOut, error) {
	steps := []func(t jiraTransitionOut) bool{
		func(t jiraTransitionOut) bool { return jiraDigitsRe.MatchString(arg) && t.ID == arg },
		func(t jiraTransitionOut) bool { return strings.EqualFold(t.Name, arg) },
		func(t jiraTransitionOut) bool { return strings.EqualFold(t.To, arg) },
	}
	for _, step := range steps {
		var m []jiraTransitionOut
		for _, t := range trs {
			if step(t) {
				m = append(m, t)
			}
		}
		switch {
		case len(m) == 1:
			return m[0], nil
		case len(m) > 1:
			return jiraTransitionOut{}, fmt.Errorf("%q matches several transitions: %s", arg, jiraTransitionList(m))
		}
	}
	return jiraTransitionOut{}, fmt.Errorf("no transition matches %q; available: %s", arg, jiraTransitionList(trs))
}

func jiraTransitionList(trs []jiraTransitionOut) string {
	parts := make([]string, len(trs))
	for i, t := range trs {
		parts[i] = fmt.Sprintf("%s (%s) → %s", t.Name, t.ID, t.To)
	}
	return strings.Join(parts, "; ")
}

func runJiraTransition(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	a, key, err := writeKey(args, []string{"comment-file"}, 2)
	if err == nil && len(a.pos) < 2 {
		err = fmt.Errorf("transition needs a name or id")
	}
	var doc json.RawMessage
	var hasDoc bool
	if err == nil && a.has("comment-file") {
		doc, hasDoc, err = jiraDoc(a, in, "comment-file", "", "")
	}
	if err != nil {
		return jiraParams(errOut, err)
	}
	s, err := openJira(out, errOut, false)
	if err != nil {
		return err
	}
	trs, err := jiraTransitions(ctx, s, key)
	if err != nil {
		return jiraAPI(errOut, err)
	}
	t, err := matchTransition(trs, a.pos[1])
	if err != nil {
		return jiraParams(errOut, err)
	}
	body := map[string]any{"transition": map[string]string{"id": t.ID}}
	if hasDoc {
		body["update"] = map[string]any{"comment": []map[string]any{{"add": map[string]any{"body": doc}}}}
	}
	if err := s.c.Do(ctx, http.MethodPost, "/rest/api/3/issue/"+key+"/transitions", body, nil); err != nil {
		return jiraAPI(errOut, err)
	}
	return jiraWrite(out, map[string]any{"ok": true, "key": key, "transition": t})
}

func runJiraAssign(ctx context.Context, args []string, _ io.Reader, out, errOut io.Writer) error {
	a, key, err := writeKey(args, nil, 2)
	if err == nil && len(a.pos) < 2 {
		err = fmt.Errorf("assign needs an account id, me or none")
	}
	if err != nil {
		return jiraParams(errOut, err)
	}
	s, err := openJira(out, errOut, false)
	if err != nil {
		return err
	}
	var id any
	switch who := a.pos[1]; {
	case strings.EqualFold(who, "none"):
	case strings.EqualFold(who, "me"):
		u, err := s.c.Myself(ctx)
		if err != nil {
			return jiraAPI(errOut, err)
		}
		id = u.AccountID
	default:
		id = who
	}
	if err := s.c.Do(ctx, http.MethodPut, "/rest/api/3/issue/"+key+"/assignee", map[string]any{"accountId": id}, nil); err != nil {
		return jiraAPI(errOut, err)
	}
	return jiraWrite(out, map[string]any{"ok": true, "key": key, "account_id": id})
}

func runJiraLink(ctx context.Context, args []string, _ io.Reader, out, errOut io.Writer) error {
	a, key, err := writeKey(args, []string{"to", "type"}, 1)
	if err == nil && (a.str("to") == "" || strings.TrimSpace(a.str("type")) == "") {
		err = fmt.Errorf("link needs --to and --type")
	}
	if err == nil {
		err = checkJiraKey("--to", a.str("to"))
	}
	if err != nil {
		return jiraParams(errOut, err)
	}
	s, err := openJira(out, errOut, false)
	if err != nil {
		return err
	}
	// "KEY <outward text> TO": Jira's docs name the outward issue as the one
	// carrying the outward relationship ("blocks"), so KEY is outwardIssue.
	body := map[string]any{
		"type":         map[string]string{"name": a.str("type")},
		"outwardIssue": map[string]string{"key": key},
		"inwardIssue":  map[string]string{"key": a.str("to")},
	}
	if err := s.c.Do(ctx, http.MethodPost, "/rest/api/3/issueLink", body, nil); err != nil {
		return jiraAPI(errOut, err)
	}
	return jiraWrite(out, map[string]any{"ok": true, "key": key, "to": a.str("to"), "type": a.str("type")})
}

var jiraTimeRe = regexp.MustCompile(`^(?:([0-9]+)w)?(?:([0-9]+)d)?(?:([0-9]+)h)?(?:([0-9]+)m)?$`)

// parseJiraTime turns 1h30m into Jira's "1h 30m".
func parseJiraTime(s string) (string, error) {
	m := jiraTimeRe.FindStringSubmatch(s)
	if s == "" || m == nil {
		return "", fmt.Errorf("--time %q: use units w, d, h, m in that order, like 1h30m", s)
	}
	var parts []string
	for i, u := range []string{"w", "d", "h", "m"} {
		if m[i+1] == "" {
			continue
		}
		if strings.Trim(m[i+1], "0") == "" {
			return "", fmt.Errorf("--time %q: each unit must be positive", s)
		}
		parts = append(parts, m[i+1]+u)
	}
	return strings.Join(parts, " "), nil
}

func runJiraWorklog(ctx context.Context, args []string, _ io.Reader, out, errOut io.Writer) error {
	a, key, err := writeKey(args, []string{"time", "comment"}, 1)
	var spent string
	if err == nil {
		spent, err = parseJiraTime(a.str("time"))
	}
	var doc json.RawMessage
	var hasDoc bool
	if err == nil && a.has("comment") {
		doc, hasDoc, err = jiraMarkdown(a.str("comment"))
	}
	if err != nil {
		return jiraParams(errOut, err)
	}
	s, err := openJira(out, errOut, false)
	if err != nil {
		return err
	}
	body := map[string]any{"timeSpent": spent}
	if hasDoc {
		body["comment"] = doc
	}
	var res struct{ ID string }
	if err := s.c.Do(ctx, http.MethodPost, "/rest/api/3/issue/"+key+"/worklog", body, &res); err != nil {
		return jiraAPI(errOut, err)
	}
	return jiraWrite(out, map[string]any{"ok": true, "key": key, "id": res.ID, "time_spent": spent})
}
