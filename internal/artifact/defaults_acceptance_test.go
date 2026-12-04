// Acceptance tests for docs/specs/ART-STYLE.md piece P (default sharing). Do not edit.

package artifact

import (
	"context"
	"slices"
	"testing"
)

// PublishRequest.Share is the share list of a new artifact: Publisher copies
// it into meta.json and the store. It reads no host file itself.
func TestPublishNewArtifactTakesRequestShare(t *testing.T) {
	b := newFakeBucket()
	p := testPublisher(t, b)
	ctx := context.Background()
	got, err := p.Publish(ctx, PublishRequest{
		Title: "Report", Session: "s1", Files: page("<p>v1</p>"),
		Share: ShareList{Emails: []string{"Lead@Partner.com"}, Domains: []string{"example.com"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	m := readMeta(t, b, got.ID)
	if !slices.Equal(m.Share.Emails, []string{"lead@partner.com"}) || !slices.Equal(m.Share.Domains, []string{"example.com"}) {
		t.Fatalf("meta share %+v", m.Share)
	}
	rec, err := p.Store.Get(ctx, got.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rec.Share.Emails, m.Share.Emails) || !slices.Equal(rec.Share.Domains, m.Share.Domains) {
		t.Fatalf("store share %+v, meta %+v", rec.Share, m.Share)
	}
}

// A new version keeps the artifact's own share list; Share on the request is
// ignored, whether the list came from the first publish or from Share.
func TestPublishNewVersionKeepsShare(t *testing.T) {
	b := newFakeBucket()
	p := testPublisher(t, b)
	ctx := context.Background()
	first, err := p.Publish(ctx, PublishRequest{
		Session: "s1", Files: page("<p>v1</p>"),
		Share: ShareList{Emails: []string{"a@x.com"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Share(ctx, first.ID, "", ShareList{Domains: []string{"kept.com"}}, ShareList{}, false); err != nil {
		t.Fatal(err)
	}
	want := ShareList{Emails: []string{"a@x.com"}, Domains: []string{"kept.com"}}

	tests := []struct {
		name  string
		share ShareList
	}{
		{"other defaults", ShareList{Emails: []string{"new@y.com"}, Domains: []string{"y.com"}}},
		{"empty share", ShareList{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := p.Publish(ctx, PublishRequest{ID: first.ID, Session: "s1", Files: page("<p>next</p>"), Share: tt.share}); err != nil {
				t.Fatal(err)
			}
			m := readMeta(t, b, first.ID)
			if !slices.Equal(m.Share.Emails, want.Emails) || !slices.Equal(m.Share.Domains, want.Domains) {
				t.Fatalf("meta share %+v, want %+v", m.Share, want)
			}
			rec, err := p.Store.Get(ctx, first.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(rec.Share.Emails, want.Emails) || !slices.Equal(rec.Share.Domains, want.Domains) {
				t.Fatalf("store share %+v, want %+v", rec.Share, want)
			}
		})
	}
}
