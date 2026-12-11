package engine

import (
	"fmt"
	"maps"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Hindsight settings shared by the api and the worker.
const (
	tenantExtension = "hindsight_api.extensions.builtin.tenant:ApiKeyTenantExtension"
	pgUser          = "hindsight"
	pgDB            = "hindsight"
	pgVolume        = "aiman-memory-pg"
)

// liveCheck asks the api's /health/live, which needs no key and no database,
// with the image's own Python (the image has no curl).
const liveCheck = "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8888/health/live', timeout=3)"

type projectFile struct {
	Name     string              `yaml:"name"`
	Services map[string]svc      `yaml:"services"`
	Volumes  map[string]struct{} `yaml:"volumes"`
}

type svc struct {
	Image           string                `yaml:"image"`
	PullPolicy      string                `yaml:"pull_policy"`
	Command         []string              `yaml:"command,omitempty"`
	Ports           []string              `yaml:"ports,omitempty"`
	EnvFile         []string              `yaml:"env_file"`
	User            string                `yaml:"user,omitempty"`
	Environment     map[string]string     `yaml:"environment"`
	Volumes         []string              `yaml:"volumes,omitempty"`
	DependsOn       map[string]dependency `yaml:"depends_on,omitempty"`
	Healthcheck     *healthcheck          `yaml:"healthcheck,omitempty"`
	MemLimit        string                `yaml:"mem_limit"`
	Cpus            string                `yaml:"cpus"`
	StopGracePeriod string                `yaml:"stop_grace_period,omitempty"`
}

type dependency struct {
	Condition string `yaml:"condition"`
}

type healthcheck struct {
	Test        []string `yaml:"test"`
	Interval    string   `yaml:"interval"`
	Timeout     string   `yaml:"timeout"`
	Retries     int      `yaml:"retries"`
	StartPeriod string   `yaml:"start_period,omitempty"`
}

// Compose returns the compose file for o. It never reads or holds a secret:
// every secret reaches the containers through the env files.
func Compose(o Options) ([]byte, error) {
	if err := checkDir(o.Dir); err != nil {
		return nil, err
	}
	apiEnvFile := filepath.Join(o.Dir, APIEnvFile)
	hsEnv := map[string]string{
		"HINDSIGHT_API_LLM_PROVIDER":          o.llmProvider(),
		"HINDSIGHT_API_LLM_MODEL":             o.llmModel(),
		"HINDSIGHT_API_LLM_MAX_CONCURRENT":    strconv.Itoa(LLMMaxConcurrent),
		"HINDSIGHT_API_TENANT_EXTENSION":      tenantExtension,
		"HINDSIGHT_API_MCP_ENABLED":           "false",
		"HINDSIGHT_API_SKIP_LLM_VERIFICATION": "true",
	}
	apiEnv := maps.Clone(hsEnv)
	apiEnv["HINDSIGHT_API_WORKER_ENABLED"] = "false"
	maps.Copy(apiEnv, recallEnv) // recall latency block, below
	workerEnv := maps.Clone(hsEnv)
	workerEnv["HINDSIGHT_API_WORKER_ID"] = WorkerID
	login := loginSettings(o)
	maps.Copy(apiEnv, login.env)
	maps.Copy(workerEnv, login.env)
	onDB := map[string]dependency{"db": {Condition: "service_healthy"}}

	doc := projectFile{
		Name: o.project(),
		Services: map[string]svc{
			"api": {
				Image:       HindsightImage,
				Ports:       []string{fmt.Sprintf("127.0.0.1:%d:%d", o.port(), apiPort)},
				EnvFile:     []string{apiEnvFile},
				Environment: apiEnv,
				DependsOn:   onDB,
				Healthcheck: &healthcheck{
					Test:        []string{"CMD", "python3", "-c", liveCheck},
					Interval:    "10s",
					Timeout:     "5s",
					Retries:     30,
					StartPeriod: "60s",
				},
				User:     login.user,
				Volumes:  login.volumes,
				MemLimit: login.apiMem,
				Cpus:     apiCPUs,
			},
			"worker": {
				Image:           HindsightImage,
				Command:         []string{"hindsight-worker", "--worker-id", WorkerID},
				EnvFile:         []string{apiEnvFile},
				Environment:     workerEnv,
				DependsOn:       onDB,
				User:            login.user,
				Volumes:         login.volumes,
				MemLimit:        login.workerMem,
				Cpus:            "1.0",
				StopGracePeriod: "75s",
			},
			"db": {
				Image:       PostgresImage,
				EnvFile:     []string{filepath.Join(o.Dir, DBEnvFile)},
				Environment: map[string]string{"POSTGRES_USER": pgUser, "POSTGRES_DB": pgDB},
				Volumes:     []string{pgVolume + ":/var/lib/postgresql/data"},
				Healthcheck: &healthcheck{
					Test:     []string{"CMD", "pg_isready", "-U", pgUser, "-d", pgDB},
					Interval: "5s",
					Timeout:  "5s",
					Retries:  30,
				},
				MemLimit: "500m",
				Cpus:     "0.5",
			},
		},
		Volumes: map[string]struct{}{pgVolume: {}},
	}
	for name, s := range doc.Services {
		// missing: a restart never pulls; the reconciler pulls before it
		// restarts an upgraded engine (spec 14.3 rule 9).
		s.PullPolicy = "missing"
		doc.Services[name] = escape(s)
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("memory engine: compose: %w", err)
	}
	return out, nil
}

// containerHome is HOME in the api and worker for a login provider: the
// image's home, whose model cache is world-readable.
const containerHome = "/home/hindsight"

// login is what a login provider adds to the api and the worker (15.3).
type login struct {
	env               map[string]string
	volumes           []string
	user              string
	apiMem, workerMem string
}

// loginSettings is the provider's env, mounts, user and limits. The
// copies are 0600 and owned by serve's user, so a login provider runs as
// that uid. Mounts are directories: a copy is replaced by rename, which a
// single-file bind mount would not see.
func loginSettings(o Options) login {
	l := login{apiMem: "1200m", workerMem: "1300m"}
	p := o.llmProvider()
	if !isLoginProvider(p) {
		return l
	}
	own := o.LLMSource == SourceOwn
	l.user = o.user()
	l.env = map[string]string{"HOME": containerHome}
	switch p {
	case ProviderClaudeCode:
		// Every call starts a claude CLI child; retain runs in the worker.
		l.apiMem, l.workerMem = "1600m", "1700m"
		if !own { // an own token reaches the engine through api.env
			l.volumes = []string{filepath.Join(o.Dir, MirrorClaudeDir) + ":" + containerHome + "/.claude:ro"}
		}
	case ProviderCodex:
		l.env["HINDSIGHT_API_LLM_CODEX_HOME"] = "/creds/codex"
		if own { // Hindsight persists the rotated grant
			l.volumes = []string{filepath.Join(o.Dir, OwnCodexDir) + ":/creds/codex"}
		} else {
			l.volumes = []string{filepath.Join(o.Dir, MirrorCodexDir) + ":/creds/codex:ro"}
		}
	case ProviderXAI:
		// Read-write in both cases: Hindsight writes its lock and a
		// quarantined store beside the store.
		l.env["HINDSIGHT_API_XAI_OAUTH_TOKEN_PATH"] = "/creds/xai/" + XAIStoreFile
		src := MirrorXAIDir
		if own {
			src = OwnXAIDir
		}
		l.volumes = []string{filepath.Join(o.Dir, src) + ":/creds/xai"}
	}
	return l
}

// escape writes every literal $ as $$, so compose passes it to the
// container instead of interpolating it from the caller's environment.
func escape(s svc) svc {
	esc := func(v string) string { return strings.ReplaceAll(v, "$", "$$") }
	escAll := func(in []string) []string {
		if in == nil {
			return nil
		}
		out := make([]string, len(in))
		for i, v := range in {
			out[i] = esc(v)
		}
		return out
	}
	s.Command = escAll(s.Command)
	s.EnvFile = escAll(s.EnvFile)
	s.Volumes = escAll(s.Volumes)
	env := make(map[string]string, len(s.Environment))
	for k, v := range s.Environment {
		env[k] = esc(v)
	}
	s.Environment = env
	if s.Healthcheck != nil {
		h := *s.Healthcheck
		h.Test = escAll(h.Test)
		s.Healthcheck = &h
	}
	return s
}

// ---- Recall latency (B4). Kept apart from the provider settings above. ----
//
// A recall's time is almost all the local cross-encoder (hindsight-ai/hs-rerank-1)
// on CPU: about 55 ms per candidate on 2 CPUs and over 100 ms on 1, and
// Hindsight reranks up to 300 fused candidates by default. On a bank of 300
// notes that was a 31 s p50 recall against a 3 s hook budget. Thirty
// candidates cut at 128 tokens each, scored in length-sorted batches on 2
// CPUs, measured 1.4 s p50 and 1.7 s p95 on the same bank. The cap also bounds
// the result count, which a 1500-token recall budget never exceeds. The api
// idles between recalls, so its second CPU costs nothing at rest.
const apiCPUs = "2.0"

var recallEnv = map[string]string{
	"HINDSIGHT_API_RERANKER_MAX_CANDIDATES":           "30",
	"HINDSIGHT_API_RERANKER_MAX_TOKENS_PER_CANDIDATE": "128",
	"HINDSIGHT_API_RERANKER_LOCAL_BUCKET_BATCHING":    "true",
}
