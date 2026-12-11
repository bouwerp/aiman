package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/jira"
)

// jiraCommand is one aiman jira subcommand. write reports whether a call
// with these args (the command name excluded) changes Jira; jira.writes off
// refuses such a call before run. A nil write is a read. usage is the text
// after "Usage: aiman jira <name> " that --help prints.
type jiraCommand struct {
	run   func(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error
	write func(args []string) bool
	usage string
}

// jiraCommands is filled by registerJira from each jira_*.go init.
var jiraCommands = map[string]jiraCommand{}

// registerJira adds a subcommand; a second registration of a name panics.
func registerJira(name string, cmd jiraCommand) {
	if _, dup := jiraCommands[name]; dup {
		panic("aiman jira: command registered twice: " + name)
	}
	jiraCommands[name] = cmd
}

// jiraArgvTokenFlags are flags that would put a secret on argv.
var jiraArgvTokenFlags = []string{"--token", "--api-token", "--secret"}

func runJira(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) error {
	if len(args) == 0 {
		return jiraUsage(errOut)
	}
	cmd, ok := jiraCommands[args[0]]
	if !ok {
		return jiraUsage(errOut)
	}
	if jiraArgvToken(args) {
		return jiraFail(errOut, "jira_token_argv", "pass the token on stdin: aiman jira auth set")
	}
	name, rest := args[0], args[1:]
	if slices.Contains(rest, "--help") || slices.Contains(rest, "-h") {
		_, err := fmt.Fprintln(out, "Usage: aiman jira "+name+" "+cmd.usage)
		return err
	}
	if cmd.write != nil && cmd.write(rest) && !jiraWritesOn() {
		return jiraFail(errOut, "jira_writes_off", "jira.writes is off in ~/.aiman/config.yaml; aiman jira "+name+" changes Jira")
	}
	return cmd.run(ctx, rest, in, out, errOut)
}

// jiraArgvToken reports a token flag anywhere on argv.
func jiraArgvToken(args []string) bool {
	for _, a := range args {
		flag, _, _ := strings.Cut(a, "=")
		if slices.Contains(jiraArgvTokenFlags, flag) {
			return true
		}
	}
	return false
}

// jiraWritesOn reads jira.writes; a missing or unreadable config is on.
func jiraWritesOn() bool {
	cfg, err := config.Load()
	if err != nil || cfg == nil {
		return true
	}
	return cfg.Jira.WritesOn()
}

func jiraUsage(errOut io.Writer) error {
	names := make([]string, 0, len(jiraCommands))
	for name := range jiraCommands {
		names = append(names, name)
	}
	sort.Strings(names)
	_, _ = fmt.Fprintf(errOut, "Usage: aiman jira <%s> …\n", strings.Join(names, "|"))
	_, _ = fmt.Fprintf(errOut, "Are you an AI? Run: aiman --skill\n")
	return errUsage
}

func jiraFail(errOut io.Writer, code, msg string) error {
	_ = json.NewEncoder(errOut).Encode(map[string]any{
		"error": map[string]string{"code": code, "message": msg},
	})
	return errUsage
}

// jiraAPI reports a Jira or transport failure.
func jiraAPI(errOut io.Writer, err error) error {
	if errors.Is(err, jira.ErrUnauthorized) {
		return jiraFail(errOut, "jira_unauthorized", err.Error())
	}
	return jiraFail(errOut, "jira_api", err.Error())
}

func jiraWrite(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// jiraAuthPath is this machine's auth file.
func jiraAuthPath() (string, error) {
	dir, err := config.GetDir()
	if err != nil {
		return "", err
	}
	return jira.AuthPath(dir), nil
}
