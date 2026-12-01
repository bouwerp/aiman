package localmodels

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/infra/config"
)

// Acceptance test for phone-local-models piece A: the RPC answers snake_case
// keys, the names api/openapi.yaml documents. Do not edit.
func TestEndpointStateJSONKeys(t *testing.T) {
	e := EndpointState{
		HostEndpoint: config.HostEndpoint{
			ID: "llamacpp", Name: "P4s", BaseURL: "http://127.0.0.1:8080/v1", Kind: "llamacpp", Source: "detected",
			Enabled: true, Lean: true, KeyRef: "K", Reachable: true,
			Models:   []config.LocalModelEntry{{ID: "m"}},
			Observed: []config.LocalModelEntry{{ID: "o", Context: 114688}},
		},
		Provider: "aiman-llamacpp",
		Applied:  Applied{OK: true, At: time.Unix(0, 0).UTC()},
	}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"id", "name", "base_url", "kind", "source", "enabled", "lean", "key_ref", "models", "observed", "reachable", "provider", "applied"} {
		if _, ok := m[k]; !ok {
			t.Errorf("key %q missing in %s", k, raw)
		}
	}
	for k := range m {
		if strings.ToLower(k) != k {
			t.Errorf("key %q is not lower case: %s", k, raw)
		}
	}
	var back EndpointState
	if err := json.Unmarshal(raw, &back); err != nil || back.BaseURL != e.BaseURL || back.Observed[0].Context != 114688 {
		t.Fatalf("round trip = %+v %v", back, err)
	}
}
