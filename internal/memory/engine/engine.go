// Package engine runs the shared-memory engine: Hindsight's API, its worker
// and a pgvector Postgres as one Docker compose project on the host
// (docs/specs/shared-memory.md section 3).
//
// Secrets (the tenant API key, the database password and the LLM key) live
// only in the 0600 files of Options.Dir and reach the containers through
// env files. The compose file never holds one, and no error quotes one.
package engine

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// HindsightImage is Hindsight API 1.3.2, full variant (local embedder
	// and reranker, so no external embedding provider), by index digest.
	HindsightImage = "ghcr.io/vectorize-io/hindsight-api:1.3.2@sha256:d0b69080da1ac67179a7646803ffa5a35b6d88a160c4b01cb33104fe4a1de35a"
	// PostgresImage is pgvector on Postgres 17, by index digest.
	PostgresImage = "pgvector/pgvector:pg17@sha256:5b07d56d9dff59b4dcfa6bb385f1870c9c4a2f30389bab4444e8d361e0739061"
)

const (
	Project            = "aiman-memory" // compose project name
	DefaultPort        = 18888          // host loopback port of the API
	LLMMaxConcurrent   = 2
	DefaultLLMProvider = "anthropic"
	DefaultLLMModel    = "claude-haiku-5-5"
	ComposeFile        = "compose.yaml" // in Options.Dir
	KeyFile            = "api-key"      // in Options.Dir, 0600
	APIEnvFile         = "api.env"      // in Options.Dir, 0600: api and worker
	DBEnvFile          = "db.env"       // in Options.Dir, 0600: db
	WorkerID           = "aiman-memory-worker"

	dbPasswordFile = "db-password"
	apiPort        = 8888
	upWaitSeconds  = 300
	healthTimeout  = 3 * time.Second
	// stopWait bounds how long Run waits for compose after the SIGTERM it
	// forwards; the worker's grace period is 75s.
	stopWait = 90 * time.Second
)

// Options describes one engine. Dir is absolute; the zero value of every
// other field means its default.
type Options struct {
	Dir         string // ~/.aiman/memory on a host (DefaultDir)
	Project     string // "" is Project
	Port        int    // 0 is DefaultPort
	LLMProvider string // "" is DefaultLLMProvider; "none" runs with no LLM
	LLMModel    string // "" is DefaultModel(provider)
	LLMSource   string // SourceMirror (also "") or SourceOwn; read for the login providers only
	UID, GID    int    // the api and worker user for a login provider; 0 means os.Getuid()/os.Getgid()
}

func (o Options) project() string {
	if o.Project == "" {
		return Project
	}
	return o.Project
}

func (o Options) port() int {
	if o.Port == 0 {
		return DefaultPort
	}
	return o.Port
}

func (o Options) llmProvider() string {
	if o.LLMProvider == "" {
		return DefaultLLMProvider
	}
	return o.LLMProvider
}

func (o Options) llmModel() string {
	if o.LLMModel == "" {
		return DefaultModel(o.llmProvider())
	}
	return o.LLMModel
}

func (o Options) user() string {
	uid, gid := o.UID, o.GID
	if uid == 0 {
		uid = os.Getuid()
	}
	if gid == 0 {
		gid = os.Getgid()
	}
	return strconv.Itoa(uid) + ":" + strconv.Itoa(gid)
}

func checkDir(dir string) error {
	if dir == "" || !filepath.IsAbs(dir) {
		return fmt.Errorf("memory engine: dir %q is not an absolute path", dir)
	}
	return nil
}

// DefaultDir is <home>/.aiman/memory.
func DefaultDir(home string) string { return filepath.Join(home, ".aiman", "memory") }

// BaseURL is http://127.0.0.1:<port>.
func BaseURL(port int) string { return "http://127.0.0.1:" + strconv.Itoa(port) }

// EnsureKey returns the engine's API key. It creates dir with mode 0700 when
// it is missing (and sets 0700 on an existing dir), and creates dir/api-key
// with mode 0600 holding 32 random bytes as base64url (43 characters, no
// padding, no newline) when the file is missing or empty. Later calls return
// the same key. Errors never quote the key.
func EnsureKey(dir string) (string, error) {
	if err := ensureDir(dir); err != nil {
		return "", err
	}
	return ensureSecret(dir, KeyFile)
}

// WriteEnv writes dir/api.env and dir/db.env with mode 0600 (temp file and
// rename). It calls EnsureKey, and creates dir/db-password (0600, 32 random
// bytes base64url) once, so the database password never changes after the
// volume is first made. llmKey may be empty.
func WriteEnv(dir, llmKey string) error {
	key, err := EnsureKey(dir)
	if err != nil {
		return err
	}
	pw, err := ensureSecret(dir, dbPasswordFile)
	if err != nil {
		return err
	}
	if strings.ContainsAny(llmKey, "\r\n") {
		return errors.New("memory engine: the LLM key holds a line break")
	}
	var api strings.Builder
	api.WriteString("HINDSIGHT_API_TENANT_API_KEY=" + key + "\n")
	api.WriteString("HINDSIGHT_API_DATABASE_URL=postgresql://hindsight:" + pw + "@db:5432/hindsight\n")
	if llmKey != "" {
		api.WriteString("HINDSIGHT_API_LLM_API_KEY=" + llmKey + "\n")
	}
	if err := writeFile(dir, APIEnvFile, []byte(api.String())); err != nil {
		return err
	}
	return writeFile(dir, DBEnvFile, []byte("POSTGRES_PASSWORD="+pw+"\n"))
}

