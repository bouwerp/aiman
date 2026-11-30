package agent

import (
	"regexp"
	"strconv"
)

var opencodeVersionRe = regexp.MustCompile(`(?:^|[^0-9.])v?(\d+)\.\d+(?:\.\d+)?`)

// OpenCodeMajor returns the major version in `opencode --version` output such
// as "opencode v2.4.3", "2.4.3" or "v1.17.16", and 0 when there is none.
func OpenCodeMajor(out string) int {
	m := opencodeVersionRe.FindStringSubmatch(out)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return n
}
