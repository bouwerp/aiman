package agenthook

import "path/filepath"

// SecretGuardMarker identifies the generated secret guard script.
const SecretGuardMarker = "secret-guard.sh"

// secretGuardMatcher matches Claude Code's Bash tool.
const secretGuardMatcher = "Bash"

func secretGuardPath(home string) string {
	return filepath.Join(home, ".aiman", "hooks", SecretGuardMarker)
}

// secretGuardScript refuses a Bash command that names the secret store or the
// Jira login file inside an Aiman session (exit 2, the reason on stderr for
// the agent). It is a reminder, not a control: the boundary is the host user.
//
//nolint:gosec // G101: a hook script, not a credential
const secretGuardScript = `#!/bin/sh
[ "${AIMAN_ENV:-}" = 1 ] || exit 0
input=$(cat)
case "$input" in
*.aiman/jira-auth.json*)
  echo "In an Aiman session, use Jira only through aiman jira (the aiman skill's Jira section); do not read ~/.aiman/jira-auth.json and never print its token." >&2
  exit 2
  ;;
*.aiman/secrets*) ;;
*) exit 0 ;;
esac
echo "In an Aiman session, use secrets only through aiman secret run NAME -- <command>; do not read ~/.aiman/secrets and never print a secret." >&2
exit 2
`
