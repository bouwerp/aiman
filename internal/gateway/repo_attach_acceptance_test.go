//go:build acceptance_ra4

// Acceptance tests for repo-attach P4 (docs/specs/repo-attach.md §9). Do not edit: the piece's child must make them pass.

package gateway

import (
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

func TestRepoCmdGatewayPushAndAllowlist(t *testing.T) {
	if !pushKinds[domain.NotifyRepoAttach] {
		t.Fatal("repo_attach must be pushed to the phone")
	}
	if phoneStateFor(domain.NotifyRepoAttach) != stateWaitingInput {
		t.Fatalf("phone state = %q", phoneStateFor(domain.NotifyRepoAttach))
	}
	for _, m := range []string{"repo.approve", "repo.refuse"} {
		if deviceMayCall(m, false) {
			t.Errorf("%s without allow_destructive", m)
		}
		if !deviceMayCall(m, true) {
			t.Errorf("%s refused with allow_destructive", m)
		}
	}
	if deviceMayCall("repo.attach", true) {
		t.Error("repo.attach is a session's request, not a device method")
	}
}
