package server

import (
	"os"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/apicompat"
)

// repoRoot is the repository root seen from this package's directory.
const repoRoot = "../.."

// holderContractTypes are the ptyhold structs written to request.json,
// meta.json and activity.json, which an older holder keeps writing after
// serve updates.
var holderContractTypes = []string{"Spec", "Meta", "Activity"}

// p8Removed lists, by exact problem text, what intel-feed P8 removes on
// purpose (docs/specs/intel-feed.md §8): the feed.act, feed.actions and
// feed.memory methods, their schemas, the SessionEvent action field and
// their allowlist rows. aiman-phone P10 ships before the release that
// removes them. Each entry is matched whole; any other shrink still fails.
var p8Removed = map[string]bool{
	"schema FeedAction removed":                                   true,
	"schema FeedActionResult removed":                             true,
	"schema FeedActionsResult removed":                            true,
	"schema FeedMemoryResult removed":                             true,
	`method "feed.actions" removed (RpcRequest.method)`:           true,
	`method "feed.memory" removed (RpcRequest.method)`:            true,
	`method "feed.act" removed (RpcRequest.method)`:               true,
	"SessionEvent: property action removed":                       true,
	`allowlist: deviceReadMethods no longer holds "feed.actions"`: true,
	`allowlist: deviceReadMethods no longer holds "feed.memory"`:  true,
	`allowlist: deviceWriteMethods no longer holds "feed.act"`:    true,
}

// mnP5Removed lists what memory-notes P5 removes on purpose
// (docs/specs/memory-notes.md section 20): the memory.* methods of the
// retired engine, their schema and their allowlist rows. aiman-phone never
// called them (only its generated types name memory.jobs and memory.done).
var mnP5Removed = map[string]bool{
	"schema MemoryResult removed":                                         true,
	"schema MemoryPage removed":                                           true,
	`method "memory.jobs" removed (RpcRequest.method)`:                    true,
	`method "memory.done" removed (RpcRequest.method)`:                    true,
	`method "memory.recall" removed (RpcRequest.method)`:                  true,
	`method "memory.retain" removed (RpcRequest.method)`:                  true,
	`method "memory.retain_turns" removed (RpcRequest.method)`:            true,
	`method "memory.reflect" removed (RpcRequest.method)`:                 true,
	`method "memory.pages" removed (RpcRequest.method)`:                   true,
	`method "memory.forget" removed (RpcRequest.method)`:                  true,
	`method "memory.status" removed (RpcRequest.method)`:                  true,
	`method "memory.import" removed (RpcRequest.method)`:                  true,
	`allowlist: deviceReadMethods no longer holds "memory.recall"`:        true,
	`allowlist: deviceReadMethods no longer holds "memory.pages"`:         true,
	`allowlist: deviceReadMethods no longer holds "memory.status"`:        true,
	`allowlist: deviceDestructiveMethods no longer holds "memory.forget"`: true,
}

// TestOpenAPICompatibleWithPreviousRelease holds serve to protocol 1's rule:
// against the previous release tag, the OpenAPI contract, the gateway's
// device allowlist and the holder file JSON names only gain.
func TestOpenAPICompatibleWithPreviousRelease(t *testing.T) {
	tag, ok := apicompat.PreviousTag(repoRoot)
	if !ok {
		if os.Getenv("GITHUB_ACTIONS") != "" {
			t.Fatal("no previous release tag in CI; check out with fetch-depth: 0")
		}
		t.Skip("NOTICE: no previous release tag in this checkout; fetch tags to run the compatibility check")
	}
	t.Logf("comparing against %s", tag)

	checks := []struct {
		path    string
		compare func(old, cur []byte) []string
	}{
		{"api/openapi.yaml", apicompat.CompareSpecs},
		{"internal/gateway/allowlist.go", apicompat.CompareAllowlists},
		{"internal/ptyhold/contract.go", func(old, cur []byte) []string {
			return apicompat.CompareJSONNames(old, cur, holderContractTypes)
		}},
	}
	for _, c := range checks {
		t.Run(c.path, func(t *testing.T) {
			old, err := apicompat.ShowAtTag(repoRoot, tag, c.path)
			if err != nil {
				t.Fatalf("read %s at %s: %v", c.path, tag, err)
			}
			cur, err := os.ReadFile(repoRoot + "/" + c.path)
			if err != nil {
				t.Fatal(err)
			}
			var problems []string
			for _, p := range c.compare(old, cur) {
				if !p8Removed[p] && !mnP5Removed[p] {
					problems = append(problems, p)
				}
			}
			if len(problems) > 0 {
				t.Fatalf("%s breaks clients of %s:\n%s", c.path, tag, strings.Join(problems, "\n"))
			}
		})
	}
}
