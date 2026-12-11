package main

// Acceptance tests for the shared-memory design (piece M1). Do not edit.
//
// host.daemons carries a memory row read through remotesvc.StateScript
// (spec 3.6).

import (
	"context"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/remotesvc"
)

func TestMemoryDaemonRow(t *testing.T) {
	h := newHostDaemons(nil, "v0.90.0", t.TempDir())
	h.run = func(_ context.Context, script string) (string, error) {
		if strings.Contains(script, "aiman-memory") {
			return "INSTALLED=1\nDRIVER=systemd\nACTIVE=active\nPID=" + itoaPID() + "\nVERSION=aiman v0.90.0\n", nil
		}
		return "INSTALLED=0\n", nil
	}
	rows, err := h.Daemons(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Kind == string(remotesvc.KindMemory) {
			if !r.Installed || r.Driver != "systemd" || r.Active != "active" {
				t.Fatalf("memory row %+v", r)
			}
			return
		}
	}
	t.Fatalf("host.daemons has no memory row: %+v", rows)
}
