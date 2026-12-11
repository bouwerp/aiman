package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/infra/google"
	"github.com/bouwerp/aiman/internal/server"
)

const googleUsageText = `Usage:
  aiman google auth app [--client-file F]          (no file: the client JSON on stdin)
  aiman google auth login [--remote NAME] [--client-file F] [--scopes meet,calendar,drive,gmail] [--timeout 5m]
  aiman google auth status | logout
  aiman google meet list [--since T] [--page P] [--limit N] | transcript <record> [--page P]
  aiman google calendar list [--from T] [--to T] [--q Q] [--page P]
  aiman google drive search <q> [--page P] | read <id> [--offset N] [--limit N]
  aiman google gmail search <q> [--page P] | thread <id>
Times are RFC 3339. Every command prints JSON and calls aiman serve, which holds the Google login.
`

// googleCall sends one google.* call to serve. A test replaces it.
var googleCall = func(method string, params map[string]any) (server.Response, error) {
	sock, err := socketPath()
	if err != nil {
		return server.Response{}, err
	}
	return server.Call(sock, method, params)
}

// googlePollEvery is how often auth login reads google.status.
var googlePollEvery = 2 * time.Second

func googleUsage(errOut io.Writer) error {
	_, _ = io.WriteString(errOut, googleUsageText)
	return errUsage
}

// googleFail writes an error JSON whose code is the command's exit reason.
func googleFail(errOut io.Writer, code, msg string, data any) error {
	e := map[string]any{"code": code, "message": msg}
	if data != nil {
		e["data"] = data
	}
	_ = json.NewEncoder(errOut).Encode(map[string]any{"error": e})
	return errUsage
}

