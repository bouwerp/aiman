package feedpush

import (
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/transcript"
)

func TestIntelReadsForms(t *testing.T) {
	call := func(in string) transcript.Item {
		return transcript.Item{Kind: transcript.KindToolCall, At: time.Unix(1, 0), ToolCall: &transcript.ToolCall{Name: "Bash", Input: in}}
	}
	for in, want := range map[string]bool{
		"cat ./.aiman_intel.md":          true,
		`"/w/s1/.aiman_intel.md"`:        true,
		"cat /x/w/s1/.aiman_intel.md":    false,
		"cat x.aiman_intel.md":           false,
		"cat .aiman_intel.md.bak":        false,
		"cat .aiman_intel.md; ls":        true,
		"head -5 .aiman_intel.md\n":      true,
		"less /w/s1/sub/.aiman_intel.md": false,
	} {
		if got := len(IntelReads([]transcript.Item{call(in)}, "/w/s1")) == 1; got != want {
			t.Errorf("%q read = %v, want %v", in, got, want)
		}
	}
}
