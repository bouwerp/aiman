package agentupdate

import (
	"strconv"
	"strings"
)

// minMajor is the lowest major version aiman drives, per agent.
var minMajor = map[string]int{"opencode": 2}

// BelowMinMajor reports whether version is below the major aiman drives for
// agent. An agent with no minimum, or a version with no leading number, is
// never below.
func BelowMinMajor(agent, version string) bool {
	want, ok := minMajor[agent]
	if !ok {
		return false
	}
	v := strings.TrimPrefix(strings.TrimSpace(version), "v")
	head, _, _ := strings.Cut(v, ".")
	major, err := strconv.Atoi(head)
	if err != nil {
		return false
	}
	return major < want
}
