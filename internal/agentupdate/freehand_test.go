package agentupdate

import "testing"

func TestJSONPath(t *testing.T) {
	obj := map[string]any{"a": map[string]any{"b": "1.0"}, "c": "2.0", "d": 3}
	for path, want := range map[string]string{"a.b": "1.0", "c": "2.0", "a.x": "", "d": "", "c.z": ""} {
		if got, _ := jsonPath(obj, path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}
