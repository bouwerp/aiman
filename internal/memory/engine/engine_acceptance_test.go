package engine

// Acceptance tests for the shared-memory design (piece M1). Do not edit.
//
// Contract: docs/specs/shared-memory.md section 3. These tests need no
// Docker and no network.

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/bouwerp/aiman/internal/infra/config"
)

type composeDoc struct {
	Name     string                    `yaml:"name"`
	Services map[string]composeService `yaml:"services"`
}

type composeService struct {
	Image       string    `yaml:"image"`
	Ports       []string  `yaml:"ports"`
	EnvFile     yaml.Node `yaml:"env_file"`
	Environment yaml.Node `yaml:"environment"`
	Command     yaml.Node `yaml:"command"`
	MemLimit    string    `yaml:"mem_limit"`
	Cpus        yaml.Node `yaml:"cpus"`
	Restart     string    `yaml:"restart"`
}

func compose(t *testing.T, o Options) (composeDoc, string) {
	t.Helper()
	out, err := Compose(o)
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	var doc composeDoc
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatalf("compose is not YAML: %v\n%s", err, out)
	}
	return doc, string(out)
}

// env reads a compose environment block in either map or list form.
func env(t *testing.T, n yaml.Node) map[string]string {
	t.Helper()
	m := map[string]string{}
	switch n.Kind {
	case 0:
	case yaml.MappingNode:
		if err := n.Decode(&m); err != nil {
			t.Fatalf("environment map: %v", err)
		}
	case yaml.SequenceNode:
		var list []string
		if err := n.Decode(&list); err != nil {
			t.Fatalf("environment list: %v", err)
		}
		for _, kv := range list {
			k, v, _ := strings.Cut(kv, "=")
			m[k] = v
		}
	default:
		t.Fatalf("environment has kind %v", n.Kind)
	}
	return m
}

// strs reads a string or a list of strings.
func strs(t *testing.T, n yaml.Node) []string {
	t.Helper()
	switch n.Kind {
	case 0:
		return nil
	case yaml.ScalarNode:
		return []string{n.Value}
	case yaml.SequenceNode:
		var list []string
		if err := n.Decode(&list); err != nil {
			t.Fatalf("list: %v", err)
		}
		return list
	}
	t.Fatalf("unexpected node kind %v", n.Kind)
	return nil
}

func memDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), ".aiman", "memory")
}

func TestEngineComposeServicesAndLoopback(t *testing.T) {
	dir := memDir(t)
	doc, raw := compose(t, Options{Dir: dir})
	if doc.Name != "aiman-memory" || Project != "aiman-memory" {
		t.Errorf("project name %q (const %q), want aiman-memory", doc.Name, Project)
	}
	var names []string
	for n := range doc.Services {
		names = append(names, n)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"api", "db", "worker"}) {
		t.Fatalf("services %v, want api, db, worker", names)
	}
	if got := doc.Services["api"].Ports; !slices.Equal(got, []string{"127.0.0.1:18888:8888"}) {
		t.Errorf("api ports %v, want [127.0.0.1:18888:8888]", got)
	}
	for _, n := range []string{"worker", "db"} {
		if len(doc.Services[n].Ports) != 0 {
			t.Errorf("%s publishes ports %v", n, doc.Services[n].Ports)
		}
	}
	for n, s := range doc.Services {
		if s.Restart != "" {
			t.Errorf("%s has restart %q; the unit restarts the project", n, s.Restart)
		}
	}
	if strings.Contains(raw, "0.0.0.0:") {
		t.Errorf("compose binds a wildcard address:\n%s", raw)
	}

	doc, _ = compose(t, Options{Dir: dir, Port: 19123, Project: "aiman-memory-test"})
	if doc.Name != "aiman-memory-test" {
		t.Errorf("project override %q", doc.Name)
	}
	if got := doc.Services["api"].Ports; !slices.Equal(got, []string{"127.0.0.1:19123:8888"}) {
		t.Errorf("api ports with Port 19123: %v", got)
	}
}

var digestRef = regexp.MustCompile(`^[a-z0-9./_-]+(:[A-Za-z0-9._-]+)?@sha256:[0-9a-f]{64}$`)

