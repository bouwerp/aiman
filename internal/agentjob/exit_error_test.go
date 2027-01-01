package agentjob_test

import (
	"context"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/agentjob"
)

// A failing agent's error lines come first in the error, ahead of whatever
// else it printed (Codex echoes the tail of its prompt), so a cut never
// drops them.
func TestExitErrorPutsErrorLinesFirst(t *testing.T) {
	stderr := strings.Repeat("the brief goes on and on about what the reviewer should do.\n", 20) +
		"warning: Model metadata for `gpt-5.6-sol` not found.\n" +
		"ERROR: The 'gpt-5.6-sol' model is not supported when using Codex with a ChatGPT account.\n" +
		"ERROR: Turn failed.\n"
	r := agentjob.DockerRunner{Docker: func(_ context.Context, args []string, _ string) (string, string, int, error) {
		switch {
		case args[0] == "logs":
			return agentjob.ProxyReadyLine, "", 0, nil
		case args[0] == "run" && args[1] == "--rm":
			return "", stderr, 1, nil
		}
		return "", "", 0, nil
	}}
	c := agentjob.Container{Name: "aiman-review-x", Image: "img", Entrypoint: []string{"codex"}, AimanBin: "/aiman", Allow: []string{"chatgpt.com:443"}}
	_, err := r.Run(context.Background(), c)
	if err == nil {
		t.Fatal("want an error")
	}
	msg := err.Error()
	i := strings.Index(msg, "ERROR: The 'gpt-5.6-sol' model is not supported")
	if i < 0 || strings.Contains(msg[:i], "the brief") {
		t.Fatalf("error = %q, want the ERROR lines before anything else", msg)
	}
	if !strings.Contains(msg, "ERROR: Turn failed.") {
		t.Fatalf("error = %q, want every ERROR line", msg)
	}
}
