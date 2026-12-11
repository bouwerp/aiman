package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/infra/google"
	"github.com/bouwerp/aiman/internal/infra/slack"
)

// googleConsentPrefix is the only URL a remote login may open in the
// laptop's browser; anything else on the host's stderr stays text.
const googleConsentPrefix = "https://accounts.google.com/"

// runGoogleAuthLoginRemote logs in on the host over one ssh process that
// forwards the OAuth redirect port. Serve on the host exchanges and stores
// the token; the laptop only opens the consent URL and relays output. The
// client file goes to the host on ssh stdin, never on argv.
func runGoogleAuthLoginRemote(ctx context.Context, name, clientFile string, scopes []string, timeout time.Duration, timeoutArg string, out, errOut io.Writer) error {
	target, err := slackRemoteTarget(name)
	if err != nil {
		return googleFail(errOut, "invalid_params", err.Error(), nil)
	}
	ln, err := net.Listen("tcp", google.ListenAddr)
	if err != nil {
		return googleFail(errOut, "invalid_params", "cannot forward "+google.ListenAddr+": another login or process holds the port", nil)
	}
	_ = ln.Close()
	base := []string{"-o", "BatchMode=yes", "-o", "ForwardAgent=no"}
	if clientFile != "" {
		if err := googleRemoteClient(ctx, base, target, clientFile, errOut); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout+slackRemoteGrace)
	defer cancel()
	remote := slackRemoteAiman + " google auth login --timeout " + timeoutArg
	if len(scopes) > 0 {
		// CheckScopes allowed only the four short names, so no quoting is needed.
		remote += " --scopes " + strings.Join(scopes, ",")
	}
	args := append(append([]string{}, base...), "-o", "ExitOnForwardFailure=yes",
		"-L", google.ListenAddr+":"+google.ListenAddr, target, remote)
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdout = out
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return googleFail(errOut, "google_api", "ssh to "+target+" did not start: "+err.Error(), nil)
	}
	opened := false
	sc := bufio.NewScanner(stderr)
	for sc.Scan() {
		line := sc.Text()
		_, _ = fmt.Fprintln(errOut, line)
		if !opened && strings.HasPrefix(line, googleConsentPrefix) {
			opened = true
			if err := slack.BrowserOpen(line); err != nil {
				_, _ = fmt.Fprintln(errOut, "Could not open a browser on this machine. Open the URL yourself.")
			}
		}
	}
	err = cmd.Wait()
	if err != nil && ctx.Err() != nil {
		return googleFail(errOut, "google_timeout", "login on "+target+" did not finish within "+timeoutArg, nil)
	}
	return googleRemoteExit(err, target, errOut)
}

// googleRemoteClient runs the host's auth app with the client file on stdin.
func googleRemoteClient(ctx context.Context, base []string, target, path string, errOut io.Writer) error {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the operator's own client file
	if err != nil {
		return googleFail(errOut, "invalid_params", "read the google client: "+err.Error(), nil)
	}
	if _, err := google.ParseClient(raw); err != nil {
		return googleFail(errOut, "invalid_params", err.Error(), nil)
	}
	args := append(append([]string{}, base...), target, slackRemoteAiman+" google auth app")
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdin = strings.NewReader(strings.TrimSpace(string(raw)) + "\n")
	cmd.Stdout = io.Discard
	cmd.Stderr = errOut
	return googleRemoteExit(cmd.Run(), target, errOut)
}

// googleRemoteExit turns an ssh result into the command's error. The host's
// stderr, with its error JSON, is already relayed; exit 255 is ssh failing.
func googleRemoteExit(err error, target string, errOut io.Writer) error {
	if err == nil {
		return nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() != 255 {
		return errUsage
	}
	return googleFail(errOut, "google_api", "ssh to "+target+" failed: "+err.Error(), nil)
}
