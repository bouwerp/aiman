package server

import (
	"path/filepath"
	"testing"
)

// A session listing its inbox with no session names its own, as secret.list does.
func TestFileListDefaultsToTheCallersSession(t *testing.T) {
	srv, _, _ := secretServer(t)
	srv.SetInboxRoot(filepath.Join(t.TempDir(), "inbox"))
	var out struct {
		Type, Session string
	}
	secretResult(t, scopeCall(t, srv, secChild, secPIDKid, "file.list", map[string]any{}), &out)
	if out.Type != "inbox" || out.Session != secChild {
		t.Fatalf("got %+v, want the caller's inbox", out)
	}
	if resp := rpc(t, srv, "", "file.list", map[string]any{}); resp.Error == nil || resp.Error.Code != CodeInvalidParams {
		t.Fatalf("operator with no session got %+v, want invalid_params", resp.Error)
	}
}
