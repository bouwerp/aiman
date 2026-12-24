package awsdelegation

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// KeyAWSCLI runs the aws binary with credentials the operator typed. Env holds
// AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY (and optionally
// AWS_SESSION_TOKEN); they go only into the child's environment, never argv.
// Every other AWS_ variable of this process is dropped, so a profile or key
// in the caller's environment cannot take precedence over the typed key.
type KeyAWSCLI struct{ Env []string }

// Run executes the command and returns its stdout. An error names the
// service and subcommand and the first non-empty line the CLI printed.
func (k KeyAWSCLI) Run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "aws", append([]string{"--output", "json"}, args...)...) // #nosec G204 -- fixed binary, arguments built by callers in this package's terms
	cmd.Env = append(withoutAWSEnv(os.Environ()), k.Env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := firstLine(stderr.String())
		if msg == "" {
			msg = firstLine(stdout.String())
		}
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("aws %s: %s", awsOperation(args), msg)
	}
	return stdout.Bytes(), nil
}

func withoutAWSEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if !strings.HasPrefix(kv, "AWS_") {
			out = append(out, kv)
		}
	}
	return out
}