// googleRPC calls serve and prints the result as JSON, or the error JSON.
func googleRPC(method string, params map[string]any, out, errOut io.Writer) (map[string]any, error) {
	resp, err := googleCall(method, params)
	if err != nil {
		code := "server_not_running"
		if !errors.Is(err, server.ErrServerNotRunning) {
			code = "rpc_failed"
		}
		return nil, googleFail(errOut, code, err.Error(), nil)
	}
	if resp.Error != nil {
		return nil, googleFail(errOut, resp.Error.Code, resp.Error.Message, resp.Error.Data)
	}
	raw, err := json.Marshal(resp.Result)
	if err != nil {
		return nil, err
	}
	var result map[string]any
	_ = json.Unmarshal(raw, &result)
	if out != nil {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(resp.Result); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// runGoogle runs aiman google; args come after "google".
func runGoogle(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		return googleUsage(errOut)
	}
	if len(args) < 2 {
		return googleUsage(errOut)
	}
	group, sub := args[0], args[1]
	flags, rest := slackFlags(args[2:])
	if _, help := flags["help"]; help {
		return googleUsage(errOut)
	}
	str := func(k string) string { return flags[k] }
	switch group + " " + sub {
	case "auth app":
		return runGoogleAuthApp(flags["client-file"], in, out, errOut)
	case "auth login":
		return runGoogleAuthLogin(ctx, flags, in, out, errOut)
	case "auth status":
		_, err := googleRPC("google.status", map[string]any{}, out, errOut)
		return err
	case "auth logout":
		_, err := googleRPC("google.logout", map[string]any{}, out, errOut)
		return err
	case "meet list":
		p := map[string]any{}
		setStr(p, "since", str("since"))
		setStr(p, "page", str("page"))
		if err := setInt(p, "limit", str("limit")); err != nil {
			return googleFail(errOut, "invalid_params", err.Error(), nil)
		}
		_, err := googleRPC("google.meet_list", p, out, errOut)
		return err
	case "meet transcript":
		if len(rest) != 1 {
			return googleUsage(errOut)
		}
		p := map[string]any{"record": rest[0]}
		setStr(p, "page", str("page"))
		_, err := googleRPC("google.meet_transcript", p, out, errOut)
		return err
	case "calendar list":
		p := map[string]any{}
		for _, k := range []string{"from", "to", "q", "page"} {
			setStr(p, k, str(k))
		}
		_, err := googleRPC("google.calendar_list", p, out, errOut)
		return err
	case "drive search", "gmail search":
		if len(rest) == 0 {
			return googleUsage(errOut)
		}
		p := map[string]any{"q": strings.Join(rest, " ")}
		setStr(p, "page", str("page"))
		_, err := googleRPC("google."+group+"_search", p, out, errOut)
		return err
	case "drive read":
		if len(rest) != 1 {
			return googleUsage(errOut)
		}
		p := map[string]any{"id": rest[0]}
		for _, k := range []string{"offset", "limit"} {
			if err := setInt(p, k, str(k)); err != nil {
				return googleFail(errOut, "invalid_params", err.Error(), nil)
			}
		}
		_, err := googleRPC("google.drive_read", p, out, errOut)
		return err
	case "gmail thread":
		if len(rest) != 1 {
			return googleUsage(errOut)
		}
		_, err := googleRPC("google.gmail_thread", map[string]any{"id": rest[0]}, out, errOut)
		return err
	}
	return googleUsage(errOut)
}

func setStr(p map[string]any, k, v string) {
	if v != "" {
		p[k] = v
	}
}

func setInt(p map[string]any, k, v string) error {
	if v == "" {
		return nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return fmt.Errorf("--%s must be a whole number", k)
	}
	p[k] = n
	return nil
}

// readGoogleClient reads the client JSON from a file, or from in when the
// path is empty (how a laptop sends it over ssh, never on argv).
func readGoogleClient(path string, in io.Reader) (string, error) {
	var raw []byte
	var err error
	if path != "" {
		raw, err = os.ReadFile(path) //nolint:gosec // G304: the operator's own client file
	} else {
		raw, err = io.ReadAll(io.LimitReader(in, 1<<20))
	}
	if err != nil {
		return "", fmt.Errorf("read the google client: %v", err)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return "", errors.New("no google client: pass --client-file or the client JSON on stdin")
	}
	return string(raw), nil
}

func runGoogleAuthApp(path string, in io.Reader, out, errOut io.Writer) error {
	client, err := readGoogleClient(path, in)
	if err != nil {
		return googleFail(errOut, "invalid_params", err.Error(), nil)
	}
	_, err = googleRPC("google.client_set", map[string]any{"client": client}, out, errOut)
	return err
}

// googleLoginArgs checks --scopes and --timeout and returns them in the form
// a host login takes.
func googleLoginArgs(flags map[string]string) (scopes []string, timeout time.Duration, timeoutArg string, err error) {
	if raw := flags["scopes"]; raw != "" {
		scopes, err = google.CheckScopes(strings.Split(raw, ","))
		if err != nil {
			return nil, 0, "", err
		}
	}
	timeout, timeoutArg, err = slackLoginTimeout(flags)
	return scopes, timeout, timeoutArg, err
}

// runGoogleAuthLogin logs in on this host through serve, or with --remote
// on a remote host over ssh.
func runGoogleAuthLogin(ctx context.Context, flags map[string]string, in io.Reader, out, errOut io.Writer) error {
	scopes, timeout, timeoutArg, err := googleLoginArgs(flags)
	if err != nil {
		return googleFail(errOut, "invalid_params", err.Error(), nil)
	}
	if remote := flags["remote"]; remote != "" {
		return runGoogleAuthLoginRemote(ctx, remote, flags["client-file"], scopes, timeout, timeoutArg, out, errOut)
	}
	if path := flags["client-file"]; path != "" {
		if err := runGoogleAuthApp(path, in, io.Discard, errOut); err != nil {
			return err
		}
	}
	params := map[string]any{}
	if len(scopes) > 0 {
		params["scopes"] = scopes
	}
	auth, err := googleRPC("google.auth_start", params, nil, errOut)
	if err != nil {
		return err
	}
	u, _ := auth["url"].(string)
	_, _ = fmt.Fprintln(errOut, u)
	_, _ = fmt.Fprintln(errOut, "Open the URL above, approve, and wait here.")
	deadline := time.Now().Add(timeout)
	for {
		st, err := googleRPC("google.status", map[string]any{}, nil, errOut)
		if err != nil {
			return err
		}
		login, _ := st["login"].(map[string]any)
		state, _ := login["state"].(string)
		if state != "pending" {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			_ = enc.Encode(st)
			if state == "done" {
				return nil
			}
			msg, _ := login["error"].(string)
			if msg == "" {
				msg = "the google login ended as " + state
			}
			code := "google_login_failed"
			if state == "expired" {
				code = "google_timeout"
			}
			return googleFail(errOut, code, msg, nil)
		}
		if time.Now().After(deadline) {
			return googleFail(errOut, "google_timeout", "the google login did not finish within "+timeoutArg, nil)
		}
		select {
		case <-ctx.Done():
			return googleFail(errOut, "google_timeout", ctx.Err().Error(), nil)
		case <-time.After(googlePollEvery):
		}
	}
}
