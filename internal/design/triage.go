package design

import "strings"

// Key names a design page: the issue key, else the branch with every "/"
// replaced by "-".
func Key(issueKey, branch string) string {
	if k := strings.TrimSpace(issueKey); k != "" {
		return k
	}
	return strings.ReplaceAll(strings.TrimSpace(branch), "/", "-")
}

// CountTriage counts the Decisions table of a design page. Two forms:
//
//   - "| Objection | Severity | Triage | Reason |": each row counts by its
//     Triage cell (accept, reject, defer).
//   - "| # | Decision | From |": each row is a taken decision and counts as
//     accepted. A "Rejected:" or "Deferred:" line in the section adds one per
//     item, items separated by "·" or ";".
//
// Other tables and other sections are ignored.
func CountTriage(md string) (accepted, rejected, deferred int) {
	inDecisions := false
	col := -1
	decisionTable := false
	for _, line := range strings.Split(md, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "## ") {
			inDecisions = strings.EqualFold(strings.TrimSpace(t[3:]), "Decisions")
			col, decisionTable = -1, false
			continue
		}
		if !inDecisions {
			continue
		}
		if n, ok := listCount(t, "Rejected:"); ok {
			rejected += n
			continue
		}
		if n, ok := listCount(t, "Deferred:"); ok {
			deferred += n
			continue
		}
		if !strings.HasPrefix(t, "|") {
			continue
		}
		cells := splitRow(t)
		if col < 0 && !decisionTable {
			if col = triageColumn(cells); col < 0 {
				decisionTable = isDecisionHeader(cells)
			}
			continue
		}
		if decisionTable {
			if !isSeparator(cells) {
				accepted++
			}
			continue
		}
		if col >= len(cells) {
			continue
		}
		switch strings.ToLower(cells[col]) {
		case "accept":
			accepted++
		case "reject":
			rejected++
		case "defer":
			deferred++
		}
	}
	return accepted, rejected, deferred
}

// isDecisionHeader is true for the "| # | Decision | From |" header.
func isDecisionHeader(cells []string) bool {
	return len(cells) >= 2 && cells[0] == "#" && strings.EqualFold(cells[1], "Decision")
}

// isSeparator is true for the "|---|---|" row under a header.
func isSeparator(cells []string) bool {
	for _, c := range cells {
		if strings.Trim(c, "-: ") != "" {
			return false
		}
	}
	return true
}

// listCount counts the items of a "<prefix> a · b; c" line.
func listCount(line, prefix string) (int, bool) {
	if !strings.HasPrefix(line, prefix) {
		return 0, false
	}
	n := 0
	for _, item := range strings.FieldsFunc(line[len(prefix):], func(r rune) bool { return r == '·' || r == ';' }) {
		if strings.TrimSpace(item) != "" {
			n++
		}
	}
	return n, true
}

func splitRow(line string) []string {
	line = strings.TrimSuffix(strings.TrimPrefix(line, "|"), "|")
	cells := strings.Split(line, "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}

// triageColumn is the index of the Triage header cell, or -1 when the row is
// not a header naming it.
func triageColumn(cells []string) int {
	for i, c := range cells {
		if strings.EqualFold(c, "Triage") {
			return i
		}
	}
	return -1
}
