package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/server"
)

func printContextUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: aiman context <put|find|get|vote|pack|verify|promote|pin|forget|import|list|stats> …

  put --type feedback|procedure|project|reference|user|fact --title X
      [--path P]... [--symbol S]... [--issue K] [--supersedes ID]
      [--group G | --repo R] [--valid-until 2026-12-31|30d|RFC3339]
      [--body-file FILE | BODY]
  find WORDS [--episodes] [--archive] [--repo R] [--limit N]
  get ID
  vote up|down ID
  pack [--task T] [--issue K] [--repos a,b] [--session ID] [--group G] [--repo R]
  verify ID [--source S]
  promote ID                       (operator)
  pin ID [--off]                   (operator)
  forget ID | --session ID         (operator)
  import [--agent LIST] [--dry-run]  (operator)
  list [--group G | --repo R] [--limit N]
  stats

Notes live in serve on this host. In a session a write needs serve: with
serve down it fails with serve_unreachable and writes no file. Outside a
session put, verify and import may write ~/.aiman/context/ directly.
`)
}

// contextWrites are the commands that change a note.
var contextWrites = map[string]bool{
	"put": true, "vote": true, "verify": true, "promote": true,
	"pin": true, "forget": true, "import": true,
}

// contextFileWrites are the writes the files can stand in for, outside a
// session and only when serve is down.
var contextFileWrites = map[string]bool{"put": true, "verify": true, "import": true}

func runContext(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		printContextUsage(os.Stderr)
		return errUsage
	}
	cmd := args[0]
	sock, sockErr := socketPath()
	if sockErr == nil {
		err := contextViaServe(sock, cmd, args[1:])
		if err == nil || !errors.Is(err, server.ErrServerNotRunning) {
			return err
		}
	}
	if contextWrites[cmd] && (strings.TrimSpace(os.Getenv("AIMAN_ENV")) == "1" || !contextFileWrites[cmd]) {
		err := fmt.Errorf("serve is not reachable: aiman context %s needs it", cmd)
		writeCLIError("serve_unreachable", err.Error())
		return err
	}
	if cmd == "import" {
		return runContextImport(args[1:])
	}
	store, err := localContextStore()
	if err != nil {
		return err
	}
	return contextViaFiles(store, cmd, args[1:])
}

func runContextImport(args []string) error {
	flags, rest := takeFlags(args)
	raw := flags["agent"]
	if raw == "" {
		raw = strings.Join(rest, ",")
	}
	agents := contextstore.ParseImportAgents(raw)
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	files := contextstore.CollectMemories(home, agents)
	store, err := localContextStore()
	if err != nil {
		return err
	}
	dry := flags["dry-run"] != ""
	res, err := contextstore.ImportMemories(context.Background(), store, files, flags["group"], flags["repo"], dry)
	if err != nil {
		writeCLIError(server.CodeInvalidParams, err.Error())
		return err
	}
	if len(res.Agents) == 0 {
		res.Agents = agents
	}
	return writeJSON(res)
}

func localContextStore() (*contextstore.Files, error) {
	dir, err := config.GetDir()
	if err != nil {
		return nil, err
	}
	return contextstore.NewFiles(contextstore.Root(dir)), nil
}

func contextViaServe(sock, cmd string, args []string) error {
	method, params, err := contextRPC(cmd, args)
	if err != nil {
		return err
	}
	resp, err := server.Call(sock, method, params)
	if err != nil {
		if errors.Is(err, server.ErrServerNotRunning) {
			return err
		}
		writeCLIError(server.CodeInvalidParams, err.Error())
		return err
	}
	if resp.Error != nil {
		writeCLIError(resp.Error.Code, resp.Error.Message)
		return errors.New(resp.Error.Message)
	}
	// One compact line: an agent reads it, and a test can match a field.
	return json.NewEncoder(os.Stdout).Encode(resp.Result)
}

// contextBoolFlags take no value.
var contextBoolFlags = map[string]bool{"off": true, "dry-run": true, "episodes": true, "archive": true}

// contextListFlags may repeat and become lists.
var contextListFlags = map[string]bool{"path": true, "symbol": true}

// parseContextFlags splits args into single flags, repeated list flags and
// positional words. A value flag takes the next argument whatever it holds.
func parseContextFlags(args []string) (flags map[string]string, lists map[string][]string, rest []string) {
	flags = map[string]string{}
	lists = map[string][]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") || a == "--" {
			rest = append(rest, a)
			continue
		}
		key := strings.TrimPrefix(a, "--")
		if k, v, ok := strings.Cut(key, "="); ok && !contextBoolFlags[k] {
			key = k
			if contextListFlags[key] {
				lists[key] = append(lists[key], v)
			} else {
				flags[key] = v
			}
			continue
		}
		if contextBoolFlags[key] || i+1 >= len(args) {
			flags[key] = "1"
			continue
		}
		i++
		if contextListFlags[key] {
			lists[key] = append(lists[key], args[i])
		} else {
			flags[key] = args[i]
		}
	}
	return flags, lists, rest
}

func contextUsageErr(msg string) (string, map[string]any, error) {
	writeCLIError(server.CodeInvalidParams, msg)
	return "", nil, errUsage
}

// contextRPC builds the serve call for one aiman context command. put sends
// only the flags given, and never a session or an author: serve reads the
// caller from the connection.
func contextRPC(cmd string, args []string) (string, map[string]any, error) {
	flags, lists, rest := parseContextFlags(args)
	params := contextParams(flags)
	switch cmd {
	case "ls", "list":
		return "context.list", params, nil
	case "find":
		params["text"] = strings.Join(rest, " ")
		for _, k := range []string{"episodes", "archive"} {
			if flags[k] != "" {
				params[k] = true
			}
		}
		return "context.find", params, nil
	case "get":
		if len(rest) < 1 {
			return contextUsageErr("context get requires an id")
		}
		return "context.get", map[string]any{"id": rest[0]}, nil
	case "put":
		return contextPutRPC(flags, lists, rest)
	case "vote":
		if len(rest) < 2 || (rest[0] != "up" && rest[0] != "down") {
			return contextUsageErr("context vote requires up or down, then an id")
		}
		return "context.vote", map[string]any{"id": rest[1], "up": rest[0] == "up"}, nil
	case "pin":
		if len(rest) < 1 {
			return contextUsageErr("context pin requires an id")
		}
		return "context.pin", map[string]any{"id": rest[0], "pinned": flags["off"] == ""}, nil
	case "promote":
		if len(rest) < 1 {
			return contextUsageErr("context promote requires an id")
		}
		return "context.promote", map[string]any{"id": rest[0]}, nil
	case "forget":
		if s := flags["session"]; s != "" {
			return "context.forget", map[string]any{"session": s}, nil
		}
		if len(rest) < 1 {
			return contextUsageErr("context forget requires an id or --session")
		}
		return "context.forget", map[string]any{"id": rest[0]}, nil
	case "import":
		p := map[string]any{}
		agents := flags["agent"]
		if agents == "" {
			agents = strings.Join(rest, ",")
		}
		if agents != "" {
			p["agents"] = agents
		}
		if flags["dry-run"] != "" {
			p["dry_run"] = true
		}
		return "context.import", p, nil
	case "pack":
		if _, ok := flags["task"]; !ok {
			if t := strings.Join(rest, " "); t != "" {
				params["task"] = t
			}
		}
		for _, k := range []string{"task", "issue", "session"} {
			if v := flags[k]; v != "" {
				params[k] = v
			}
		}
		if repos := packRepos(flags["repos"]); len(repos) > 0 {
			params["repos"] = repos
		}
		return "context.pack", params, nil
	case "verify":
		if len(rest) < 1 {
			return contextUsageErr("context verify requires an id")
		}
		p := map[string]any{"id": rest[0]}
		if source := flags["source"]; source != "" {
			p["source"] = source
		}
		return "context.verify", p, nil
	case "stats":
		return "context.stats", map[string]any{}, nil
	default:
		return contextUsageErr("unknown context command " + cmd)
	}
}

func contextPutRPC(flags map[string]string, lists map[string][]string, rest []string) (string, map[string]any, error) {
	if flags["type"] == "" {
		return contextUsageErr("context put requires --type")
	}
	if flags["title"] == "" {
		return contextUsageErr("context put requires --title")
	}
	body, err := readPutBody(flags, rest)
	if err != nil {
		writeCLIError(server.CodeInvalidParams, err.Error())
		return "", nil, err
	}
	params := map[string]any{"type": flags["type"], "title": flags["title"], "body": body}
	for _, k := range []string{"issue", "supersedes", "group", "repo"} {
		if v := flags[k]; v != "" {
			params[k] = v
		}
	}
	if p := lists["path"]; len(p) > 0 {
		params["paths"] = p
	}
	if s := lists["symbol"]; len(s) > 0 {
		params["symbols"] = s
	}
	if v := flags["valid-until"]; v != "" {
		at, err := parseValidUntil(v, time.Now())
		if err != nil {
			writeCLIError(server.CodeInvalidParams, err.Error())
			return "", nil, err
		}
		params["valid_until"] = at.UTC().Format(time.RFC3339)
	}
	return "context.put", params, nil
}

func contextParams(flags map[string]string) map[string]any {
	params := map[string]any{}
	if g := flags["group"]; g != "" {
		params["group"] = g
	}
	if r := flags["repo"]; r != "" {
		params["repo"] = r
	}
	if ns := flags["ns"]; ns != "" {
		params["ns"] = ns
	}
	if k := flags["key"]; k != "" {
		params["key"] = k
	}
	if n := flags["limit"]; n != "" {
		params["limit"] = atoi(n)
	}
	return params
}

// packRepos is --repos a,b as a list, empty entries left out.
func packRepos(raw string) []string {
	var out []string
	for _, r := range strings.Split(raw, ",") {
		if r = strings.TrimSpace(r); r != "" {
			out = append(out, r)
		}
	}
	return out
}

func readPutBody(flags map[string]string, rest []string) (string, error) {
	if p := flags["body-file"]; p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	if len(rest) > 0 {
		return strings.Join(rest, " "), nil
	}
	if stdinIsTTY() {
		return "", nil
	}
	b, err := io.ReadAll(os.Stdin)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func contextViaFiles(store *contextstore.Files, cmd string, args []string) error {
	ctx := context.Background()
	flags, rest := takeFlags(args)
	q := filesQuery(flags, rest)
	switch cmd {
	case "ls", "list":
		list, err := store.List(ctx, q)
		if err != nil {
			return err
		}
		return writeJSON(map[string]any{"type": "context_list", "notes": notesJSON(list, false)})
	case "find":
		list, err := store.Find(ctx, q)
		if err != nil {
			return err
		}
		return writeJSON(map[string]any{"type": "context_find", "hits": contextstore.Hits(list, time.Now())})
	case "get":
		if len(rest) < 1 {
			writeCLIError(server.CodeInvalidParams, "context get requires an id")
			return errUsage
		}
		got, err := store.Get(ctx, rest[0])
		if err != nil {
			writeCLIError(server.CodeNotFound, err.Error())
			return err
		}
		return writeJSON(map[string]any{"type": "context_note", "note": noteJSON(*got, true)})
	case "put":
		body, err := readPutBody(flags, rest)
		if err != nil {
			writeCLIError(server.CodeInvalidParams, err.Error())
			return err
		}
		if flags["title"] == "" {
			writeCLIError(server.CodeInvalidParams, "context put requires --title")
			return errUsage
		}
		author, err := contextPutAuthor(flags)
		if err != nil {
			writeCLIError(server.CodeInvalidParams, err.Error())
			return err
		}
		e := domain.ContextEntry{
			Title:      flags["title"],
			Abstract:   flags["abstract"],
			Body:       body,
			SessionID:  strings.TrimSpace(os.Getenv("AIMAN_ID")),
			Type:       domain.ContextType(flags["type"]),
			Supersedes: flags["supersedes"],
			Author:     domain.ContextAuthor(author),
			Source:     flags["source"],
			Confidence: domain.ContextConfidence(flags["confidence"]),
			Evidence:   flags["evidence"],
		}
		if v := flags["valid-until"]; v != "" {
			at, err := parseValidUntil(v, time.Now())
			if err != nil {
				writeCLIError(server.CodeInvalidParams, err.Error())
				return err
			}
			e.ValidUntil = at
		}
		e.Namespace, e.Key = contextNSKey(flags)
		stored, err := store.Put(ctx, e)
		if err != nil {
			writeCLIError(server.CodeInvalidParams, err.Error())
			return err
		}
		return writeJSON(map[string]any{"type": "context_put", "id": stored.ID, "note": noteJSON(stored, true)})
	case "pack":
		var text string
		if flags["group"] != "" || flags["repo"] != "" {
			text = contextstore.PackForSession(ctx, store, flags["group"], flags["repo"])
		} else {
			var err error
			text, err = store.Pack(ctx, q)
			if err != nil {
				return err
			}
		}
		return writeJSON(map[string]any{"type": "context_pack", "text": text})
	case "verify":
		if len(rest) < 1 {
			writeCLIError(server.CodeInvalidParams, "context verify requires an id")
			return errUsage
		}
		got, err := store.Get(ctx, rest[0])
		if err != nil {
			writeCLIError(server.CodeNotFound, err.Error())
			return err
		}
		got.Verified = true
		got.VerifiedAt = time.Now().UTC()
		if source := flags["source"]; source != "" {
			got.Source = source
			if path, ok := strings.CutPrefix(source, "file:"); ok {
				body, err := os.ReadFile(path)
				if err != nil {
					writeCLIError(server.CodeInvalidParams, err.Error())
					return err
				}
				sum := sha256.Sum256(body)
				got.SourceHash = hex.EncodeToString(sum[:])
			}
		}
		stored, err := store.Put(ctx, *got)
		if err != nil {
			writeCLIError(server.CodeInvalidParams, err.Error())
			return err
		}
		return writeJSON(map[string]any{"type": "context_verified", "note": noteJSON(stored, true)})
	case "stats":
		st, err := store.Stats(ctx)
		if err != nil {
			return err
		}
		return writeJSON(map[string]any{"type": "context_stats", "stats": st})
	default:
		writeCLIError(server.CodeInvalidParams, "unknown context command "+cmd)
		return errUsage
	}
}

func filesQuery(flags map[string]string, rest []string) domain.ContextQuery {
	ns, key := contextNSKey(flags)
	q := domain.ContextQuery{Namespace: ns, Key: key, Limit: atoi(flags["limit"])}
	if len(rest) > 0 {
		q.Text = strings.Join(rest, " ")
	}
	return q
}

func contextNSKey(flags map[string]string) (ns, key string) {
	if g := flags["group"]; g != "" {
		return domain.ContextNSGroup, g
	}
	if r := flags["repo"]; r != "" {
		return domain.ContextNSRepo, r
	}
	return flags["ns"], flags["key"]
}

func notesJSON(list []domain.ContextEntry, body bool) []map[string]any {
	out := make([]map[string]any, 0, len(list))
	for _, e := range list {
		out = append(out, noteJSON(e, body))
	}
	return out
}

func parseValidUntil(value string, now time.Time) (time.Time, error) {
	return domain.ParseContextValidUntil(value, now)
}

func noteJSON(e domain.ContextEntry, body bool) map[string]any {
	n := map[string]any{
		"id":       e.ID,
		"ns":       e.Namespace,
		"key":      e.Key,
		"title":    e.Title,
		"abstract": e.Abstract,
		"type":     string(e.Type),
	}
	if e.Supersedes != "" {
		n["supersedes"] = e.Supersedes
	}
	if e.Author != "" {
		n["author"] = string(e.Author)
	}
	if e.Verified {
		n["verified"] = true
	}
	if !e.VerifiedAt.IsZero() {
		n["verified_at"] = e.VerifiedAt.UTC().Format(time.RFC3339)
	}
	if e.Source != "" {
		n["source"] = e.Source
	}
	if e.SourceHash != "" {
		n["source_hash"] = e.SourceHash
	}
	if e.Confidence != "" {
		n["confidence"] = string(e.Confidence)
	}
	if e.Evidence != "" {
		n["evidence"] = e.Evidence
	}
	if !e.ValidUntil.IsZero() {
		n["valid_until"] = e.ValidUntil.UTC().Format(time.RFC3339)
	}
	if e.SessionID != "" {
		n["session"] = e.SessionID
	}
	if !e.CreatedAt.IsZero() {
		n["created"] = e.CreatedAt.UTC().Format(time.RFC3339)
	}
	if body {
		n["body"] = e.Body
	}
	return n
}

func contextPutAuthor(flags map[string]string) (string, error) {
	if strings.TrimSpace(os.Getenv("AIMAN_ENV")) == "1" {
		if a := strings.TrimSpace(flags["author"]); a != "" && a != string(domain.ContextAuthorAgent) {
			return "", fmt.Errorf("--author is laptop-only")
		}
		return string(domain.ContextAuthorAgent), nil
	}
	if a := strings.TrimSpace(flags["author"]); a != "" {
		return a, nil
	}
	return string(domain.ContextAuthorHuman), nil
}
