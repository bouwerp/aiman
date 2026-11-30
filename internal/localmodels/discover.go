package localmodels

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/infra/config"
)

const (
	discoverTimeout = 5 * time.Second
	discoverMaxBody = 4 << 20
	// DefaultContext and DefaultOutput fill a model that names none.
	DefaultContext = 32768
	DefaultOutput  = 8192
)

// Discover asks an OpenAI-compatible server for its models: GET
// <base_url>/models, and llama.cpp's /props for the context size, which is
// used only when the server lists exactly one model. With api_key_env the
// requests carry that variable from this process's environment as a bearer
// token; its value never reaches an error or a log.
func Discover(ctx context.Context, m config.LocalModel) ([]config.LocalModelEntry, error) {
	base := strings.TrimRight(m.BaseURL, "/")
	var models struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := getJSON(ctx, base+"/models", m.APIKeyEnv, &models); err != nil {
		return nil, fmt.Errorf("local model %s: %w", m.Name, err)
	}
	var out []config.LocalModelEntry
	for _, d := range models.Data {
		if id := strings.TrimSpace(d.ID); id != "" {
			out = append(out, config.LocalModelEntry{ID: id})
		}
	}
	if len(out) == 1 {
		var props struct {
			Settings struct {
				NCtx int `json:"n_ctx"`
			} `json:"default_generation_settings"`
		}
		if err := getJSON(ctx, strings.TrimSuffix(base, "/v1")+"/props", m.APIKeyEnv, &props); err == nil && props.Settings.NCtx > 0 {
			out[0].Context = props.Settings.NCtx
		}
	}
	return out, nil
}

func getJSON(ctx context.Context, url, keyEnv string, v any) error {
	ctx, cancel := context.WithTimeout(ctx, discoverTimeout)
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
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, discoverMaxBody)).Decode(v); err != nil {
		return fmt.Errorf("GET %s: %w", url, err)
	}
	return nil
}
