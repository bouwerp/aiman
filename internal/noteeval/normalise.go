package noteeval

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/redact"
	"github.com/bouwerp/aiman/internal/transcript"
)

const (
	// minDeltaRunes is the smallest delta worth retaining.
	minDeltaRunes = 200
	// maxDeltaBytes bounds one retained delta; older blocks go first.
	maxDeltaBytes = 64 << 10
	// maxToolResultRunes bounds one tool result in a delta.
	maxToolResultRunes = 2000
)

// injectedBlockHeads start blocks aiman typed into the conversation itself.
var injectedBlockHeads = []string{"[aiman] memory:", "[aiman] notes queued for you while you worked:"}

var systemReminder = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)

// NormaliseTurns turns transcript items into the prose a retain sends (spec
// 4.4): user and agent text and tool calls, without what aiman or a hook
// injected, redacted, oldest blocks dropped past 64 KiB. Under 200 characters
// the delta is empty.
func NormaliseTurns(items []transcript.Item, redactions []string) Delta {
	var d Delta
	var blocks []string
	for _, it := range items {
		if it.Hidden {
			continue
		}
		var block string
		switch it.Kind {
		case transcript.KindUser:
			block = prefixed("User: ", cleanText(it.Text, redactions))
		case transcript.KindAssistant:
			block = prefixed("Agent: ", cleanText(it.Text, redactions))
		case transcript.KindToolCall:
			var path string
			block, path = toolBlock(it.ToolCall, redactions)
			if path != "" {
				d.Paths = append(d.Paths, path)
			}
		}
		if block != "" {
			blocks = append(blocks, block)
		}
	}
	text := strings.Join(blocks, "\n\n")
	for len(text) > maxDeltaBytes && len(blocks) > 1 {
		blocks = blocks[1:]
		text = strings.Join(blocks, "\n\n")
		d.Cut = true
	}
	if len(text) > maxDeltaBytes {
		text = cutBytes(text, maxDeltaBytes)
		d.Cut = true
	}
	if utf8.RuneCountInString(text) < minDeltaRunes {
		return Delta{Paths: d.Paths}
	}
	d.Text = text
	return d
}

func prefixed(prefix, text string) string {
	if text == "" {
		return ""
	}
	return prefix + text
}

// toolBlock renders a tool call as "Tool <name> [<path>]" and its cut result.
func toolBlock(tc *transcript.ToolCall, redactions []string) (string, string) {
	if tc == nil || tc.Name == "" {
		return "", ""
	}
	path := toolPath(tc.Input)
	head := "Tool " + tc.Name
	if path != "" {
		head += " " + path
	}
	head = redactText(head, redactions)
	result := strip(tc.Result)
	if result == "" {
		return head, path
	}
	if n := utf8.RuneCountInString(result); n > maxToolResultRunes {
		result = string([]rune(result)[:maxToolResultRunes]) + fmt.Sprintf("\n[cut %d chars]", n-maxToolResultRunes)
	}
	return head + "\n" + redactText(result, redactions), path
}

// toolPath is the first string file_path, path or notebook_path of a tool's
// JSON input.
func toolPath(input string) string {
	var m map[string]any
	if json.Unmarshal([]byte(input), &m) != nil {
		return ""
	}
	for _, k := range []string{"file_path", "path", "notebook_path"} {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// cleanText is strip then redact (spec 4.4 steps 3 and 4).
func cleanText(text string, redactions []string) string {
	return redactText(strip(text), redactions)
}

func redactText(text string, redactions []string) string {
	if text == "" {
		return ""
	}
	lines, _ := redact.Lines(strings.Split(text, "\n"), redactions)
	return strings.Join(lines, "\n")
}

// strip removes what aiman or a hook injected: [aiman] memory and queued
// notes blocks, system-reminder spans and hook output lines. It trims the rest.
func strip(text string) string {
	text = systemReminder.ReplaceAllString(text, "")
	lines := strings.Split(text, "\n")
	out := lines[:0]
	inBlock := false
	for _, l := range lines {
		trimmed := strings.TrimSpace(l)
		if inBlock {
			if trimmed == "" {
				inBlock = false
				out = append(out, l)
			}
			continue
		}
		if injectedHead(trimmed) {
			inBlock = true
			continue
		}
		if strings.Contains(l, `"hookSpecificOutput"`) {
			continue
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func injectedHead(line string) bool {
	for _, h := range injectedBlockHeads {
		if strings.HasPrefix(line, h) {
			return true
		}
	}
	return false
}

// cutBytes cuts s to at most n bytes on a rune boundary.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Delta is a normalised transcript delta.
type Delta struct {
	Text  string
	Paths []string
	Cut   bool
}
