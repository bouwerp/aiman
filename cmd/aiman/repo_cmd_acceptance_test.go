//go:build acceptance_ra4

// Acceptance tests for repo-attach P4 (docs/specs/repo-attach.md §9). Do not edit: the piece's child must make them pass.

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

type repoCall struct {
	method string
	params map[string]any
}

func repoCallerOf(answer string, calls *[]repoCall) repoCaller {
	return func(method string, params map[string]any) (json.RawMessage, error) {
		*calls = append(*calls, repoCall{method, params})
		return json.RawMessage(answer), nil
	}
}

func TestRepoCmdAttachFromSession(t *testing.T) {
	var calls []repoCall
	var out bytes.Buffer
	env := hookEnv(map[string]string{"AIMAN_ID": "s1"})
	err := repoMain([]string{"attach", "o/b", "--base", "develop"}, env,
		repoCallerOf(`{"type":"repo_attach","state":"pending","session":"s1","repo":"o/b","todo":"t7"}`, &calls), &out)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].method != "repo.attach" || calls[0].params["session"] != "s1" ||
		calls[0].params["repo"] != "o/b" || calls[0].params["base"] != "develop" {
		t.Fatalf("calls = %+v", calls)
	}
	if !strings.Contains(out.String(), "pending") || !strings.Contains(out.String(), "t7") {
		t.Fatalf("output = %q, want pending and the to-do id", out.String())
	}

	calls, out = nil, bytes.Buffer{}
	err = repoMain([]string{"attach", "o/b", "--session", "s2"}, env,
		repoCallerOf(`{"type":"repo_attach","state":"attached","session":"s2","repo":"o/b","member":{"repo":"o/b","branch":"x","worktree_path":"/r/b@x"}}`, &calls), &out)
	if err != nil {
		t.Fatal(err)
	}
	if calls[0].params["session"] != "s2" || !strings.Contains(out.String(), "/r/b@x") {
		t.Fatalf("calls %+v output %q", calls, out.String())
	}
	if _, ok := calls[0].params["base"]; ok {
		t.Fatalf("base sent without --base: %+v", calls[0].params)
	}
}

func TestRepoCmdApproveRefuse(t *testing.T) {
	for _, c := range []struct{ sub, method string }{{"approve", "repo.approve"}, {"refuse", "repo.refuse"}} {
		var calls []repoCall
		var out bytes.Buffer
		err := repoMain([]string{c.sub, "o/b", "--session", "s1"}, hookEnv(nil),
			repoCallerOf(`{"type":"repo_attach","state":"attached","session":"s1","repo":"o/b"}`, &calls), &out)
		if err != nil || len(calls) != 1 || calls[0].method != c.method || calls[0].params["session"] != "s1" || calls[0].params["repo"] != "o/b" {
			t.Fatalf("%s: %v %+v", c.sub, err, calls)
		}
		calls = nil
		if err := repoMain([]string{c.sub, "o/b"}, hookEnv(map[string]string{"AIMAN_ID": "s1"}), repoCallerOf(`{}`, &calls), &out); err == nil || len(calls) != 0 {
			t.Fatalf("%s without --session: %v calls %+v, want a usage error and no call", c.sub, err, calls)
		}
	}
}

func TestRepoCmdUsage(t *testing.T) {
	var calls []repoCall
	var out bytes.Buffer
	for _, args := range [][]string{nil, {"attach"}, {"bogus", "o/b"}} {
		if err := repoMain(args, hookEnv(map[string]string{"AIMAN_ID": "s1"}), repoCallerOf(`{}`, &calls), &out); err == nil {
			t.Errorf("%v: want a usage error", args)
		}
	}
	if len(calls) != 0 {
		t.Fatalf("calls = %+v, want none", calls)
	}
}

func TestRepoCmdList(t *testing.T) {
	var calls []repoCall
	var out bytes.Buffer
	answer := `{"type":"session","session":{"id":"s1","repo_name":"o/a","worktree_path":"/r/a@x","repos":[{"repo":"o/b","branch":"x","worktree_path":"/r/b@x"}]}}`
	if err := repoMain([]string{"list"}, hookEnv(map[string]string{"AIMAN_ID": "s1"}), repoCallerOf(answer, &calls), &out); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].method != "session.get" || calls[0].params["id"] != "s1" {
		t.Fatalf("calls = %+v", calls)
	}
	s := out.String()
	if !strings.Contains(s, "o/a") || !strings.Contains(s, "o/b") || !strings.Contains(s, "/r/b@x") || strings.Index(s, "o/a") > strings.Index(s, "o/b") {
		t.Fatalf("output = %q, want A then the attached repo with its path", s)
	}
}

func TestRepoCmdRPCAllowlist(t *testing.T) {
	for _, m := range []string{"repo.attach", "repo.approve", "repo.refuse"} {
		if !rpcMethods[m] {
			t.Errorf("%s is not on aiman rpc's allowlist", m)
		}
	}
}