// Prepare runs EnsureKey and WriteEnv, then writes dir/compose.yaml (0600).
func Prepare(o Options, llmKey string) error {
	doc, err := Compose(o)
	if err != nil {
		return err
	}
	if err := WriteEnv(o.Dir, llmKey); err != nil {
		return err
	}
	return writeFile(o.Dir, ComposeFile, doc)
}

// ComposeArgs is the docker argv (without "docker") for a compose
// subcommand of o: compose -p <project> -f <dir>/compose.yaml <sub...>.
func ComposeArgs(o Options, sub ...string) []string {
	args := []string{"compose", "-p", o.project(), "-f", filepath.Join(o.Dir, ComposeFile)}
	return append(args, sub...)
}

// Up runs Prepare, then `docker compose ... up -d --wait --wait-timeout 300`.
// It is for tests and `aiman memory engine up`; the unit uses Run.
func Up(ctx context.Context, o Options, llmKey string) error {
	if err := Prepare(o, llmKey); err != nil {
		return err
	}
	return docker(ctx, o, "up", "-d", "--wait", "--wait-timeout", strconv.Itoa(upWaitSeconds))
}

// Down runs `docker compose ... down`, with -v when volumes is true.
func Down(ctx context.Context, o Options, volumes bool) error {
	if err := checkDir(o.Dir); err != nil {
		return err
	}
	sub := []string{"down"}
	if volumes {
		sub = append(sub, "-v")
	}
	return docker(ctx, o, sub...)
}

// Run runs Prepare, then `docker compose ... up --abort-on-container-exit
// --remove-orphans` in the foreground, and returns when compose exits. A
// SIGTERM to the process stops compose, which stops the containers: when
// ctx ends, Run sends compose SIGTERM and waits for it.
func Run(ctx context.Context, o Options, llmKey string) error {
	if err := Prepare(o, llmKey); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "docker", ComposeArgs(o, "up", "--abort-on-container-exit", "--remove-orphans")...) //nolint:gosec // G204: fixed binary; args are the project, the compose path and constants
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = stopWait
	return cmd.Run()
}

func docker(ctx context.Context, o Options, sub ...string) error {
	cmd := exec.CommandContext(ctx, "docker", ComposeArgs(o, sub...)...) //nolint:gosec // G204: fixed binary; args are the project, the compose path and constants
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker compose %s: %w: %s", sub[0], err, tail(out))
	}
	return nil
}

// tail keeps the last lines of compose output for an error.
func tail(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	return strings.Join(lines, "\n")
}

// Health asks GET <baseURL>/health with "Authorization: Bearer <key>" under
// a 3s timeout (or ctx's, when shorter). A 200 is nil. Anything else is an
// error naming the status, never the key or the body.
func Health(ctx context.Context, baseURL, key string) error {
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/health", nil)
	if err != nil {
		return errors.New("memory engine health: bad base URL")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		// The URL holds no secret; the transport error names only the address.
		return fmt.Errorf("memory engine health: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("memory engine health: status %d", resp.StatusCode)
	}
	return nil
}

func ensureDir(dir string) error {
	if err := checkDir(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("memory engine: create dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: a directory needs its search bit; 0700 is owner only
		return fmt.Errorf("memory engine: set dir mode: %w", err)
	}
	return nil
}

// ensureSecret returns dir/name, creating it with 32 random bytes as
// base64url when it is missing or empty.
func ensureSecret(dir, name string) (string, error) {
	p := filepath.Join(dir, name)
	raw, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("memory engine: read %s: %w", name, err)
	}
	if v := strings.TrimSpace(string(raw)); v != "" {
		if err := os.Chmod(p, 0o600); err != nil {
			return "", fmt.Errorf("memory engine: set %s mode: %w", name, err)
		}
		return v, nil
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("memory engine: random %s: %w", name, err)
	}
	v := base64.RawURLEncoding.EncodeToString(b)
	if err := writeFile(dir, name, []byte(v)); err != nil {
		return "", err
	}
	return v, nil
}

// writeFile writes dir/name with mode 0600 through a temp file and rename.
// Errors name the file, never its contents.
func writeFile(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, "."+name+".tmp-*")
	if err != nil {
		return fmt.Errorf("memory engine: write %s: %w", name, err)
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("memory engine: write %s: %w", name, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("memory engine: write %s: %w", name, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("memory engine: write %s: %w", name, err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		return fmt.Errorf("memory engine: write %s: %w", name, err)
	}
	return nil
}
