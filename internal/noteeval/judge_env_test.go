package noteeval_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/noteeval"
)

func TestJudgeEnvDropsSessionVars(t *testing.T) {
	in := []string{
		"AIMAN_ID=abc", "AIMAN_ENV=1", "AIMAN_SESSION_ID=abc", "AIMAN_PARENT_ID=p",
		"CLAUDECODE=1", "CLAUDE_PID=42", "CLAUDE_CODE_SESSION_ID=s", "CLAUDE_CODE_CHILD_SESSION=1",
		"CLAUDE_CODE_BRIDGE_SESSION_ID=b", "CLAUDE_CODE_MESSAGING_TOKEN=t", "CLAUDE_CODE_ENTRYPOINT=cli",
		"HOME=/home/x", "PATH=/bin", "ANTHROPIC_API_KEY=k", "CLAUDE_CODE_OAUTH_TOKEN=o", "CLAUDE_CODE_TMPDIR=/t",
		"NOT_AIMAN_ID=keep",
	}
	want := []string{"HOME=/home/x", "PATH=/bin", "ANTHROPIC_API_KEY=k", "CLAUDE_CODE_OAUTH_TOKEN=o",
		"CLAUDE_CODE_TMPDIR=/t", "NOT_AIMAN_ID=keep"}
	if got := noteeval.JudgeEnv(in); !slices.Equal(got, want) {
		t.Fatalf("JudgeEnv = %q, want %q", got, want)
	}
}

// The judge command runs with no AIMAN_* variable even when the eval runs
// inside a session.
func TestAgentJudgeCommandHasNoAimanEnv(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env")
	script := filepath.Join(dir, "judge.sh")
	body := "#!/bin/sh\ncat >/dev/null\nenv > " + envFile + "\necho '[1]'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIMAN_ID", "sess-1")
	t.Setenv("AIMAN_ENV", "1")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "cc-1")
	j := noteeval.NewAgentJudge(noteeval.AgentJudgeOptions{Command: script})
	scores, err := j.Score(context.Background(), noteeval.Session{Repo: "o/r", Task: "q"}, []noteeval.Recalled{{ID: "1", Text: "x"}})
	if err != nil || !slices.Equal(scores, []int{1}) {
		t.Fatalf("scores %v err %v", scores, err)
	}
	raw, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(kv, "AIMAN_") || strings.HasPrefix(kv, "CLAUDE_CODE_SESSION_ID=") {
			t.Fatalf("judge env holds %q", kv)
		}
	}
}
