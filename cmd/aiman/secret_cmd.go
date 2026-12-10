package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bouwerp/aiman/internal/secretstore"
	"github.com/bouwerp/aiman/internal/server"
)

// secretMaskMin is the shortest value the mask writer replaces; shorter values
// would mask ordinary output.
const secretMaskMin = secretstore.MinRedactBytes

// runSecret is `aiman secret set|ls|rm|run`.
func runSecret(args []string) error {
	if len(args) == 0 {
		return secretUsage()
	}
	switch args[0] {
	case "set":
		return secretSet(args[1:], os.Stdin)
	case "ls", "list":
		return secretList(args[1:])
	case "rm", "delete":
		return secretDelete(args[1:])
	case "run":
		return secretRun(args[1:])
	}
	return secretUsage()
}

func secretUsage() error {
	fmt.Fprintf(os.Stderr, `Usage:
  aiman secret set --session S NAME [--ttl D]     value from stdin
  aiman secret ls [--session S] [--json]
  aiman secret rm --session S NAME
  aiman secret run NAME[,NAME...] [--file NAME:VAR]... -- cmd [args]
`)
	return errUsage
}

// callSecret calls one secret.* method on this host's serve and returns its
// result, printing a CLI error on failure.
func callSecret(method string, params map[string]any) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	sock, err := socketPath()
	if err != nil {
		writeCLIError(server.CodeServerNotRunning, err.Error())
		return nil, err
	}
	resp, err := server.CallRaw(sock, method, raw)
	if err != nil {
		code := server.CodeServerNotRunning
		if !errors.Is(err, server.ErrServerNotRunning) {
			code = server.CodeTimeout
		}
		writeCLIError(code, err.Error())
		return nil, err
	}
	if resp.Error != nil {
		writeCLIError(resp.Error.Code, resp.Error.Message)
		return nil, errors.New(resp.Error.Message)
	}
	return json.Marshal(resp.Result)
}

func secretSet(args []string, stdin io.Reader) error {
	flags, rest := takeFlags(args)
	session := strings.TrimSpace(flags["session"])
	if session == "" || len(rest) != 1 {
		return secretUsage()
	}
	value, err := io.ReadAll(io.LimitReader(stdin, secretstore.MaxValueBytes+2))
	if err != nil {
		return err
	}
	value = trimOneNewline(value)
	params := map[string]any{"session": session, "name": rest[0], "value": string(value), "source": "cli"}
	if ttl := strings.TrimSpace(flags["ttl"]); ttl != "" {
		params["ttl"] = ttl
	}
	raw, err := callSecret("secret.set", params)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(append(raw, '\n'))
	return err
}

// trimOneNewline drops one trailing newline (\n or \r\n).
func trimOneNewline(b []byte) []byte {
	b = bytes.TrimSuffix(b, []byte("\n"))
	return bytes.TrimSuffix(b, []byte("\r"))
}

func secretList(args []string) error {
	flags, rest := takeFlags(args)
	if len(rest) != 0 {
		return secretUsage()
	}
	params := map[string]any{}
	if s := strings.TrimSpace(flags["session"]); s != "" {
		params["session"] = s
	}
	raw, err := callSecret("secret.list", params)
	if err != nil {
		return err
	}
	if flags["json"] != "" {
		_, err = os.Stdout.Write(append(raw, '\n'))
		return err
	}
	var res struct {
		Session string `json:"session"`
		Secrets []struct {
			Name          string    `json:"name"`
			Bytes         int       `json:"bytes"`
			ExpiresAt     time.Time `json:"expires_at"`
			By            string    `json:"by"`
			InheritedFrom string    `json:"inherited_from"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return fmt.Errorf("decoding secret.list: %w", err)
	}
	if len(res.Secrets) == 0 {
		fmt.Printf("no secrets for %s\n", res.Session)
		return nil
	}
	for _, s := range res.Secrets {
		line := fmt.Sprintf("%s  %d bytes  by %s", s.Name, s.Bytes, s.By)
		if !s.ExpiresAt.IsZero() {
			line += "  expires " + s.ExpiresAt.Local().Format(time.RFC3339)
		}
		if s.InheritedFrom != "" {
			line += "  from " + s.InheritedFrom
		}
		fmt.Println(line)
	}
	return nil
}

func secretDelete(args []string) error {
	flags, rest := takeFlags(args)
	session := strings.TrimSpace(flags["session"])
	if session == "" || len(rest) != 1 {
		return secretUsage()
	}
	raw, err := callSecret("secret.delete", map[string]any{"session": session, "name": rest[0], "source": "cli"})
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(append(raw, '\n'))
	return err
}

// secretRunArgs is a parsed `aiman secret run` line.
type secretRunArgs struct {
	names []string
	files map[string]string // secret name -> env var holding the file path
	argv  []string
}

func parseSecretRun(args []string) (secretRunArgs, error) {
	out := secretRunArgs{files: map[string]string{}}
	i := 0
	for ; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			out.argv = args[i+1:]
			i = len(args)
		case a == "--file" || strings.HasPrefix(a, "--file="):
			spec, ok := strings.CutPrefix(a, "--file=")
			if !ok {
				if i+1 >= len(args) {
					return out, errors.New("--file needs NAME:VAR")
				}
				i++
				spec = args[i]
			}
			name, env, ok := strings.Cut(spec, ":")
			if !ok || secretstore.ValidName(name) != nil || secretstore.ValidName(env) != nil {
				return out, fmt.Errorf("--file %q: want NAME:VAR, both upper-case names", spec)
			}
			out.files[name] = env
		case strings.HasPrefix(a, "-"):
			return out, fmt.Errorf("unknown flag %s", a)
		default:
			for _, n := range strings.Split(a, ",") {
				if n = strings.TrimSpace(n); n != "" {
					out.names = append(out.names, n)
				}
			}
		}
	}
	for name := range out.files {
		out.names = append(out.names, name)
	}
	if len(out.names) == 0 || len(out.argv) == 0 {
		return out, errors.New("need at least one secret name and a command after --")
	}
	return out, nil
}

func secretRun(args []string) error {
	parsed, err := parseSecretRun(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aiman secret run: %v\n", err)
		return secretUsage()
	}
	secrets := map[string][]byte{}
	for _, name := range parsed.names {
		if _, ok := secrets[name]; ok {
			continue
		}
		raw, err := callSecret("secret.get", map[string]any{"name": name})
		if err != nil {
			return err
		}
		var res struct {
			Value string `json:"value"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return fmt.Errorf("decoding secret %s", name)
		}
		secrets[name] = []byte(res.Value)
	}
	code, err := runSecretCommand(context.Background(), secrets, parsed.files, parsed.argv, os.Environ(), os.Stdout, os.Stderr)
	if err != nil {
		return err
	}
	if code != 0 {
		return cliExit{code: code}
	}
	return nil
}

