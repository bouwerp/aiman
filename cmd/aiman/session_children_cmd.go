package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/server"
)

// runSessionLookup is `aiman session get <target>` and `aiman session children`.
func runSessionLookup(sock string, args []string) error {
	if args[0] == "children" {
		return runSessionChildren(sock, args[1:])
	}
	if len(args) < 2 {
		writeCLIError(server.CodeInvalidParams, "session get requires a target")
		return errUsage
	}
	return callAndPrint(sock, "session.get", map[string]any{"id": args[1]})
}

// runSessionChildren is `aiman session children [--session NAME] [--json]`.
func runSessionChildren(sock string, args []string) error {
	flags, _ := takeFlags(args)
	params := map[string]any{}
	if t := flags["session"]; t != "" {
		params["session"] = t
	}
	resp, err := server.Call(sock, "session.children", params)
	if err != nil {
		code := server.CodeServerNotRunning
		if !errors.Is(err, server.ErrServerNotRunning) {
			code = server.CodeInvalidParams
		}
		writeCLIError(code, err.Error())
		return err
	}
	if resp.Error != nil {
		writeCLIResponseError(resp.Error)
		return errors.New(resp.Error.Message)
	}
	if flags["json"] == "1" {
		return writeJSON(resp.Result)
	}
	raw, err := json.Marshal(resp.Result)
	if err != nil {
		return err
	}
	return formatSessionChildren(os.Stdout, raw, time.Now())
}

// formatSessionChildren prints one line per child of a session.children reply:
// name, verdict, reason and age, separated by two spaces, leaving out what is
// empty.
func formatSessionChildren(w io.Writer, raw []byte, now time.Time) error {
	var reply struct {
		Children []struct {
			ID      string    `json:"id"`
			Name    string    `json:"name"`
			Verdict string    `json:"verdict"`
			Reason  string    `json:"reason"`
			Since   time.Time `json:"since"`
		} `json:"children"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return err
	}
	for _, c := range reply.Children {
		name := c.Name
		if name == "" {
			name = c.ID
		}
		verdict := c.Verdict
		if verdict == "" {
			verdict = "working"
		}
		fields := []string{name, verdict}
		if c.Reason != "" {
			fields = append(fields, c.Reason)
		}
		if !c.Since.IsZero() {
			fields = append(fields, childAge(now.Sub(c.Since)))
		}
		if _, err := fmt.Fprintln(w, strings.Join(fields, "  ")); err != nil {
			return err
		}
	}
	return nil
}

// childAge is 6m under an hour, else 1h5m, as the coordinator's notes write it.
func childAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	m := int(d / time.Minute)
	if m < 60 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh%dm", m/60, m%60)
}
