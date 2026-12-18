package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// repoCaller sends one repo.* or session.get call and returns its result.
type repoCaller func(method string, params map[string]any) (json.RawMessage, error)

func runRepo(args []string, getenv func(string) string) error {
	return repoMain(args, getenv, func(m string, p map[string]any) (json.RawMessage, error) {
		return callCIMethod(m, p)
	}, os.Stdout)
}

var errRepoUsage = errors.New("usage: aiman repo attach <owner/name> [--base B] [--session S] | approve <owner/name> --session S | refuse <owner/name> --session S | list [--session S] [--json]")

type repoFlags struct {
	slug, base, session string
	json                bool
}

func parseRepoFlags(args []string, needSlug bool) (repoFlags, error) {
	var f repoFlags
	for i := 0; i < len(args); i++ {
		a := args[i]
		val := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		var err error
		switch {
		case a == "--json":
			f.json = true
		case a == "--base":
			f.base, err = val()
		case a == "--session":
			f.session, err = val()
		case strings.HasPrefix(a, "-"):
			return f, fmt.Errorf("unknown flag %s", a)
		case f.slug == "" && needSlug:
			f.slug = a
		default:
			return f, errRepoUsage
		}
		if err != nil {
			return f, err
		}
	}
	if needSlug && f.slug == "" {
		return f, errRepoUsage
	}
	return f, nil
}

func repoMain(args []string, getenv func(string) string, call repoCaller, stdout io.Writer) error {
	if len(args) == 0 {
		return errRepoUsage
	}
	sub := args[0]
	switch sub {
	case "attach", "approve", "refuse", "list":
	default:
		return errRepoUsage
	}
	f, err := parseRepoFlags(args[1:], sub != "list")
	if err != nil {
		return err
	}
	session := f.session
	if session == "" && sub != "approve" && sub != "refuse" {
		session = getenv("AIMAN_ID")
	}
	if session == "" {
		if sub == "approve" || sub == "refuse" {
			return fmt.Errorf("aiman repo %s needs --session", sub)
		}
		return errors.New("no session: pass --session or run inside a session")
	}
	if sub == "list" {
		return repoList(session, f.json, call, stdout)
	}
	params := map[string]any{"session": session, "repo": f.slug}
	if sub == "attach" && f.base != "" {
		params["base"] = f.base
	}
	raw, err := call("repo."+sub, params)
	if err != nil {
		return err
	}
	if f.json {
		_, err = fmt.Fprintln(stdout, string(raw))
		return err
	}
	var res struct {
		State  string `json:"state"`
		Repo   string `json:"repo"`
		Todo   string `json:"todo"`
		Member struct {
			WorktreePath string `json:"worktree_path"`
		} `json:"member"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	switch res.State {
	case "pending":
		_, err = fmt.Fprintf(stdout, "pending (to-do %s): waiting for the operator\n", res.Todo)
	case "attached":
		_, err = fmt.Fprintf(stdout, "attached %s at %s\n", f.slug, res.Member.WorktreePath)
	default:
		_, err = fmt.Fprintf(stdout, "%s %s\n", res.State, f.slug)
	}
	return err
}

func repoList(session string, asJSON bool, call repoCaller, stdout io.Writer) error {
	raw, err := call("session.get", map[string]any{"id": session})
	if err != nil {
		return err
	}
	if asJSON {
		_, err = fmt.Fprintln(stdout, string(raw))
		return err
	}
	var res struct {
		Session struct {
			RepoName     string `json:"repo_name"`
			WorktreePath string `json:"worktree_path"`
			Repos        []struct {
				Repo         string `json:"repo"`
				WorktreePath string `json:"worktree_path"`
			} `json:"repos"`
		} `json:"session"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	s := res.Session
	if s.RepoName != "" {
		fmt.Fprintf(stdout, "%s\t%s\n", s.RepoName, s.WorktreePath)
	}
	for _, r := range s.Repos {
		fmt.Fprintf(stdout, "%s\t%s\n", r.Repo, r.WorktreePath)
	}
	return nil
}
