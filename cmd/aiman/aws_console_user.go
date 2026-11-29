package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/awscli"
)

// consoleUserReadWait bounds each IAM read behind aws.status's console_user.
const consoleUserReadWait = 10 * time.Second

// awsConsoleUserReader reads the sign-in user's state with serve's AWS CLI under
// the host profile: missing without the user, ready with a console password and
// an MFA device, else partial. Any other failure is an error (unknown).
func awsConsoleUserReader(cli func() awscli.Info) func(ctx context.Context, profile, userName string) (string, error) {
	return func(ctx context.Context, profile, userName string) (string, error) {
		info := cli()
		if info.State != awscli.StateOK || info.Path == "" {
			return "", fmt.Errorf("aws cli is not ready")
		}
		run := func(args ...string) ([]byte, error) {
			cctx, cancel := context.WithTimeout(ctx, consoleUserReadWait)
			defer cancel()
			full := append([]string{"--profile", profile, "--output", "json", "--no-cli-pager"}, args...)
			cmd := exec.CommandContext(cctx, info.Path, full...) //nolint:gosec // the host's own AWS CLI
			var out, errOut bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &errOut
			if err := cmd.Run(); err != nil {
				line, _, _ := strings.Cut(strings.TrimSpace(errOut.String()), "\n")
				return nil, fmt.Errorf("aws %s: %s", args[1], line)
			}
			return out.Bytes(), nil
		}
		if _, err := run("iam", "get-user", "--user-name", userName); err != nil {
			if strings.Contains(err.Error(), "NoSuchEntity") {
				return "missing", nil
			}
			return "", err
		}
		password := true
		if _, err := run("iam", "get-login-profile", "--user-name", userName); err != nil {
			if !strings.Contains(err.Error(), "NoSuchEntity") {
				return "", err
			}
			password = false
		}
		out, err := run("iam", "list-mfa-devices", "--user-name", userName)
		if err != nil {
			return "", err
		}
		var l struct{ MFADevices []json.RawMessage }
		if err := json.Unmarshal(out, &l); err != nil {
			return "", fmt.Errorf("aws iam list-mfa-devices: %w", err)
		}
		if password && len(l.MFADevices) > 0 {
			return "ready", nil
		}
		return "partial", nil
	}
}
