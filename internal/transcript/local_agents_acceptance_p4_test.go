//go:build acceptance_p4

package transcript

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Acceptance tests for docs/specs/local-agents.md §5 (piece P4). Do not edit.

const p4ID = "7d3c2c1e-1111-4222-8333-944455556666"

func TestP4LocateQwen(t *testing.T) {
	home := t.TempDir()
	cwd := "/home/u/.aiman/repo"
	want := filepath.Join(home, ".qwen", "projects", ClaudeSlug(cwd), "chats", p4ID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(want), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, kind, err := Locate(home, "qwen", p4ID, "", cwd)
	if err != nil || got != want || kind != "qwen" {
		t.Fatalf("Locate = %q %q %v, want %q", got, kind, err, want)
	}
}

func p4Items(t *testing.T) map[string]*Item {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "qwen_session.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	n := NewQwen()
	if n.Kind() != "qwen" || n.PositionKind() != PositionOffset {
		t.Fatalf("kind %q position %q", n.Kind(), n.PositionKind())
	}
	items := map[string]*Item{}
	var order []string
	apply := func(ds []Delta) {
		for _, d := range ds {
			switch {
			case d.Add != nil:
				it := *d.Add
				if _, ok := items[it.ID]; !ok {
					order = append(order, it.ID)
				}
				items[it.ID] = &it
			case d.Update != nil:
				it := *d.Update
				items[it.ID] = &it
			case d.Remove != "":
				delete(items, d.Remove)
			}
		}
	}
	var pos int64
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	for sc.Scan() {
		line := sc.Bytes()
		pos += int64(len(line)) + 1
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		apply(n.Feed(pos, line))
	}
	apply(n.Flush())
	return items
}

func TestP4QwenNormaliser(t *testing.T) {
	items := p4Items(t)
	var user, tool, answer, thinking int
	for _, it := range items {
		switch it.Kind {
		case KindUser:
			user++
			if !strings.Contains(it.Text, "Run ls with your shell tool") {
				t.Errorf("user text = %q", it.Text)
			}
		case KindToolCall:
			tool++
			if it.ToolCall == nil || it.ToolCall.Name != "run_shell_command" {
				t.Fatalf("tool = %+v", it.ToolCall)
			}
			if !strings.Contains(it.ToolCall.Input, "ls -la") {
				t.Errorf("tool input = %q", it.ToolCall.Input)
			}
			if !strings.Contains(it.ToolCall.Result, "main.go") {
				t.Errorf("tool result = %q", it.ToolCall.Result)
			}
		case KindAssistant:
			if strings.Contains(it.Text, "main.go") {
				answer++
			}
			if strings.Contains(it.Text, "The user wants me") {
				t.Errorf("a thought must not be an assistant item: %q", it.Text)
			}
		case KindThinking:
			thinking++
		}
	}
	if user != 1 || tool != 1 || answer != 1 {
		t.Fatalf("user=%d tool=%d answer=%d items=%d", user, tool, answer, len(items))
	}
	_ = thinking
}