func TestEnginePinsEveryImageByDigest(t *testing.T) {
	for _, img := range []string{HindsightImage, PostgresImage} {
		if !digestRef.MatchString(img) {
			t.Errorf("image constant %q is not pinned by digest", img)
		}
	}
	if !strings.HasPrefix(PostgresImage, "pgvector/pgvector:pg17@") {
		t.Errorf("postgres image %q is not pgvector pg17", PostgresImage)
	}
	if strings.Contains(HindsightImage, "hindsight.ai") {
		t.Errorf("hindsight image %q names a hindsight.ai host", HindsightImage)
	}
	doc, _ := compose(t, Options{Dir: memDir(t)})
	for n, s := range doc.Services {
		if !digestRef.MatchString(s.Image) {
			t.Errorf("service %s image %q is not pinned by digest", n, s.Image)
		}
	}
	if doc.Services["api"].Image != HindsightImage || doc.Services["worker"].Image != HindsightImage {
		t.Errorf("api/worker images %q %q, want %q", doc.Services["api"].Image, doc.Services["worker"].Image, HindsightImage)
	}
	if doc.Services["db"].Image != PostgresImage {
		t.Errorf("db image %q, want %q", doc.Services["db"].Image, PostgresImage)
	}
}

func TestEngineComposeEnvironment(t *testing.T) {
	doc, _ := compose(t, Options{Dir: memDir(t)})
	if LLMMaxConcurrent != 2 {
		t.Errorf("LLMMaxConcurrent = %d, want 2", LLMMaxConcurrent)
	}
	for _, n := range []string{"api", "worker"} {
		e := env(t, doc.Services[n].Environment)
		for k, want := range map[string]string{
			"HINDSIGHT_API_LLM_MAX_CONCURRENT": "2",
			"HINDSIGHT_API_TENANT_EXTENSION":   "hindsight_api.extensions.builtin.tenant:ApiKeyTenantExtension",
			"HINDSIGHT_API_MCP_ENABLED":        "false",
			"HINDSIGHT_API_LLM_PROVIDER":       "anthropic",
			"HINDSIGHT_API_LLM_MODEL":          "claude-haiku-5-5",
		} {
			if e[k] != want {
				t.Errorf("%s %s = %q, want %q", n, k, e[k], want)
			}
		}
		for k := range e {
			if strings.HasSuffix(k, "_BASE_URL") || strings.HasSuffix(k, "_API_KEY") || k == "HINDSIGHT_API_DATABASE_URL" {
				t.Errorf("%s sets %s inline; it belongs in the env file", n, k)
			}
		}
	}
	if e := env(t, doc.Services["api"].Environment); e["HINDSIGHT_API_WORKER_ENABLED"] != "false" {
		t.Errorf("api runs the internal worker: %q", e["HINDSIGHT_API_WORKER_ENABLED"])
	}
	if cmd := strings.Join(strs(t, doc.Services["worker"].Command), " "); !strings.Contains(cmd, "hindsight-worker") {
		t.Errorf("worker command %q does not run hindsight-worker", cmd)
	}

	doc, _ = compose(t, Options{Dir: memDir(t), LLMProvider: "none", LLMModel: "x"})
	if e := env(t, doc.Services["api"].Environment); e["HINDSIGHT_API_LLM_PROVIDER"] != "none" || e["HINDSIGHT_API_LLM_MODEL"] != "x" {
		t.Errorf("LLM override not applied: %v", e)
	}
}

