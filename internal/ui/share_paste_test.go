package ui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestSharePasteFillsFocusedField(t *testing.T) {
	m := &Model{share: &shareView{mode: shareSecretForm}}
	m.handleShareUpdate(tea.PasteMsg{Content: " gh_token\n"})
	if m.share.secName != "GH_TOKEN" {
		t.Fatalf("name = %q", m.share.secName)
	}
	m.share.field = 1
	m.handleShareUpdate(tea.PasteMsg{Content: "v a l\n"})
	if string(m.share.value) != "v a l\n" {
		t.Fatalf("value = %q", m.share.value)
	}

	m.share = &shareView{mode: shareFileForm}
	m.handleShareUpdate(tea.PasteMsg{Content: "/tmp/a b.png\n"})
	m.share.ffield = 1
	m.handleShareUpdate(tea.PasteMsg{Content: "the trace"})
	if m.share.path != "/tmp/a b.png" || m.share.caption != "the trace" {
		t.Fatalf("path %q caption %q", m.share.path, m.share.caption)
	}
}
