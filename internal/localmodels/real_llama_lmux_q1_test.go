//go:build lmux_q1_real

package localmodels

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Real check against the host's llama-server on 127.0.0.1:8080. Uses a temp
// home so ~/.pi, ~/.qwen and ~/.aiman are never touched.
func TestLMUXRealLlamaServer(t *testing.T) {
	home := t.TempDir()
	// Apply writes Pi only when ~/.pi already exists (real Pi install).
	if err := os.MkdirAll(filepath.Join(home, ".pi"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := NewReconciler(ReconcilerOptions{Home: home, Ports: []int{8080}})
	ctx := context.Background()
	st, err := r.Detect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Endpoints) != 1 {
		t.Fatalf("detect endpoints = %+v", st.Endpoints)
	}
	e := st.Endpoints[0]
	if e.Enabled || e.Kind != "llamacpp" || e.Source != "detected" || e.Provider != "aiman-llamacpp" {
		t.Fatalf("candidate = %+v", e)
	}
	on := true
	e, err = r.Set(ctx, SetRequest{ID: e.ID, Enabled: &on})
	if err != nil {
		t.Fatal(err)
	}
	if !e.Enabled || !e.Applied.OK {
		t.Fatalf("enable = %+v", e)
	}
	pi := filepath.Join(home, ".pi", "agent", "models.json")
	oc := filepath.Join(home, ".aiman", "opencode", "providers.json")
	for _, p := range []string{pi, oc} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "aiman-llamacpp") {
			t.Fatalf("%s missing aiman-llamacpp: %s", p, b)
		}
	}
	off := false
	if _, err := r.Set(ctx, SetRequest{ID: e.ID, Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{pi, oc} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "aiman-llamacpp") {
			t.Fatalf("%s still has aiman-llamacpp after disable", p)
		}
	}
}
