package config

// Acceptance tests for the jira-cli design (piece J3). Do not edit.

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const jiraPushToken = "ATATT-push-acceptance-secret-55555"

func jiraPushConfig() *Config {
	c := &Config{}
	c.Integrations.Jira = JiraConfig{
		URL:                     "https://example.atlassian.net",
		Email:                   "dev@example.com",
		APIToken:                jiraPushToken,
		TransitionStatus:        "In Development",
		IssueStatuses:           []string{"Dev Ready", "Dev Review"},
		AcceptanceCriteriaField: "customfield_10035",
	}
	return c
}

// jiraPushed decodes integrations.jira from a pushed serve config.
func jiraPushed(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var doc struct {
		Integrations struct {
			Jira map[string]any `yaml:"jira"`
		} `yaml:"integrations"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Integrations.Jira
}

func checkJiraKeptFields(t *testing.T, j map[string]any) {
	t.Helper()
	for key, want := range map[string]string{
		"url":                       "https://example.atlassian.net",
		"email":                     "dev@example.com",
		"transition_status":         "In Development",
		"acceptance_criteria_field": "customfield_10035",
	} {
		if j[key] != want {
			t.Errorf("integrations.jira.%s = %v, want %q", key, j[key], want)
		}
	}
	statuses, _ := j["issue_statuses"].([]any)
	if len(statuses) != 2 || statuses[0] != "Dev Ready" || statuses[1] != "Dev Review" {
		t.Errorf("issue_statuses = %v", j["issue_statuses"])
	}
}

func TestJiraPushOmitsTokenForHostWithAuthFile(t *testing.T) {
	c := jiraPushConfig()
	raw, err := c.MarshalServeConfigWith("h1", ServeConfigOptions{JiraAuthOnHost: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), jiraPushToken) {
		t.Fatalf("pushed config holds the token:\n%s", raw)
	}
	j := jiraPushed(t, raw)
	if _, ok := j["api_token"]; ok {
		t.Fatalf("pushed config has an api_token key: %v", j)
	}
	checkJiraKeptFields(t, j)
	if c.Integrations.Jira.APIToken != jiraPushToken {
		t.Fatal("MarshalServeConfigWith changed the receiver's token")
	}
}

func TestJiraPushKeepsTokenWithoutAuthFile(t *testing.T) {
	c := jiraPushConfig()
	with, err := c.MarshalServeConfigWith("h1", ServeConfigOptions{})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := c.MarshalServeConfig("h1")
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{"MarshalServeConfigWith": with, "MarshalServeConfig": plain} {
		j := jiraPushed(t, raw)
		if j["api_token"] != jiraPushToken {
			t.Errorf("%s: api_token = %v, want the token (a host with no auth file still needs it)", name, j["api_token"])
		}
		checkJiraKeptFields(t, j)
	}
	if string(with) != string(plain) {
		t.Errorf("MarshalServeConfig differs from MarshalServeConfigWith with no options:\n%s\n---\n%s", plain, with)
	}
}
