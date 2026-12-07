//go:build acceptance_p8

// Acceptance tests for intel-feed P8 (docs/specs/intel-feed.md §8). Do not edit: the piece's child must make them pass.

package server

import (
	"slices"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

func TestFeedActionMethodsUnknown(t *testing.T) {
	srv := New(nil, testRepo(t), nil, nil, nil, nil, "test")
	for _, m := range []string{"feed.act", "feed.actions", "feed.memory"} {
		resp := rpc(t, srv, "", m, map[string]any{"id": 1, "op": "dismiss"})
		if resp.Error == nil || resp.Error.Code != CodeInvalidParams || resp.Error.Message != "unknown method "+m {
			t.Errorf("%s = %+v, want invalid_params unknown method %s", m, resp.Error, m)
		}
	}
	var st map[string]any
	rpcOK(t, srv, "", "feed.status", nil, &st)
	if st["type"] != "feed_status" {
		t.Errorf("feed.status = %v", st)
	}
	for _, m := range []string{"feed.batches", "feed.events"} {
		resp := rpc(t, srv, "", m, nil)
		if resp.Error != nil && resp.Error.Message == "unknown method "+m {
			t.Errorf("%s is no longer dispatched", m)
		}
	}
}

func TestFeedActionNotifyKindRemoved(t *testing.T) {
	if slices.Contains(domain.AllNotifyKinds(), domain.NotifyKind("feed_action")) {
		t.Error("domain.AllNotifyKinds still lists feed_action")
	}
	if domain.NeedsYou(domain.NotifyKind("feed_action")) {
		t.Error("feed_action still counts as needs-you")
	}
}