func TestEngineComposeHoldsNoSecret(t *testing.T) {
	dir := memDir(t)
	const llmKey = "sk-ant-api03-acceptance-test-llm-key-value"
	if err := Prepare(Options{Dir: dir}, llmKey); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	key, err := EnsureKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	pw, err := os.ReadFile(filepath.Join(dir, "db-password"))
	if err != nil || len(strings.TrimSpace(string(pw))) < 20 {
		t.Fatalf("db-password: %v (%d bytes)", err, len(pw))
	}
	written, err := os.ReadFile(filepath.Join(dir, ComposeFile))
	if err != nil {
		t.Fatalf("Prepare wrote no compose file: %v", err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, ComposeFile)); fi.Mode().Perm() != 0o600 {
		t.Errorf("compose file mode %v, want 0600", fi.Mode().Perm())
	}
	_, raw := compose(t, Options{Dir: dir})
	for name, text := range map[string]string{"Compose": raw, "compose.yaml": string(written)} {
		for what, secret := range map[string]string{"API key": key, "LLM key": llmKey, "db password": strings.TrimSpace(string(pw))} {
			if strings.Contains(text, secret) {
				t.Errorf("%s holds the %s", name, what)
			}
		}
		if strings.Contains(strings.ToLower(text), "hindsight.ai") {
			t.Errorf("%s names a hindsight.ai URL:\n%s", name, text)
		}
		if strings.Contains(text, "postgresql://") {
			t.Errorf("%s holds a database URL", name)
		}
	}
	doc, _ := compose(t, Options{Dir: dir})
	for _, n := range []string{"api", "worker", "db"} {
		files := strs(t, doc.Services[n].EnvFile)
		if len(files) == 0 {
			t.Errorf("%s has no env_file", n)
		}
		for _, f := range files {
			if !filepath.IsAbs(f) || filepath.Dir(f) != dir {
				t.Errorf("%s env_file %q is not an absolute path in %s", n, f, dir)
			}
		}
	}
}

// size parses a compose memory value such as 1200m or 1g.
func size(t *testing.T, v string) int64 {
	t.Helper()
	v = strings.ToLower(strings.TrimSpace(v))
	mult := int64(1)
	switch {
	case strings.HasSuffix(v, "g"):
		mult, v = 1<<30, strings.TrimSuffix(v, "g")
	case strings.HasSuffix(v, "m"):
		mult, v = 1<<20, strings.TrimSuffix(v, "m")
	case strings.HasSuffix(v, "k"):
		mult, v = 1<<10, strings.TrimSuffix(v, "k")
	case strings.HasSuffix(v, "b"):
		v = strings.TrimSuffix(v, "b")
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		t.Fatalf("mem_limit %q does not parse", v)
	}
	return n * mult
}

func TestEngineComposeLimits(t *testing.T) {
	doc, _ := compose(t, Options{Dir: memDir(t)})
	var sum int64
	for n, s := range doc.Services {
		if s.MemLimit == "" {
			t.Errorf("%s has no mem_limit", n)
			continue
		}
		sum += size(t, s.MemLimit)
		if s.Cpus.Value == "" {
			t.Errorf("%s has no cpus limit", n)
		}
	}
	if sum > 3<<30 {
		t.Errorf("mem_limit sum %d is over 3G", sum)
	}
}

func TestEngineRefusesRelativeDir(t *testing.T) {
	for _, d := range []string{"", "memory", "./x"} {
		if _, err := Compose(Options{Dir: d}); err == nil {
			t.Errorf("Compose accepted Dir %q", d)
		}
		if err := Prepare(Options{Dir: d}, ""); err == nil {
			t.Errorf("Prepare accepted Dir %q", d)
		}
	}
}

