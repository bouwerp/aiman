package ui

// Acceptance tests for the jira-cli design (piece J3). Do not edit.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textinput"

	"github.com/bouwerp/aiman/internal/infra/config"
)

// jiraSetupInput finds the wizard input whose placeholder holds needle.
func jiraSetupInput(t *testing.T, m *SetupModel, needle string) *textinput.Model {
	t.Helper()
	for i := range m.inputs {
		if strings.Contains(m.inputs[i].Placeholder, needle) {
			return &m.inputs[i]
		}
	}
	t.Fatalf("no setup input with a placeholder holding %q", needle)
	return nil
}

func TestJiraSetupWizardHasNoTokenField(t *testing.T) {
	m := NewSetupModel(&config.Config{})
	for i, in := range m.inputs {
		if in.EchoMode == textinput.EchoPassword || strings.Contains(strings.ToLower(in.Placeholder), "token") {
			t.Errorf("input %d (%q) asks for a token", i, in.Placeholder)
		}
	}
	view := m.viewString()
	if !strings.Contains(view, "aiman jira auth set") {
		t.Fatalf("setup screen does not point at aiman jira auth set:\n%s", view)
	}
	if !strings.Contains(view, "--remote") {
		t.Errorf("setup screen does not say how to set a host's token:\n%s", view)
	}
}

func TestJiraSetupWizardSaveKeepsToken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, config.DirName), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Integrations.Jira.APIToken = "ATATT-existing-laptop-token"
	m := NewSetupModel(cfg)
	jiraSetupInput(t, &m, "URL").SetValue("https://example.atlassian.net")
	jiraSetupInput(t, &m, "Dev Ready").SetValue("Dev Ready")
	model, _ := m.save()
	if err := model.(SetupModel).err; err != nil {
		t.Fatal(err)
	}
	if cfg.Integrations.Jira.APIToken != "ATATT-existing-laptop-token" {
		t.Fatalf("save changed api_token to %q", cfg.Integrations.Jira.APIToken)
	}
	if cfg.Integrations.Jira.URL != "https://example.atlassian.net" {
		t.Fatalf("URL = %q", cfg.Integrations.Jira.URL)
	}

	cfg = &config.Config{}
	m = NewSetupModel(cfg)
	jiraSetupInput(t, &m, "URL").SetValue("https://example.atlassian.net")
	model, _ = m.save()
	if err := model.(SetupModel).err; err != nil {
		t.Fatal(err)
	}
	if cfg.Integrations.Jira.APIToken != "" {
		t.Fatalf("save wrote api_token %q", cfg.Integrations.Jira.APIToken)
	}
}
