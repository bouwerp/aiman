package main

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"

	"github.com/bouwerp/aiman/internal/shellx"
)

// runJiraAuthSetRemote runs auth set on the host over one ssh process. The
// token goes on ssh's stdin, never its argv, and is stored on the host only.
func runJiraAuthSetRemote(ctx context.Context, p jiraSetParams, in io.Reader, out, errOut io.Writer) error {
	target, err := slackRemoteTarget(p.remote)
	if err != nil {
		return jiraFail(errOut, "jira_params", err.Error())
	}
	token, err := readJiraToken(in, errOut)
	if err != nil || token == "" {
		return jiraFail(errOut, "jira_params", "no token on stdin: pipe the API token into aiman jira auth set --remote")
	}
	remote := []string{slackRemoteAiman + " jira auth set",
		"--site", shellx.Quote(p.site), "--email", shellx.Quote(p.email)}
	if p.cloudID != "" {
		remote = append(remote, "--cloud-id", shellx.Quote(p.cloudID))
	}
	if p.expires != "" {
		remote = append(remote, "--expires", shellx.Quote(p.expires))
	}
	if p.classic {
		remote = append(remote, "--classic")
	}
	cmd := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ForwardAgent=no", target, strings.Join(remote, " "))
	cmd.Stdin = strings.NewReader(token + "\n")
	cmd.Stdout = out
	cmd.Stderr = errOut
	err = cmd.Run()
	if err == nil {
		return nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() != 255 {
		return errUsage
	}
	return jiraFail(errOut, "jira_api", "ssh to "+target+" failed: "+err.Error())
}
