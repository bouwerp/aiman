package server

import (
	"os"
	"strings"
	"testing"
)

// Acceptance test for phone-local-models piece A: the endpoint schema is
// written out field by field. Do not edit.
func TestOpenAPILocalModelEndpointSchema(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	i := strings.Index(s, "\n    LocalModelEndpoint:\n")
	if i < 0 {
		t.Fatal("components.schemas.LocalModelEndpoint missing")
	}
	block := s[i+1:]
	if j := strings.Index(block[5:], "\n    "); j >= 0 {
		// cut at the next schema at the same indent
		for k := j + 5; k < len(block); {
			nl := strings.Index(block[k:], "\n    ")
			if nl < 0 {
				break
			}
			if block[k+nl+5] != ' ' {
				block = block[:k+nl]
				break
			}
			k += nl + 1
		}
	}
	for _, f := range []string{"id:", "name:", "base_url:", "kind:", "source:", "enabled:", "lean:", "reachable:", "models:", "observed:", "provider:", "applied:"} {
		if !strings.Contains(block, "        "+f) {
			t.Errorf("LocalModelEndpoint lacks property %s", f)
		}
	}
	for _, ref := range []string{"LocalModelsResult", "LocalModelResult"} {
		k := strings.Index(s, "\n    "+ref+":\n")
		if k < 0 || !strings.Contains(s[k:k+2500], "#/components/schemas/LocalModelEndpoint") {
			t.Errorf("%s must reference LocalModelEndpoint", ref)
		}
	}
}
