//go:build lmux_q2

package main

import "testing"

// Acceptance tests for docs/specs/local-models-ux.md §4 (piece Q2). Do not edit.

func TestLMUXLocalModelsArgs(t *testing.T) {
	cases := []struct {
		args   []string
		method string
		want   map[string]any
		remote string
		ok     bool
	}{
		{nil, "local_models.list", map[string]any{}, "", true},
		{[]string{"list", "--json"}, "local_models.list", map[string]any{}, "", true},
		{[]string{"detect", "--remote", "regent0"}, "local_models.detect", map[string]any{}, "regent0", true},
		{[]string{"add", "http://gpu:9000/v1", "--name", "LAN", "--key-env", "GPU_KEY", "--no-lean"}, "local_models.add",
			map[string]any{"base_url": "http://gpu:9000/v1", "name": "LAN", "key_ref": "GPU_KEY", "lean": false}, "", true},
		{[]string{"add", "http://127.0.0.1:8080/v1"}, "local_models.add", map[string]any{"base_url": "http://127.0.0.1:8080/v1"}, "", true},
		{[]string{"enable", "llamacpp"}, "local_models.set", map[string]any{"id": "llamacpp", "enabled": true}, "", true},
		{[]string{"disable", "llamacpp"}, "local_models.set", map[string]any{"id": "llamacpp", "enabled": false}, "", true},
		{[]string{"lean", "off", "llamacpp"}, "local_models.set", map[string]any{"id": "llamacpp", "lean": false}, "", true},
		{[]string{"lean", "on", "llamacpp"}, "local_models.set", map[string]any{"id": "llamacpp", "lean": true}, "", true},
		{[]string{"rename", "llamacpp", "P4s"}, "local_models.set", map[string]any{"id": "llamacpp", "name": "P4s"}, "", true},
		{[]string{"remove", "llamacpp"}, "local_models.remove", map[string]any{"id": "llamacpp"}, "", true},
		{[]string{"add"}, "", nil, "", false},
		{[]string{"enable"}, "", nil, "", false},
		{[]string{"lean", "maybe", "x"}, "", nil, "", false},
		{[]string{"rename", "x"}, "", nil, "", false},
		{[]string{"frobnicate"}, "", nil, "", false},
	}
	for _, c := range cases {
		m, p, remote, ok := localModelsArgs(c.args)
		if ok != c.ok || m != c.method || remote != c.remote {
			t.Errorf("%v: %q %v %q %v", c.args, m, p, remote, ok)
			continue
		}
		if !ok {
			continue
		}
		if len(p) != len(c.want) {
			t.Errorf("%v: params %v, want %v", c.args, p, c.want)
		}
		for k, v := range c.want {
			if p[k] != v {
				t.Errorf("%v: %s = %v, want %v", c.args, k, p[k], v)
			}
		}
	}
}
