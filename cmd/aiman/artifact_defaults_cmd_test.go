package main

import (
	"errors"
	"reflect"
	"testing"
)

func TestArtifactDefaultsParams(t *testing.T) {
	cur := func() ([]string, []string, error) {
		return []string{"a@x.com", "b@y.com"}, []string{"x.com"}, nil
	}
	tests := []struct {
		name   string
		args   []string
		method string
		params map[string]any
		bad    bool
	}{
		{"read", nil, "artifact.defaults", map[string]any{}, false},
		{"add", []string{"add", "--email", "c@z.com"}, "artifact.defaults_set",
			map[string]any{"emails": []string{"a@x.com", "b@y.com", "c@z.com"}}, false},
		{"remove ignores case", []string{"remove", "--email=B@Y.com", "--domain", "x.com"}, "artifact.defaults_set",
			map[string]any{"emails": []string{"a@x.com"}, "domains": []string{}}, false},
		{"clear", []string{"clear"}, "artifact.defaults_set",
			map[string]any{"emails": []string{}, "domains": []string{}}, false},
		{"switch", []string{"--design-pages", "off"}, "artifact.defaults_set",
			map[string]any{"design_pages": false}, false},
		{"add needs a value", []string{"add"}, "", nil, true},
		{"email without verb", []string{"--email", "a@x.com"}, "", nil, true},
		{"bad switch", []string{"--design-pages", "maybe"}, "", nil, true},
		{"unknown verb", []string{"drop"}, "", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			method, params, err := artifactDefaultsParams(tt.args, cur)
			if tt.bad {
				if err == nil {
					t.Fatalf("want an error, got %s %v", method, params)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if method != tt.method || !reflect.DeepEqual(params, tt.params) {
				t.Fatalf("got %s %#v, want %s %#v", method, params, tt.method, tt.params)
			}
		})
	}
	if _, _, err := artifactDefaultsParams([]string{"add", "--domain", "q.com"}, func() ([]string, []string, error) {
		return nil, nil, errors.New("serve down")
	}); err == nil {
		t.Fatal("a failed read must stop add")
	}
}

func TestArtifactPublishParamsPrivate(t *testing.T) {
	params, err := artifactPublishParams([]string{"/p/index.html", "--private", "--title", "T"}, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if params["private"] != true || params["title"] != "T" {
		t.Fatalf("params %#v", params)
	}
}
