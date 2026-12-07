package agenthook

import "path/filepath"

// GoogleGuardMarker identifies the generated Google guard script.
const GoogleGuardMarker = "google-guard.sh"

// googleGuardMatcher matches Claude's Google MCP tools: the claude.ai
// connectors (mcp__claude_ai_Gmail__…, mcp__claude_ai_Google_Drive__…) and
// any plugin or server whose name holds google or gmail.
const googleGuardMatcher = "mcp__.*([Gg]oogle|[Gg]mail).*"

func googleGuardPath(home string) string {
	return filepath.Join(home, ".aiman", "hooks", GoogleGuardMarker)
}

// googleGuardScript refuses a Google MCP tool inside an Aiman session (exit
// 2, the reason on stderr for the agent) and lets it through anywhere else.
// Google in a session goes through `aiman google`, which reads with the
// login serve holds on the host.
const googleGuardScript = `#!/bin/sh
[ "${AIMAN_ENV:-}" = 1 ] || exit 0
echo "In an Aiman session, use aiman google for Google (the aiman skill's Google section), for example aiman google meet list, aiman google calendar list, aiman google drive read, aiman google gmail search. Do not use a Google MCP tool. If aiman google cannot do this, tell the operator the command you ran and its error." >&2
exit 2
`
