package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/agenthook"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/server"
)

func stdinIsTTY() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// socketPath resolves the agent API socket for this host.
//
// AIMAN_SOCKET_PATH is honoured only when it actually points at something. It
// used to be trusted unconditionally, and older builds injected the *creating*
// machine's path into remote sessions — so a session on a remote was told the
// socket lived under the laptop's /Users/... home and every call failed with
// server_not_running while the real server was healthy a few directories away.
//
// A path that does not exist is never the right answer, and the running agents
// in those sessions cannot be re-environed without a restart, so falling back
// to this host's own default repairs them in place.
func socketPath() (string, error) {
	dir, dirErr := config.GetDir()

	if p := os.Getenv("AIMAN_SOCKET_PATH"); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
		// Only override a broken value when we have somewhere better to point.
		if dirErr == nil {
			if fallback := server.SocketPath(dir); fallback != p {
				if _, err := os.Stat(fallback); err == nil {
					return fallback, nil
				}
			}
		}
		// Nothing better available: keep it so the error names what was asked for.
		return p, nil
	}

	if dirErr != nil {
		return "", dirErr
	}
	return server.SocketPath(dir), nil
}

func writeJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeCLIError(code, msg string) {
	_ = json.NewEncoder(os.Stderr).Encode(map[string]any{
		"error": map[string]string{"code": code, "message": msg},
	})
}

func runSession(args []string) error {
	if len(args) == 0 {
		fmt.Fprintf(os.Stderr, "Usage: aiman session <list|get|children|create|rename|move|pin|unpin|forget|restart|revive|terminate|prompt|wait|read|log|replay|report-agent-session|deepcode-watch> …\n")
		fmt.Fprintf(os.Stderr, "Are you an AI? Run: aiman --skill\n")
		return errUsage
	}
	if args[0] == "report-agent-session" {
		return runReportAgentSession(args[1:])
	}
	if args[0] == "deepcode-watch" {
		return runDeepcodeWatch(args[1:])
	}
	sock, err := socketPath()
	if err != nil {
		return err
	}
	switch args[0] {
	case "list":
		params := map[string]any{}
		flags, _ := takeFlags(args[1:])
		if g := flags["group"]; g != "" {
			params["group"] = g
		}
		return callAndPrint(sock, "session.list", params)
	case "get", "children":
		return runSessionLookup(sock, args)
	case "read":
		if len(args) < 2 {
			writeCLIError(server.CodeInvalidParams, "session read requires a target")
			return errUsage
		}
		flags, _ := takeFlags(args[2:])
		params := map[string]any{"id": args[1]}
		if n := flags["lines"]; n != "" {
			params["lines"] = atoi(n)
		}
		return callAndPrint(sock, "session.read", params)
	case "log":
		if len(args) < 2 {
			writeCLIError(server.CodeInvalidParams, "session log requires a target")
			return errUsage
		}
		flags, _ := takeFlags(args[2:])
		return callSessionLog(sock, args[1], flags)
	case "replay":
		if len(args) < 2 {
			writeCLIError(server.CodeInvalidParams, "session replay requires a target")
			return errUsage
		}
		flags, _ := takeFlags(args[2:])
		out := flags["out"]
		if out == "" {
			writeCLIError(server.CodeInvalidParams, "session replay <target> --out DIR")
			return errUsage
		}
		return callAndPrint(sock, "session.replay", map[string]any{"session": args[1], "out": out})
	case "prompt":
		if len(args) < 3 {
			writeCLIError(server.CodeInvalidParams, "session prompt <target> TEXT")
			return errUsage
		}
		flags, rest := takeFlags(args[2:])
		text := strings.Join(rest, " ")
		params := map[string]any{"id": args[1], "text": text}
		if _, ok := flags["wait"]; ok {
			params["wait"] = true
		}
		if _, ok := flags["force"]; ok {
			params["force"] = true
		}
		if u := flags["until"]; u != "" {
			params["until"] = u
		}
		if t := flags["timeout"]; t != "" {
			params["timeout_ms"] = parseTimeoutMS(t)
		}
		return callAndPrint(sock, "session.prompt", params)
	case "wait":
		if len(args) < 2 {
			writeCLIError(server.CodeInvalidParams, "session wait requires a target")
			return errUsage
		}
		flags, _ := takeFlags(args[2:])
		params := map[string]any{"id": args[1]}
		if u := flags["until"]; u != "" {
			params["until"] = u
		}
		if t := flags["timeout"]; t != "" {
			params["timeout_ms"] = parseTimeoutMS(t)
		}
		return callAndPrint(sock, "session.wait", params)
	case "create":
		flags, _ := takeFlags(args[1:])
		// A params file keeps arbitrary text — the initial prompt above all —
		// out of argv, so no shell ever parses it.
		if pf := flags["params-file"]; pf != "" {
			raw, rerr := os.ReadFile(pf)
			if rerr != nil {
				writeCLIError(server.CodeInvalidParams, "params-file unreadable: "+rerr.Error())
				return errUsage
			}
			return callAndPrintRaw(sock, "session.create", raw)
		}
		params, perr := sessionCreateParams(flags)
		if perr == nil {
			perr = applyRepoFlags(params, repeatedFlag(args[1:], "repo"))
		}
		if perr != nil {
			writeCLIError(server.CodeInvalidParams, perr.Error())
			return errUsage
		}
		return callAndPrint(sock, "session.create", params)
	case "rename":
		if len(args) < 3 {
			writeCLIError(server.CodeInvalidParams, "session rename <target> NEW-NAME")
			return errUsage
		}
		return callAndPrint(sock, "session.rename", map[string]any{"id": args[1], "name": args[2]})
	case "pin", "unpin":
		if len(args) < 2 {
			writeCLIError(server.CodeInvalidParams, "session "+args[0]+" <target>")
			return errUsage
		}
		return callAndPrint(sock, "session.pin", map[string]any{"id": args[1], "pinned": args[0] == "pin"})
	case "forget", "revive":
		return runSessionTarget(sock, args)
	case "restart":
		flags, rest := takeFlags(args[1:])
		if len(rest) < 1 || flags["agent"] == "" {
			writeCLIError(server.CodeInvalidParams, "session restart <target> --agent AGENT [--model M] [--effort E]")
			return errUsage
		}
		params := map[string]any{"session": rest[0], "agent": flags["agent"]}
		if flags["model"] != "" {
			params["model"] = flags["model"]
		}
		if flags["effort"] != "" {
			params["effort"] = flags["effort"]
		}
		return callAndPrint(sock, "session.restart", params)
	case "terminate":
		flags, rest := takeFlags(args[1:])
		if len(rest) < 1 {
			writeCLIError(server.CodeInvalidParams, "session terminate <target> [--discard] [--keep-children]")
			return errUsage
		}
		return callAndPrint(sock, "session.terminate", map[string]any{
			"session": rest[0], "discard": flags["discard"] != "", "keep_children": flags["keep-children"] != "",
		})
	case "move":
		flags, rest := takeFlags(args[1:])
		target := ""
		if len(rest) > 0 {
			target = rest[0]
		}
		if target == "" || flags["group"] == "" {
			writeCLIError(server.CodeInvalidParams, "session move <target> --group GROUP")
			return errUsage
		}
		return callAndPrint(sock, "session.move", map[string]any{"id": target, "group": flags["group"]})
	case "limits", "adopt-scope":
		return runSessionScope(sock, args)
	default:
		writeCLIError(server.CodeInvalidParams, "unknown session command "+args[0])
		return errUsage
	}
}

