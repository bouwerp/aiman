package ui

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/config"
)

func TestParseIssueStatuses(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"   ", nil},
		{"Dev Ready", []string{"Dev Ready"}},
		{"Dev Ready, In Development", []string{"Dev Ready", "In Development"}},
		{" Dev Ready ,, In Development ,", []string{"Dev Ready", "In Development"}},
	}
	for _, c := range cases {
		if got := parseIssueStatuses(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("parseIssueStatuses(%q) = %#v, want %#v", c.in, got, c.want)
		}
	}
}

func TestNewSetupModel_ShowsConfiguredStatuses(t *testing.T) {
	cfg := &config.Config{}
	cfg.Integrations.Jira.IssueStatuses = []string{"Dev Ready", "Dev Review"}
	m := NewSetupModel(cfg)
	if got := m.inputs[setupInputStatuses].Value(); got != "Dev Ready, Dev Review" {
		t.Errorf("expected the statuses field pre-filled from config, got %q", got)
	}
}

func TestNewSetupModel_BlankStatusesShowDefaults(t *testing.T) {
	m := NewSetupModel(&config.Config{})
	// With nothing configured the field is left empty, and the placeholder names the
	// defaults so the user can see what is in effect.
	if got := m.inputs[setupInputStatuses].Value(); got != "" {
		t.Errorf("expected an empty statuses field, got %q", got)
	}
	if m.inputs[setupInputStatuses].Placeholder == "" {
		t.Error("expected a placeholder describing the default statuses")
	}
}

func TestSetupModel_SaveStoresStatuses(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, config.DirName), 0o755); err != nil {
		t.Fatalf("failed to create config dir: %v", err)
	}
	cfg := &config.Config{}
	m := NewSetupModel(cfg)
	m.inputs[setupInputURL].SetValue("https://example.atlassian.net")
	m.inputs[setupInputStatuses].SetValue("Dev Ready, In Development")

	model, _ := m.save()
	saved := model.(SetupModel)
	if saved.err != nil {
		t.Fatalf("unexpected save error: %v", saved.err)
	}
	want := []string{"Dev Ready", "In Development"}
	if !reflect.DeepEqual(cfg.Integrations.Jira.IssueStatuses, want) {
		t.Errorf("expected %#v saved, got %#v", want, cfg.Integrations.Jira.IssueStatuses)
	}
}

// The wizard asks for URL, email and statuses only; the API token lives in
// the Jira auth file that aiman jira auth set writes.
func TestSetupModelInputsAreURLEmailAndStatuses(t *testing.T) {
	m := NewSetupModel(&config.Config{})
	if len(m.inputs) != setupInputCount || setupInputCount != 3 {
		t.Fatalf("setup has %d inputs, want 3", len(m.inputs))
	}
	if !strings.Contains(m.inputs[setupInputURL].Placeholder, "URL") ||
		!strings.Contains(m.inputs[setupInputEmail].Placeholder, "Email") ||
		!strings.Contains(m.inputs[setupInputStatuses].Placeholder, "Dev Ready") {
		t.Fatalf("unexpected inputs: %q, %q, %q", m.inputs[0].Placeholder, m.inputs[1].Placeholder, m.inputs[2].Placeholder)
	}
}

// Same hazard for env secrets, which are masked too.
func TestSecretInputsAcceptLongValues(t *testing.T) {
	inputs := makeSecretInputs()
	value := strings.Repeat("k", 1000)
	inputs[1].SetValue(value)
	if got := inputs[1].Value(); got != value {
		t.Fatalf("secret truncated to %d chars (limit %d), want all %d",
			len(got), inputs[1].CharLimit, len(value))
	}
}
