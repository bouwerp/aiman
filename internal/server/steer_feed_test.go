package server

import (
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

// A feed note is typed alone, also on a claim path where quiet notes wait.
func TestSteerFeedNoteTypedAlone(t *testing.T) {
	quiet := queuedNote{seq: 1, rec: domain.SteerRecord{Author: domain.AuthorUser, Text: "q", Quiet: true}}
	feed := queuedNote{seq: 2, rec: domain.SteerRecord{Author: domain.AuthorAiman, Kind: domain.SteerKindFeed, Text: "f"}}
	plain := queuedNote{seq: 3, rec: domain.SteerRecord{Author: domain.AuthorUser, Text: "p"}}

	got := nextBatch(typedCandidates([]queuedNote{quiet, feed, plain}, true))
	if len(got) != 1 || got[0].seq != 2 {
		t.Errorf("claim path batch = %+v, want the feed note alone", got)
	}
	got = nextBatch([]queuedNote{plain, feed})
	if len(got) != 1 || got[0].seq != 3 {
		t.Errorf("batch = %+v, want the run before the feed note", got)
	}
	if claimable(feed) {
		t.Error("a feed note is claimable")
	}
}
