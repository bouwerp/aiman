package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/bouwerp/aiman/internal/server"
)

const memoryOperatorUsage = `usage: aiman memory <subcommand>
  status [--json]
  reflect <question> [--repo R] [--json]
  pages [--repo R] [<page>] [--json]
  forget <bank> <id> [--json]
  retain <text> (--repo R | --host) [--type T] [--json]
  import [--dry-run] [--json]
  auth claude|codex|grok [--remove]
  engine run|up|down [--volumes]|health|install`

// memoryOperatorCmd is `aiman memory status|reflect|pages|forget|retain`:
// one serve call each.
type memoryOperatorCmd struct {
	method string
	// valueFlags lists the flags that take a value; boolFlags the ones that do not.
	valueFlags []string
	boolFlags  []string
	minArgs    int
	maxArgs    int
	// params builds the call's params from the parsed flags and positionals.
	params func(f memoryFlags, pos []string) (map[string]any, error)
	print  func(w io.Writer, res map[string]any) error
}

type memoryFlags struct {
	json bool
	host bool
	vals map[string]string
}

func memoryOperatorCmds() map[string]memoryOperatorCmd {
	return map[string]memoryOperatorCmd{
		"status": {
			method: "memory.status", boolFlags: []string{"json"},
			params: func(memoryFlags, []string) (map[string]any, error) { return map[string]any{}, nil },
			print:  printMemoryStatus,
		},
		"reflect": {
			method: "memory.reflect", valueFlags: []string{"repo"}, boolFlags: []string{"json"}, minArgs: 1, maxArgs: 1,
			params: func(f memoryFlags, pos []string) (map[string]any, error) {
				p := map[string]any{"question": pos[0]}
				setIf(p, "repo", f.vals["repo"])
				return p, nil
			},
			print: printMemoryReflect,
		},
		"pages": {
			method: "memory.pages", valueFlags: []string{"repo"}, boolFlags: []string{"json"}, maxArgs: 1,
			params: func(f memoryFlags, pos []string) (map[string]any, error) {
				p := map[string]any{}
				setIf(p, "repo", f.vals["repo"])
				if len(pos) == 1 {
					setIf(p, "page", pos[0])
				}
				return p, nil
			},
			print: printMemoryPages,
		},
		"forget": {
			method: "memory.forget", boolFlags: []string{"json"}, minArgs: 2, maxArgs: 2,
			params: func(_ memoryFlags, pos []string) (map[string]any, error) {
				return map[string]any{"bank": pos[0], "id": pos[1]}, nil
			},
			print: printMemoryForget,
		},
		"retain": {
			method: "memory.retain", valueFlags: []string{"repo", "type"}, boolFlags: []string{"json", "host"}, minArgs: 1, maxArgs: 1,
			params: func(f memoryFlags, pos []string) (map[string]any, error) {
				repo := f.vals["repo"]
				if (repo == "") == !f.host {
					return nil, errors.New("retain needs exactly one of --repo and --host")
				}
				p := map[string]any{"text": pos[0]}
				setIf(p, "repo", repo)
				if f.host {
					p["host"] = true
				}
				setIf(p, "type", f.vals["type"])
				return p, nil
			},
			print: printMemoryRetain,
		},
	}
}

func setIf(p map[string]any, k, v string) {
	if v != "" {
		p[k] = v
	}
}

// runMemoryOperator runs one operator subcommand; ok is false for a name it
// does not own.
func runMemoryOperator(name string, args []string, stdout io.Writer) (ok bool, err error) {
	cmd, found := memoryOperatorCmds()[name]
	if !found {
		return false, nil
	}
	f, pos, perr := parseMemoryArgs(cmd, args)
	if perr == nil && (len(pos) < cmd.minArgs || len(pos) > cmd.maxArgs) {
		perr = fmt.Errorf("%s takes %d to %d arguments", name, cmd.minArgs, cmd.maxArgs)
	}
	var params map[string]any
	if perr == nil {
		params, perr = cmd.params(f, pos)
	}
	if perr != nil {
		fmt.Fprintln(os.Stderr, perr)
		fmt.Fprintln(os.Stderr, memoryOperatorUsage)
		return true, errUsage
	}
	return true, callMemory(cmd, f.json, params, stdout)
}

func parseMemoryArgs(cmd memoryOperatorCmd, args []string) (memoryFlags, []string, error) {
	f := memoryFlags{vals: map[string]string{}}
	var pos []string
	has := func(list []string, n string) bool {
		for _, s := range list {
			if s == n {
				return true
			}
		}
		return false
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			pos = append(pos, a)
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimPrefix(a, "--"), "=")
		switch {
		case has(cmd.boolFlags, name) && !hasVal:
			if name == "json" {
				f.json = true
			} else {
				f.host = true
			}
		case has(cmd.valueFlags, name):
			if !hasVal {
				if i+1 >= len(args) {
					return f, nil, fmt.Errorf("--%s needs a value", name)
				}
				i++
				val = args[i]
			}
			f.vals[name] = val
		default:
			return f, nil, fmt.Errorf("unknown flag %s", a)
		}
	}
	return f, pos, nil
}

