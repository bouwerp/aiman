package server

import (
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/redact"
	"github.com/bouwerp/aiman/internal/transcript"
)

func TestMaskExactKeepsPatterns(t *testing.T) {
	got := maskExact("token=abc ghp_0123456789abcdefSECRET sk-notasecretatall1", []string{secretValue})
	if got != "token=abc [redacted] sk-notasecretatall1" {
		t.Fatalf("masked %q", got)
	}
}

func TestMaskWindowAcrossEdges(t *testing.T) {
	buf := []byte("xx" + secretValue + "yy")
	// The window starts inside the value and ends inside it.
	if got := maskWindow(buf, 5, 10, []string{secretValue}); got != redact.Mark {
		t.Fatalf("inside %q", got)
	}
	if got := maskWindow(buf, 0, 4, []string{secretValue}); got != "xx"+redact.Mark {
		t.Fatalf("leading edge %q", got)
	}
	if got := maskWindow(buf, 0, len(buf), nil); got != string(buf) {
		t.Fatalf("no values %q", got)
	}
}

func TestMaskItemFields(t *testing.T) {
	it := maskItem(transcript.Item{
		Text:     "say " + secretValue,
		ToolCall: &transcript.ToolCall{Input: "echo " + secretValue, Result: secretValue, Summary: secretValue},
		Process:  &transcript.Process{Command: "run " + secretValue},
	}, []string{secretValue})
	for _, s := range []string{it.Text, it.ToolCall.Input, it.ToolCall.Result, it.ToolCall.Summary, it.Process.Command} {
		if strings.Contains(s, secretValue) {
			t.Fatalf("value left in %+v", it)
		}
	}
}

func TestProcessOutputMasksStraddlingValue(t *testing.T) {
	data := []byte(strings.Repeat("a", 10) + secretValue + "tail")
	since := int64(14)
	var o processOutputResult
	o.fill(data, &since, []string{secretValue})
	if strings.Contains(o.Data, secretValue[4:]) || !strings.HasPrefix(o.Data, redact.Mark) {
		t.Fatalf("data %q", o.Data)
	}
}

func TestNotifyTextIsRedacted(t *testing.T) {
	srv, _, _ := secretServer(t)
	rpcOK(t, srv, "", "secret.set", map[string]any{"session": secParent, "name": "GH_TOKEN", "value": "plain-value-123"}, nil)
	if got := srv.redactNotice("asked: plain-value-123?"); strings.Contains(got, "plain-value-123") {
		t.Fatalf("notice %q", got)
	}
}