// runSessionTarget runs a session command that takes only a target.
func runSessionTarget(sock string, args []string) error {
	if len(args) < 2 {
		writeCLIError(server.CodeInvalidParams, "session "+args[0]+" <target>")
		return errUsage
	}
	if args[0] == "forget" {
		return callAndPrint(sock, "session.forget", map[string]any{"id": args[1]})
	}
	return callAndPrint(sock, "session.revive", map[string]any{"session": args[1]})
}

// sessionCreateParams maps `session create` flags to session.create params.
func sessionCreateParams(flags map[string]string) (map[string]any, error) {
	if b := flags["branch"]; b != "" {
		if err := domain.ValidBranchName(b); err != nil {
			return nil, err
		}
	}
	params := map[string]any{}
	for _, k := range []string{"name", "group", "parent", "for", "repo", "branch", "agent", "tier", "model", "effort", "dir", "prompt", "issue", "base", "review"} {
		if flags[k] != "" {
			params[k] = flags[k]
		}
	}
	for flag, param := range map[string]string{"memory-high": "memory_high", "memory-max": "memory_max"} {
		if flags[flag] != "" {
			params[param] = flags[flag]
		}
	}
	if v := flags["budget-tokens"]; v != "" {
		bt, err := strconv.ParseInt(v, 10, 64)
		if err != nil || bt < 0 {
			return nil, errors.New("budget-tokens must be a non-negative integer: " + v)
		}
		params["budget_tokens"] = bt
	}
	if _, ok := flags["force"]; ok {
		params["force"] = true
	}
	// The brief is sent as file content in the request, so a shell never
	// parses it and serve validates the same text the caller read.
	if bf := flags["brief-file"]; bf != "" {
		raw, err := os.ReadFile(bf)
		if err != nil {
			return nil, errors.New("brief-file unreadable: " + err.Error())
		}
		params["brief"] = string(raw)
	}
	if _, ok := flags["quick"]; ok {
		params["quick"] = true
	}
	if _, ok := flags["orphan"]; ok {
		params["orphan"] = true
	}
	if _, ok := flags["consult"]; ok {
		params["consult"] = true
	}
	if _, ok := flags["existing"]; ok {
		params["existing"] = true
	}
	if _, ok := flags["existing-branch"]; ok {
		params["existing_branch"] = true
	}
	return params, nil
}