func callMemory(cmd memoryOperatorCmd, asJSON bool, params map[string]any, stdout io.Writer) error {
	sock, err := socketPath()
	if err != nil {
		writeCLIError(server.CodeServerNotRunning, err.Error())
		return err
	}
	resp, err := server.Call(sock, cmd.method, params)
	if err != nil {
		writeCLIError(server.CodeServerNotRunning, err.Error())
		return err
	}
	if resp.Error != nil {
		writeCLIResponseError(resp.Error)
		return errors.New(resp.Error.Message)
	}
	if asJSON {
		return writeJSON(resp.Result)
	}
	raw, err := json.Marshal(resp.Result)
	if err != nil {
		return err
	}
	var res map[string]any
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	return cmd.print(stdout, res)
}

// The text forms read only the fields the spec names, so a key or any other
// field in serve's answer never reaches the screen.

func mstr(m map[string]any, k string) string {
	switch v := m[k].(type) {
	case string:
		return v
	case float64:
		return fmt.Sprintf("%.0f", v)
	case bool:
		return fmt.Sprint(v)
	}
	return ""
}

func sub(m map[string]any, k string) map[string]any {
	v, _ := m[k].(map[string]any)
	return v
}

func list(m map[string]any, k string) []any {
	v, _ := m[k].([]any)
	return v
}

func printMemoryStatus(w io.Writer, r map[string]any) error {
	eng := sub(r, "engine")
	health := "down"
	if h, _ := eng["healthy"].(bool); h {
		health = "healthy"
	}
	_, _ = fmt.Fprintf(w, "engine: %s, version %s, digest check %s\n", health, mstr(eng, "version"), okWord(eng["digest_ok"]))
	printMemoryLLM(w, r)
	q := sub(r, "queue")
	_, _ = fmt.Fprintf(w, "queue: %s queued, %s held, %s sent, %s failed\n", mstr(q, "queued"), mstr(q, "held"), mstr(q, "sent"), mstr(q, "failed"))
	t := sub(r, "today")
	_, _ = fmt.Fprintf(w, "tokens today: %s of %s\n", mstr(t, "tokens"), mstr(t, "cap"))
	for _, b := range list(r, "banks") {
		bm, _ := b.(map[string]any)
		_, _ = fmt.Fprintf(w, "bank %s: %s documents, %s facts\n", mstr(bm, "id"), mstr(bm, "documents"), mstr(bm, "facts"))
	}
	_, _ = fmt.Fprintf(w, "recall failures (24h): %s\n", mstr(r, "recall_failed_24h"))
	return nil
}

// printMemoryLLM prints the LLM state, then provider and source and one
// line per login when serve reports them (an older serve does not).
func printMemoryLLM(w io.Writer, r map[string]any) {
	p, ok := r["llm_provider"].(string)
	if !ok {
		_, _ = fmt.Fprintf(w, "llm: %s\n", mstr(r, "llm"))
		return
	}
	src := mstr(r, "llm_source")
	if src == "" {
		src = "no login"
	}
	_, _ = fmt.Fprintf(w, "llm: %s (%s), %s\n", p, src, mstr(r, "llm"))
	logins := sub(r, "llm_logins")
	names := make([]string, 0, len(logins))
	for n := range logins {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		l, _ := logins[n].(map[string]any)
		line := "absent"
		if present, _ := l["present"].(bool); present {
			line = "present (" + mstr(l, "source") + ")"
		}
		if exp := mstr(l, "expires_at"); exp != "" {
			if e, _ := l["expired"].(bool); e {
				line += ", expired " + exp
			} else {
				line += ", expires " + exp
			}
		}
		if e := mstr(l, "error"); e != "" {
			line += ", " + e
		}
		_, _ = fmt.Fprintf(w, "  login %s: %s\n", n, line)
	}
}

func okWord(v any) string {
	if b, ok := v.(bool); ok && b {
		return "ok"
	}
	return "failed"
}

func printMemoryReflect(w io.Writer, r map[string]any) error {
	_, _ = fmt.Fprintln(w, mstr(r, "answer"))
	var ids []string
	for _, c := range list(r, "cited") {
		if s, ok := c.(string); ok {
			ids = append(ids, s)
		}
	}
	if len(ids) > 0 {
		_, _ = fmt.Fprintf(w, "cited: %s\n", strings.Join(ids, ", "))
	}
	return nil
}

func printMemoryPages(w io.Writer, r map[string]any) error {
	if p := sub(r, "page"); p != nil {
		_, _ = fmt.Fprintln(w, mstr(p, "text"))
		return nil
	}
	for _, p := range list(r, "pages") {
		pm, _ := p.(map[string]any)
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", mstr(pm, "bank"), mstr(pm, "name"), mstr(pm, "updated_at"))
	}
	return nil
}

func printMemoryForget(w io.Writer, r map[string]any) error {
	_, _ = fmt.Fprintf(w, "forgot %s from %s\n", mstr(r, "id"), mstr(r, "bank"))
	return nil
}

func printMemoryRetain(w io.Writer, r map[string]any) error {
	var banks []string
	for _, b := range list(r, "banks") {
		if s, ok := b.(string); ok {
			banks = append(banks, s)
		}
	}
	_, _ = fmt.Fprintf(w, "retained: op %s, banks %s\n", mstr(r, "op"), strings.Join(banks, ", "))
	return nil
}
