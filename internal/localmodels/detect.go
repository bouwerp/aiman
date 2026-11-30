package localmodels

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/infra/config"
)

// DetectPorts are the loopback ports Detect probes by default.
var DetectPorts = []int{8080, 11434, 1234, 8000}

const (
	probeTimeout = time.Second
	probeMaxBody = 1 << 20
)

// Probe discovers a server's kind and model list at baseURL. keyRef is an
// environment variable name whose value is sent as a bearer token when set.
type Probe func(ctx context.Context, baseURL, keyRef string) (kind string, models []config.LocalModelEntry, err error)

// HTTPProbe asks an OpenAI-compatible server for its models and kind. It uses
// no proxy and never follows redirects. An authenticated request also never
// follows a redirect. Each request has a 1 s timeout and a 1 MiB body cap.
func HTTPProbe(ctx context.Context, baseURL, keyRef string) (string, []config.LocalModelEntry, error) {
	base := strings.TrimRight(baseURL, "/")
	var models struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := probeGET(ctx, base+"/models", keyRef, &models); err != nil {
		return "", nil, err
	}
	var out []config.LocalModelEntry
	for _, d := range models.Data {
		if id := strings.TrimSpace(d.ID); id != "" {
			out = append(out, config.LocalModelEntry{ID: id})
		}
	}
	kind, ctxSize := probeKind(ctx, base, keyRef)
	if kind == "llamacpp" && len(out) == 1 && ctxSize > 0 {
		out[0].Context = ctxSize
	}
	return kind, out, nil
}

func probeKind(ctx context.Context, base, keyRef string) (kind string, nCtx int) {
	root := strings.TrimSuffix(base, "/v1")
	var props struct {
		Settings struct {
			NCtx int `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	if err := probeGET(ctx, root+"/props", keyRef, &props); err == nil {
		return "llamacpp", props.Settings.NCtx
	}
	var tags struct {
		Models []any `json:"models"`
	}
	if err := probeGET(ctx, root+"/api/tags", keyRef, &tags); err == nil {
		return "ollama", 0
	}
	var lm struct {
		Data []any `json:"data"`
	}
	if err := probeGET(ctx, root+"/api/v1/models", keyRef, &lm); err == nil {
		return "lmstudio", 0
	}
	var health struct {
		OwnedBy string `json:"owned_by"`
	}
	if err := probeGET(ctx, root+"/health", keyRef, &health); err == nil && strings.EqualFold(health.OwnedBy, "vllm") {
		return "vllm", 0
	}
	return "openai", 0
}

func probeGET(ctx context.Context, url, keyEnv string, v any) error {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("GET %s: bad URL", url)
	}
	if keyEnv != "" {
		if key := os.Getenv(keyEnv); key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	resp, err := probeClient.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, probeMaxBody)).Decode(v); err != nil {
		return fmt.Errorf("GET %s: %w", url, err)
	}
	return nil
}

// probeClient never uses a proxy and never follows redirects.
var probeClient = &http.Client{
	Timeout: probeTimeout,
	Transport: &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout: probeTimeout,
		}).DialContext,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}
