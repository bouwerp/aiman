//go:build acceptance_p9

// Acceptance tests for intel-feed P9 (docs/specs/intel-feed.md §11.1, §13). Do not edit: the piece's child must make them pass.

package server

import (
	"slices"
	"testing"
)

func TestOpenAPIListsFeedIntelMethods(t *testing.T) {
	spec := loadOpenAPI(t)
	methods := specEnum(t, spec, "RpcRequest", "properties", "method")
	for _, m := range []string{
		"feed.search", "feed.event", "feed.insights", "feed.intel", "feed.sources",
		"feed.source_add", "feed.source_set", "feed.source_remove", "feed.source_test",
		"feed.source_backfill", "feed.source_purge", "feed.source_dryrun",
		"feed.status", "feed.batches", "feed.events",
	} {
		if !slices.Contains(methods, m) {
			t.Errorf("RpcRequest.method lacks %s", m)
		}
	}
	for _, m := range []string{"feed.act", "feed.actions", "feed.memory"} {
		if slices.Contains(methods, m) {
			t.Errorf("RpcRequest.method still lists %s", m)
		}
	}
	if events := specEnum(t, spec, "SessionEvent", "properties", "type"); !slices.Contains(events, "feed") {
		t.Error("SessionEvent.type lacks feed")
	}
}
