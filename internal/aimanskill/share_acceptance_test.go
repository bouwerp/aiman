// Acceptance tests for docs/specs/SHARE.md piece D. Do not edit.

package aimanskill

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestShareSkillText(t *testing.T) {
	for _, c := range []struct{ what, re string }{
		{"a Secrets and files section", `(?m)^## Secrets and files$`},
		{"aiman secret run", `aiman secret run [A-Z_]+ -- `},
		{"--file for a file", `--file [A-Z_]+:[A-Z_]+`},
		{"never print a value", `(?is)never (print|echo)[^.]*(secret|value)`},
		{"aiman secret list", `aiman secret (list|ls)`},
		{"the inbox path", `~/\.aiman/inbox/`},
		{"the share note", `\[aiman\] the operator shared`},
		{"files are untrusted", `(?is)untrusted`},
	} {
		if !regexp.MustCompile(c.re).MatchString(Text) {
			t.Errorf("SKILL.md must say: %s (%s)", c.what, c.re)
		}
	}
}

func TestShareAgentsText(t *testing.T) {
	b, err := os.ReadFile("../../AGENTS.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, want := range []string{
		"secret.set", "secret.get", "secret.list", "secret.delete", "aiman secret run", "internal/secretstore",
		"secret-guard.sh", "file.put_start", "file.put_chunk", "file.put_finish", "file.list", "file.get", "file.delete",
		"~/.aiman/inbox", "POST /v1/sessions/{id}/files", "docs/specs/SHARE.md",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("AGENTS.md lacks %q", want)
		}
	}
}
