package feedpush

import (
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/transcript"
)

// IntelFileName is the session's intel file in its working directory.
const IntelFileName = ".aiman_intel.md"

// IntelRead is one agent item that read the intel file.
type IntelRead struct {
	At   time.Time
	Tool string // the tool name, or "process"
}

// IntelReads are the items that read workdir's .aiman_intel.md: a tool call
// whose Input or Summary, or a process whose Command, names
// <workdir>/.aiman_intel.md, or .aiman_intel.md with no directory before it.
// KindUser items never count.
func IntelReads(items []transcript.Item, workdir string) []IntelRead {
	if workdir != "" {
		workdir = filepath.Clean(workdir)
	}
	var out []IntelRead
	for _, it := range items {
		var texts []string
		var tool string
		switch {
		case it.Kind == transcript.KindToolCall && it.ToolCall != nil:
			texts, tool = []string{it.ToolCall.Input, it.ToolCall.Summary}, it.ToolCall.Name
		case it.Kind == transcript.KindProcess && it.Process != nil:
			texts, tool = []string{it.Process.Command}, EvidenceProcess
		default:
			continue
		}
		for _, t := range texts {
			if namesIntelFile(t, workdir) {
				out = append(out, IntelRead{At: it.At, Tool: tool})
				break
			}
		}
	}
	return out
}

// namesIntelFile reports whether s names the intel file bare (or as
// ./.aiman_intel.md) or under workdir.
func namesIntelFile(s, workdir string) bool {
	for off := 0; ; {
		i := strings.Index(s[off:], IntelFileName)
		if i < 0 {
			return false
		}
		i += off
		off = i + 1
		if extendsName(s[i+len(IntelFileName):]) {
			continue
		}
		head := s[:i]
		head = strings.TrimSuffix(head, "./")
		if !strings.HasSuffix(head, "/") {
			if before, _ := utf8.DecodeLastRuneInString(head); head == "" || !pathRune(before) {
				return true
			}
			continue
		}
		if workdir == "" || !strings.HasSuffix(head, workdir+"/") {
			continue
		}
		rest := strings.TrimSuffix(head, workdir+"/")
		if before, _ := utf8.DecodeLastRuneInString(rest); rest == "" || !pathRune(before) {
			return true
		}
	}
}

// extendsName reports whether rest, the text after a match, makes the match
// part of a longer name (".aiman_intel.md.bak"); a sentence's full stop does
// not.
func extendsName(rest string) bool {
	r, n := utf8.DecodeRuneInString(rest)
	if rest == "" || !pathRune(r) {
		return false
	}
	if r != '.' {
		return true
	}
	next, _ := utf8.DecodeRuneInString(rest[n:])
	return rest[n:] != "" && pathRune(next)
}

// pathRune reports whether r may be part of a path name.
func pathRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("/._-~@+", r)
}