// repeatedFlag returns every value of --name in args, in order.
func repeatedFlag(args []string, name string) []string {
	var out []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--"+name && !strings.HasPrefix(args[i+1], "--") {
			out = append(out, args[i+1])
			i++
		}
	}
	return out
}

// applyRepoFlags maps the --repo values onto session.create params. Each is
// owner/name or owner/name:base. One sets repo (and base); two or more set
// repos, a workspace session.
func applyRepoFlags(params map[string]any, values []string) error {
	if len(values) == 0 {
		return nil
	}
	delete(params, "repo")
	type spec struct {
		Repo string `json:"repo"`
		Base string `json:"base,omitempty"`
	}
	specs := make([]spec, 0, len(values))
	for _, v := range values {
		slug, base, _ := strings.Cut(v, ":")
		if slug == "" {
			return errors.New("repo is empty: " + v)
		}
		specs = append(specs, spec{Repo: slug, Base: base})
	}
	if len(specs) == 1 {
		params["repo"] = specs[0].Repo
		if specs[0].Base != "" {
			if b, ok := params["base"]; ok && b != specs[0].Base {
				return errors.New("--repo " + values[0] + " and --base disagree")
			}
			params["base"] = specs[0].Base
		}
		return nil
	}
	if _, ok := params["base"]; ok {
		return errors.New("--base applies to one repo; give each repo its base as --repo owner/name:base")
	}
	params["repos"] = specs
	return nil
}

var boolSessionFlags = map[string]bool{
	"discard": true, "keep-children": true,
	"wait": true, "force": true, "quick": true, "existing": true, "from-stdin": true, "ended": true, "dry-run": true, "if-enabled": true, "gate": true,
	"existing-branch": true, "orphan": true, "json": true, "consult": true, "clear": true,
}

func takeFlags(args []string) (map[string]string, []string) {
	flags := map[string]string{}
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			rest = append(rest, a)
			continue
		}
		key := strings.TrimPrefix(a, "--")
		if i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") && !boolSessionFlags[key] {
			flags[key] = args[i+1]
			i++
			continue
		}
		flags[key] = "1"
	}
	return flags, rest
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return n
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func parseTimeoutMS(s string) int {
	mult := 1
	if strings.HasSuffix(s, "ms") {
		s = strings.TrimSuffix(s, "ms")
	} else if strings.HasSuffix(s, "s") {
		s = strings.TrimSuffix(s, "s")
		mult = 1000
	}
	return atoi(s) * mult
}

func runReportAgentSession(args []string) error {
	flags, _ := takeFlags(args)
	rep := agenthook.Report{
		Native:  agenthook.Native{ID: flags["id"], Path: flags["path"]},
		State:   domain.AgentState(flags["state"]),
		Source:  flags["source"],
		Message: flags["message"],
		Title:   flags["title"],
		Ended:   flags["ended"] == "1",
	}
	if _, ok := flags["from-stdin"]; ok {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		got := agenthook.ExtractReport(raw)
		if rep.ID == "" {
			rep.ID = got.ID
		}
		if rep.Path == "" {
			rep.Path = got.Path
		}
		if rep.State == "" {
			rep.State = got.State
		}
		if rep.Source == "" {
			rep.Source = got.Source
		}
		if rep.Message == "" {
			rep.Message = got.Message
		}
		if rep.Title == "" {
			rep.Title = got.Title
		}
		if !rep.Ended {
			rep.Ended = got.Ended
		}
		if got.Seq != 0 {
			rep.Seq = got.Seq
		}
		if rep.Event == "" {
			rep.Event = got.Event
		}
	}
	sessionID := strings.TrimSpace(os.Getenv("AIMAN_ID"))
	if sessionID == "" {
		sessionID = strings.TrimSpace(flags["session"])
	}
	if sessionID == "" || (rep.ID == "" && rep.State == "" && !rep.Ended && rep.Title == "") {
		return nil
	}
	if dir, err := config.GetDir(); err == nil {
		_ = agenthook.WriteStored(dir, sessionID, rep)
	}
	sock, err := socketPath()
	if err != nil {
		return writeJSON(reportAgentSessionResult(sessionID, rep))
	}
	if err := reportNativeToServe(sock, sessionID, rep); err != nil {
		writeCLIError(server.CodeInvalidParams, err.Error())
		return err
	}
	return writeJSON(reportAgentSessionResult(sessionID, rep))
}

