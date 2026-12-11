package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"unicode"

	"github.com/bouwerp/aiman/internal/infra/jira"
)

var (
	jiraKeyRe     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*-[0-9]+$`)
	jiraDigitsRe  = regexp.MustCompile(`^[0-9]+$`)
	jiraProjectRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)
)

// jiraArgs is a parsed command line: value flags (repeatable), bool flags
// and positionals. Every command also accepts --raw.
type jiraArgs struct {
	vals  map[string][]string
	bools map[string]bool
	pos   []string
}

func parseJiraArgs(args []string, values []string, bools ...string) (*jiraArgs, error) {
	isVal := map[string]bool{}
	for _, v := range values {
		isVal[v] = true
	}
	isBool := map[string]bool{"raw": true}
	for _, b := range bools {
		isBool[b] = true
	}
	a := &jiraArgs{vals: map[string][]string{}, bools: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "--") {
			a.pos = append(a.pos, arg)
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
		switch {
		case isBool[name]:
			if hasVal {
				return nil, fmt.Errorf("--%s takes no value", name)
			}
			a.bools[name] = true
		case isVal[name]:
			if !hasVal {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("--%s needs a value", name)
				}
				i++
				val = args[i]
			}
			a.vals[name] = append(a.vals[name], val)
		default:
			return nil, fmt.Errorf("unknown flag --%s", name)
		}
	}
	return a, nil
}

func (a *jiraArgs) has(name string) bool { _, ok := a.vals[name]; return ok }

func (a *jiraArgs) str(name string) string {
	v := a.vals[name]
	if len(v) == 0 {
		return ""
	}
	return v[len(v)-1]
}

// maxPos refuses more than n positionals.
func (a *jiraArgs) maxPos(n int) error {
	if len(a.pos) > n {
		return fmt.Errorf("unexpected argument %q", a.pos[n])
	}
	return nil
}

func jiraParams(errOut io.Writer, err error) error {
	return jiraFail(errOut, "jira_params", err.Error())
}

func checkJiraKey(label, s string) error {
	if jiraKeyRe.MatchString(s) || jiraDigitsRe.MatchString(s) {
		return nil
	}
	return fmt.Errorf("%s %q is not an issue key like PROJ-123", label, s)
}

func checkJiraProject(s string) error {
	if jiraProjectRe.MatchString(s) || jiraDigitsRe.MatchString(s) {
		return nil
	}
	return fmt.Errorf("project %q is not a project key", s)
}

// jiraSession is an opened client and the site for issue URLs.
type jiraSession struct {
	c    *jira.Client
	site string
}

func (s *jiraSession) issueURL(key string) string {
	return strings.TrimSuffix(s.site, "/") + "/browse/" + key
}

// openJira loads the auth file and builds a client. With raw, each Jira
// response body is printed compact on its own line.
func openJira(out, errOut io.Writer, raw bool) (*jiraSession, error) {
	_, a, err := loadJiraAuth(errOut)
	if err != nil {
		return nil, err
	}
	c, err := jira.NewClient(a)
	if err != nil {
		return nil, jiraFail(errOut, "jira_unconfigured", err.Error()+"; run aiman jira auth set")
	}
	if raw {
		c.Raw = func(body []byte) {
			var buf bytes.Buffer
			if json.Compact(&buf, body) != nil {
				buf.Reset()
				buf.Write(bytes.TrimSpace(body))
			}
			buf.WriteByte('\n')
			_, _ = out.Write(buf.Bytes())
		}
	}
	return &jiraSession{c: c, site: c.Auth.Site}, nil
}

// jiraReadOut prints the shaped answer unless --raw is set.
func jiraReadOut(out io.Writer, raw bool, v any) error {
	if raw {
		return nil
	}
	return jiraWrite(out, v)
}

// jiraNoRaw refuses --raw on a write.
func jiraNoRaw(a *jiraArgs) error {
	if a.bools["raw"] {
		return errors.New("--raw applies to reads only, not to a write")
	}
	return nil
}

// jiraReadInput reads a file, or stdin for "-".
func jiraReadInput(in io.Reader, path string) ([]byte, error) {
	var r io.Reader
	if path == "-" {
		r = in
	} else {
		f, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s: %v", path, err)
		}
		defer func() { _ = f.Close() }()
		r = f
	}
	data, err := io.ReadAll(io.LimitReader(r, 8<<20+1))
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %v", path, err)
	}
	if len(data) > 8<<20 {
		return nil, fmt.Errorf("%s is over 8 MiB", path)
	}
	return data, nil
}

// jiraDoc builds an ADF body from at most one of the named flags: file
// and text are markdown, adf is a ready document. ok is false when none is
// set.
func jiraDoc(a *jiraArgs, in io.Reader, file, text, adf string) (json.RawMessage, bool, error) {
	var set []string
	for _, n := range []string{file, text, adf} {
		if n != "" && a.has(n) {
			set = append(set, "--"+n)
		}
	}
	if len(set) > 1 {
		return nil, false, fmt.Errorf("%s are alternatives; give one", strings.Join(set, " and "))
	}
	switch {
	case file != "" && a.has(file):
		data, err := jiraReadInput(in, a.str(file))
		if err != nil {
			return nil, false, err
		}
		return jiraMarkdown(string(data))
	case text != "" && a.has(text):
		return jiraMarkdown(a.str(text))
	case adf != "" && a.has(adf):
		data, err := jiraReadInput(in, a.str(adf))
		if err != nil {
			return nil, false, err
		}
		var doc map[string]any
		if json.Unmarshal(data, &doc) != nil || doc["type"] != "doc" {
			return nil, false, errors.New(`--adf must be a JSON object with "type":"doc"`)
		}
		return json.RawMessage(bytes.TrimSpace(data)), true, nil
	}
	return nil, false, nil
}

func jiraMarkdown(md string) (json.RawMessage, bool, error) {
	doc, err := jira.MarkdownToADF(md)
	if err != nil {
		return nil, false, err
	}
	return doc, true, nil
}

// jiraFieldPairs parses --field k=v and k:=JSON values.
func jiraFieldPairs(vals []string) (map[string]any, error) {
	out := map[string]any{}
	for _, f := range vals {
		i := strings.Index(f, "=")
		if i <= 0 {
			return nil, fmt.Errorf("--field %q needs k=v or k:=JSON", f)
		}
		key, val := f[:i], f[i+1:]
		if strings.HasSuffix(key, ":") {
			key = strings.TrimSuffix(key, ":")
			var v any
			if key == "" || json.Unmarshal([]byte(val), &v) != nil {
				return nil, fmt.Errorf("--field %q: the value after := is not JSON", f)
			}
			out[key] = v
			continue
		}
		out[key] = val
	}
	return out, nil
}

// jiraGet fetches path into out.
func jiraGet(ctx context.Context, s *jiraSession, path string, out any) error {
	return s.c.Do(ctx, http.MethodGet, path, nil, out)
}

// jiraValidName reports whether an attachment filename is safe to create.
func jiraValidName(n string) bool {
	if n == "" || n == "." || n == ".." {
		return false
	}
	return !strings.ContainsFunc(n, func(r rune) bool {
		return r == '/' || r == '\\' || r == 0 || unicode.IsControl(r)
	})
}
