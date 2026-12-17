package feedpush

import (
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/transcript"
)

// Outcomes of a pushed note.
const (
	OutcomeOpened      = "opened"
	OutcomeReferenced  = "referenced"
	OutcomeIgnored     = "ignored"
	OutcomeUndelivered = "undelivered"
	OutcomeUnknown     = "unknown"
)

// OutcomeWindow is the longest a delivered note's turn is read.
const OutcomeWindow = 15 * time.Minute

// EvidencePane is the evidence of a note whose session has no transcript.
const EvidencePane = "pane"

// EvidenceProcess is the evidence of a note opened by a process item.
const EvidenceProcess = "process"

// OutcomeInput is what Classify reads for one delivered note.
type OutcomeInput struct {
	Note   domain.FeedPushNote // DeliveredAt is set
	Source string              // transcript.SourceTranscript or transcript.SourcePane
	Items  []transcript.Item   // the session's items; Classify picks the window
	IdleAt time.Time           // the first idle report after DeliveredAt; zero when none yet
	Now    time.Time
}

// OutcomeResult is a note's outcome; Outcome is "" while undecided. Evidence
// is a tool name, "process", "pane" or a fact the note carried, never
// transcript text.
type OutcomeResult struct {
	Outcome  string
	Evidence string
}

// Classify decides a delivered note's outcome from the items of its turn.
// The window starts at DeliveredAt and ends at IdleAt when set, else
// OutcomeWindow later. opened is decided as soon as it is seen; everything
// else waits for the window's end.
func Classify(in OutcomeInput) OutcomeResult {
	if in.Source == transcript.SourcePane {
		return OutcomeResult{Outcome: OutcomeUnknown, Evidence: EvidencePane}
	}
	start := in.Note.DeliveredAt
	end := start.Add(OutcomeWindow)
	if !in.IdleAt.IsZero() && in.IdleAt.After(start) && in.IdleAt.Before(end) {
		end = in.IdleAt
	}
	var window []transcript.Item
	for _, it := range in.Items {
		if it.Kind == transcript.KindUser || it.At.IsZero() || it.At.Before(start) || it.At.After(end) {
			continue
		}
		window = append(window, it)
	}
	for _, it := range window {
		if ev, ok := opens(it, in.Note.Events); ok {
			return OutcomeResult{Outcome: OutcomeOpened, Evidence: ev}
		}
	}
	if in.Now.Before(end) {
		return OutcomeResult{}
	}
	for _, it := range window {
		if it.Kind != transcript.KindAssistant {
			continue
		}
		for _, f := range in.Note.Facts {
			if namesFact(it.Text, f) {
				return OutcomeResult{Outcome: OutcomeReferenced, Evidence: f}
			}
		}
	}
	return OutcomeResult{Outcome: OutcomeIgnored}
}

// opens reports whether an item runs aiman feed show or aiman feed event (or
// names feed.event) for one of the pushed ids, and the evidence: the tool
// name, or "process".
func opens(it transcript.Item, events []int64) (string, bool) {
	var texts []string
	var evidence string
	switch {
	case it.Kind == transcript.KindToolCall && it.ToolCall != nil:
		texts, evidence = []string{it.ToolCall.Input, it.ToolCall.Summary}, it.ToolCall.Name
	case it.Kind == transcript.KindProcess && it.Process != nil:
		texts, evidence = []string{it.Process.Command}, EvidenceProcess
	default:
		return "", false
	}
	for _, t := range texts {
		if !strings.Contains(t, "aiman feed show") && !strings.Contains(t, "aiman feed event") && !strings.Contains(t, "feed.event") {
			continue
		}
		for _, id := range events {
			if hasNumber(t, strconv.FormatInt(id, 10)) {
				return evidence, true
			}
		}
	}
	return "", false
}

// namesFact reports whether text names fact: a decimal id as a whole number,
// a value as a whole phrase ignoring case.
func namesFact(text, fact string) bool {
	if fact == "" {
		return false
	}
	if _, err := strconv.ParseInt(fact, 10, 64); err == nil {
		return hasNumber(text, fact)
	}
	return hasPhrase(strings.ToLower(text), strings.ToLower(fact))
}

// hasNumber reports whether num occurs in s with no digit on either side.
func hasNumber(s, num string) bool {
	return hasBounded(s, num, unicode.IsDigit)
}

// hasPhrase reports whether phrase occurs in s with no letter or digit on
// either side.
func hasPhrase(s, phrase string) bool {
	return hasBounded(s, phrase, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
}

func hasBounded(s, sub string, joins func(rune) bool) bool {
	for off := 0; ; {
		i := strings.Index(s[off:], sub)
		if i < 0 {
			return false
		}
		i += off
		before, _ := utf8.DecodeLastRuneInString(s[:i])
		after, _ := utf8.DecodeRuneInString(s[i+len(sub):])
		if (i == 0 || !joins(before)) && (i+len(sub) == len(s) || !joins(after)) {
			return true
		}
		off = i + 1
	}
}