func reportAgentSessionResult(sessionID string, r agenthook.Report) map[string]any {
	return map[string]any{
		"type":               "agent_session",
		"id":                 sessionID,
		"agent_session_id":   r.ID,
		"agent_session_path": r.Path,
		"state":              string(r.State),
		"title":              r.Title,
		"ended":              r.Ended,
	}
}

func reportParams(sessionID string, r agenthook.Report) map[string]any {
	return map[string]any{
		"id":                 sessionID,
		"agent_session_id":   r.ID,
		"agent_session_path": r.Path,
		"state":              string(r.State),
		"source":             r.Source,
		"message":            r.Message,
		"title":              r.Title,
		"ended":              r.Ended,
		"seq":                r.Seq,
		"event":              r.Event,
	}
}

func reportNativeToServe(sock, sessionID string, r agenthook.Report) error {
	resp, err := server.Call(sock, "session.report_agent_session", reportParams(sessionID, r))
	if err != nil {
		if errors.Is(err, server.ErrServerNotRunning) {
			return nil
		}
		return err
	}
	if resp.Error != nil {
		return resp.Error
	}
	return nil
}

func callAndPrint(sock, method string, params any) error {
	resp, err := server.Call(sock, method, params)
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
	return writeJSON(resp.Result)
}

// writeCLIResponseError is writeCLIError with the refusal's structured detail.
func writeCLIResponseError(e *server.Error) {
	_ = json.NewEncoder(os.Stderr).Encode(map[string]any{"error": e})
}

// callSessionLog prints one line per event unless --json is set.
func callSessionLog(sock, target string, flags map[string]string) error {
	params := map[string]any{"session": target}
	if n := flags["since"]; n != "" {
		params["since_seq"] = atoi(n)
	}
	if n := flags["limit"]; n != "" {
		params["limit"] = atoi(n)
	}
	if n := flags["tail"]; n != "" {
		params["tail"] = atoi(n)
	}
	resp, err := server.Call(sock, "session.log", params)
	if err != nil {
		code := server.CodeServerNotRunning
		if !errors.Is(err, server.ErrServerNotRunning) {
			code = server.CodeInvalidParams
		}
		writeCLIError(code, err.Error())
		return err
	}
	if resp.Error != nil {
		writeCLIError(resp.Error.Code, resp.Error.Message)
		return errors.New(resp.Error.Message)
	}
	if flags["json"] == "1" {
		return writeJSON(resp.Result)
	}
	raw, err := json.Marshal(resp.Result)
	if err != nil {
		return err
	}
	var result struct {
		Events []domain.SessionEvent `json:"events"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return err
	}
	for _, ev := range result.Events {
		fmt.Fprintln(os.Stdout, formatSessionEvent(ev))
	}
	return nil
}

func formatSessionEvent(ev domain.SessionEvent) string {
	payload := string(ev.Payload)
	if len(payload) > 80 {
		payload = payload[:77] + "..."
	}
	return fmt.Sprintf("%d %s %s %s %s", ev.Seq, ev.Kind, ev.Actor, ev.At.Format(time.RFC3339), payload)
}

func blockBareTUI(aimanEnv string, tty bool) bool {
	return strings.TrimSpace(aimanEnv) == "1" || !tty
}

// runSessionScope runs `session limits` and `session adopt-scope`, the two
// commands that act on a session's cgroup scope.
func runSessionScope(sock string, args []string) error {
	if args[0] == "limits" {
		flags, rest := takeFlags(args[1:])
		if len(rest) != 1 {
			writeCLIError(server.CodeInvalidParams, "session limits <target> [--memory-high SIZE] [--memory-max SIZE] [--clear] [--force]")
			return errUsage
		}
		params := map[string]any{"session": rest[0]}
		for flag, param := range map[string]string{"memory-high": "memory_high", "memory-max": "memory_max"} {
			if flags[flag] != "" {
				params[param] = flags[flag]
			}
		}
		for _, flag := range []string{"clear", "force"} {
			if flags[flag] != "" {
				params[flag] = true
			}
		}
		return callAndPrint(sock, "session.limits", params)
	}
	_, rest := takeFlags(args[1:])
	if len(rest) != 1 {
		writeCLIError(server.CodeInvalidParams, "session adopt-scope <target>")
		return errUsage
	}
	return callAndPrint(sock, "session.adopt_scope", map[string]any{"session": rest[0]})
}