// runSecretCommand runs argv with env plus NAME=value for each secret, and for
// each files entry (NAME -> VAR) writes the value to a 0600 temp file and sets
// VAR to its path. stdout and stderr pass through newMaskWriter. Temp files are
// removed when the command exits. It returns the command's exit code.
func runSecretCommand(ctx context.Context, secrets map[string][]byte, files map[string]string, argv []string, env []string, stdout, stderr io.Writer) (int, error) {
	if len(argv) == 0 {
		return 0, errors.New("no command")
	}
	env = append([]string(nil), env...)
	for _, name := range sortedSecretNames(secrets) {
		env = append(env, name+"="+string(secrets[name]))
	}
	if len(files) > 0 {
		dir, err := os.MkdirTemp("", "aiman-secret-")
		if err != nil {
			return 0, err
		}
		defer os.RemoveAll(dir)
		for name, envVar := range files {
			v, ok := secrets[name]
			if !ok {
				return 0, fmt.Errorf("--file names %s, which was not fetched", name)
			}
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, v, 0o600); err != nil {
				return 0, err
			}
			env = append(env, envVar+"="+path)
		}
	}
	outW := newMaskWriter(stdout, secrets)
	errW := newMaskWriter(stderr, secrets)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: the agent's own command line
	cmd.Env = env
	cmd.Stdin = os.Stdin
	cmd.Stdout = outW
	cmd.Stderr = errW
	runErr := cmd.Run()
	_ = outW.Close()
	_ = errW.Close()
	if runErr == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal()), nil
		}
		return exitErr.ExitCode(), nil
	}
	return 0, runErr
}

func sortedSecretNames(secrets map[string][]byte) []string {
	names := make([]string, 0, len(secrets))
	for n := range secrets {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// maskWriter replaces secret values with [secret:NAME] in what passes
// through it. It holds back a tail that could start a value until the next
// write shows whether it does.
type maskWriter struct {
	mu      sync.Mutex
	w       io.Writer
	values  [][]byte // longest first
	marks   [][]byte
	pending []byte
}

// newMaskWriter replaces every value of 8 bytes or more with [secret:NAME],
// also when a value is split across writes. Close flushes what it holds.
func newMaskWriter(w io.Writer, secrets map[string][]byte) io.WriteCloser {
	m := &maskWriter{w: w}
	names := sortedSecretNames(secrets)
	sort.SliceStable(names, func(i, j int) bool { return len(secrets[names[i]]) > len(secrets[names[j]]) })
	for _, n := range names {
		if v := secrets[n]; len(v) >= secretMaskMin {
			m.values = append(m.values, v)
			m.marks = append(m.marks, []byte("[secret:"+n+"]"))
		}
	}
	return m
}

func (m *maskWriter) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.values) == 0 {
		_, err := m.w.Write(p)
		return len(p), err
	}
	m.pending = append(m.pending, p...)
	for i, v := range m.values {
		m.pending = bytes.ReplaceAll(m.pending, v, m.marks[i])
	}
	keep := m.heldTail()
	if n := len(m.pending) - keep; n > 0 {
		if _, err := m.w.Write(m.pending[:n]); err != nil {
			return len(p), err
		}
		m.pending = append(m.pending[:0], m.pending[n:]...)
	}
	return len(p), nil
}

// heldTail is the length of the longest suffix of pending that is a proper
// prefix of some value.
func (m *maskWriter) heldTail() int {
	best := 0
	for _, v := range m.values {
		upTo := min(len(v)-1, len(m.pending))
		for k := upTo; k > best; k-- {
			if bytes.HasSuffix(m.pending, v[:k]) {
				best = k
				break
			}
		}
	}
	return best
}

func (m *maskWriter) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.pending) == 0 {
		return nil
	}
	_, err := m.w.Write(m.pending)
	m.pending = nil
	return err
}