func TestEngineEnsureKey(t *testing.T) {
	dir := memDir(t)
	key, err := EnsureKey(dir)
	if err != nil {
		t.Fatalf("EnsureKey: %v", err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v err %v, want 0700", fi.Mode().Perm(), err)
	}
	fi, err := os.Stat(filepath.Join(dir, KeyFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode %v err %v, want 0600", fi.Mode().Perm(), err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(key)
	if err != nil || len(raw) != 32 || len(key) != 43 {
		t.Fatalf("key is not 32 bytes of base64url (len %d, err %v)", len(key), err)
	}
	onDisk, _ := os.ReadFile(filepath.Join(dir, KeyFile))
	if string(onDisk) != key {
		t.Errorf("key file does not hold exactly the key (no newline)")
	}
	again, err := EnsureKey(dir)
	if err != nil || again != key {
		t.Fatalf("second EnsureKey returned another key (err %v)", err)
	}

	// An existing dir with wider modes is narrowed; the key survives.
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if again, err := EnsureKey(dir); err != nil || again != key {
		t.Fatalf("EnsureKey on a 0755 dir: err %v, same key %v", err, again == key)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v after EnsureKey, want 0700", fi.Mode().Perm())
	}
}

func TestEngineWriteEnv(t *testing.T) {
	dir := memDir(t)
	if err := WriteEnv(dir, "sk-ant-llm"); err != nil {
		t.Fatalf("WriteEnv: %v", err)
	}
	key, _ := EnsureKey(dir)
	read := func(name string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode %v err %v, want 0600", name, fi.Mode().Perm(), err)
		}
		b, _ := os.ReadFile(p)
		return string(b)
	}
	api, db := read(APIEnvFile), read(DBEnvFile)
	if !strings.Contains(api, "HINDSIGHT_API_TENANT_API_KEY="+key+"\n") {
		t.Errorf("api.env lacks the tenant key line")
	}
	if !strings.Contains(api, "HINDSIGHT_API_LLM_API_KEY=sk-ant-llm\n") {
		t.Errorf("api.env lacks the LLM key line")
	}
	if !strings.Contains(api, "HINDSIGHT_API_DATABASE_URL=postgresql://") {
		t.Errorf("api.env lacks the database URL")
	}
	if !strings.Contains(db, "POSTGRES_PASSWORD=") || strings.Contains(db, key) {
		t.Errorf("db.env must hold the password and not the API key")
	}

	if err := WriteEnv(dir, ""); err != nil {
		t.Fatal(err)
	}
	if api2 := read(APIEnvFile); strings.Contains(api2, "HINDSIGHT_API_LLM_API_KEY") {
		t.Errorf("an empty LLM key still writes a key line")
	}
	if db2 := read(DBEnvFile); db2 != db {
		t.Errorf("the database password changed between writes")
	}
}

func TestEngineComposeArgs(t *testing.T) {
	dir := memDir(t)
	got := ComposeArgs(Options{Dir: dir}, "up", "-d")
	want := []string{"compose", "-p", "aiman-memory", "-f", filepath.Join(dir, "compose.yaml"), "up", "-d"}
	if !slices.Equal(got, want) {
		t.Fatalf("ComposeArgs = %v, want %v", got, want)
	}
	if got := ComposeArgs(Options{Dir: dir, Project: "p2"}, "down"); got[2] != "p2" {
		t.Errorf("project override not used: %v", got)
	}
}

func TestEngineDefaults(t *testing.T) {
	if got := DefaultDir("/home/u"); got != "/home/u/.aiman/memory" {
		t.Errorf("DefaultDir = %q", got)
	}
	if got := BaseURL(18888); got != "http://127.0.0.1:18888" {
		t.Errorf("BaseURL = %q", got)
	}
	if DefaultPort != 18888 {
		t.Errorf("DefaultPort %d, want 18888", DefaultPort)
	}
	if config.DefaultMemoryPort != DefaultPort {
		t.Errorf("config.DefaultMemoryPort %d differs from DefaultPort %d", config.DefaultMemoryPort, DefaultPort)
	}
	if DefaultLLMModel != config.DefaultMemoryLLMModel || DefaultLLMProvider != config.DefaultMemoryLLMProvider {
		t.Errorf("LLM defaults differ: engine %s/%s, config %s/%s", DefaultLLMProvider, DefaultLLMModel, config.DefaultMemoryLLMProvider, config.DefaultMemoryLLMModel)
	}
}

func TestEngineHealth(t *testing.T) {
	const key = "acceptance-health-key-0123456789"
	status := http.StatusOK
	var sawPath, sawAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawPath, sawAuth = r.URL.Path, r.Header.Get("Authorization")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"status":"x","echo":"` + key + `"}`))
	}))
	defer srv.Close()

	if err := Health(context.Background(), srv.URL, key); err != nil {
		t.Fatalf("Health on 200: %v", err)
	}
	if sawPath != "/health" || sawAuth != "Bearer "+key {
		t.Errorf("Health asked %q with auth %q", sawPath, sawAuth)
	}
	status = http.StatusServiceUnavailable
	err := Health(context.Background(), srv.URL, key)
	if err == nil {
		t.Fatal("Health on 503 is nil")
	}
	if strings.Contains(err.Error(), key) {
		t.Errorf("Health error quotes the key or body: %v", err)
	}
	if !strings.Contains(err.Error(), "503") {
		t.Errorf("Health error does not name the status: %v", err)
	}
	srv.Close()
	if err := Health(context.Background(), srv.URL, key); err == nil {
		t.Error("Health on a closed server is nil")
	}
}
