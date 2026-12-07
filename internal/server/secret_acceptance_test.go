package server

// Acceptance tests for docs/specs/SHARE.md piece S (serve). Do not edit.

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/ptyruntime"
	"github.com/bouwerp/aiman/internal/secretstore"
	"github.com/bouwerp/aiman/internal/todo"
)

const (
	secParent = "sec-parent"
	secChild  = "sec-child"
	secOther  = "sec-other"
	secPIDPar = 4101
	secPIDKid = 4102
)

func secretServer(t *testing.T) (*Server, *fakeSteerStore, *secretstore.Store) {
	t.Helper()
	old := steerCoalesceWindow
	steerCoalesceWindow = testSteerWindow
	t.Cleanup(func() { steerCoalesceWindow = old })
	srv, pty, _ := ptyServer(t, scopeRow(secParent, ""), scopeRow(secChild, secParent), scopeRow(secOther, ""))
	for _, id := range []string{secParent, secChild, secOther} {
		pty.Add(ptyruntime.SessionInfo{ID: id, Name: id, Dir: "/w/" + id})
	}
	pids := map[int]string{secPIDPar: secParent, secPIDKid: secChild}
	srv.procInSession = func(pid int) bool { _, ok := pids[pid]; return ok }
	srv.sessionOfPID = func(pid int) (string, bool) { id, ok := pids[pid]; return id, ok }
	srv.target = &fakeSteerTarget{held: steerHeldWorking, submitAt: time.Now().Add(-time.Minute)}
	store := &fakeSteerStore{}
	srv.EnableTodos(todo.NewFiles(t.TempDir()), store)
	st := secretstore.New(filepath.Join(t.TempDir(), "secrets"))
	srv.SetSecretStore(st)
	return srv, store, st
}

func secretResult(t *testing.T, resp Response, out any) {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("error %+v", resp.Error)
	}
	b, _ := json.Marshal(resp.Result)
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatal(err)
	}
}

func secretEvents(t *testing.T, srv *Server, id, kind string) []domain.SessionEvent {
	t.Helper()
	lister := srv.repo.(interface {
		ListSessionEvents(ctx context.Context, sessionID string, sinceSeq int64, limit int) ([]domain.SessionEvent, error)
	})
	events, err := lister.ListSessionEvents(context.Background(), id, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	var out []domain.SessionEvent
	for _, ev := range events {
		if string(ev.Kind) == kind {
			out = append(out, ev)
		}
	}
	return out
}

func waitNote(t *testing.T, store *fakeSteerStore, session, contains string) domain.SteerRecord {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, r := range store.records() {
			if r.SessionID == session && strings.Contains(r.Text, contains) {
				return r
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no note for %s containing %q in %+v", session, contains, store.records())
	return domain.SteerRecord{}
}

const secretValue = "ghp_0123456789abcdefSECRET"

func TestSecretSetIsOperatorOnly(t *testing.T) {
	srv, _, st := secretServer(t)
	resp := scopeCall(t, srv, secParent, secPIDPar, "secret.set", map[string]any{"session": secChild, "name": "GH_TOKEN", "value": secretValue})
	if resp.Error == nil || resp.Error.Code != CodeNeedsOperator {
		t.Fatalf("session caller got %+v, want needs_operator", resp.Error)
	}
	if list, _ := st.List(secChild); len(list) != 0 {
		t.Fatal("a refused set stored a secret")
	}
}

func TestSecretSetListAndNote(t *testing.T) {
	srv, steer, _ := secretServer(t)
	var set struct {
		Type, Session, Name string
		Bytes               int
	}
	secretResult(t, rpc(t, srv, "", "secret.set", map[string]any{"session": secParent, "name": "GH_TOKEN", "value": secretValue, "source": "tui"}), &set)
	if set.Type != "secret" || set.Name != "GH_TOKEN" || set.Bytes != len(secretValue) {
		t.Fatalf("set reply %+v", set)
	}
	b, _ := json.Marshal(rpc(t, srv, "", "secret.list", map[string]any{"session": secParent}).Result)
	if strings.Contains(string(b), secretValue) {
		t.Fatalf("secret.list leaked the value: %s", b)
	}
	var list struct {
		Secrets []struct {
			Name, By      string
			InheritedFrom string `json:"inherited_from"`
		}
	}
	json.Unmarshal(b, &list)
	if len(list.Secrets) != 1 || list.Secrets[0].Name != "GH_TOKEN" || list.Secrets[0].By != "tui" {
		t.Fatalf("list %s", b)
	}
	note := waitNote(t, steer, secParent, "secret GH_TOKEN is available")
	if note.Author != domain.AuthorAiman || strings.Contains(note.Text, secretValue) || !strings.Contains(note.Text, "aiman secret run GH_TOKEN") {
		t.Fatalf("note %+v", note)
	}
	rows := secretEvents(t, srv, secParent, "secret.set")
	if len(rows) != 1 || strings.Contains(string(rows[0].Payload), secretValue) {
		t.Fatalf("ledger %+v", rows)
	}
}

func TestSecretListShowsInherited(t *testing.T) {
	srv, _, _ := secretServer(t)
	rpcOK(t, srv, "", "secret.set", map[string]any{"session": secParent, "name": "GH_TOKEN", "value": secretValue}, nil)
	rpcOK(t, srv, "", "secret.set", map[string]any{"session": secChild, "name": "OWN_KEY", "value": "own-value-123"}, nil)
	var list struct {
		Secrets []struct {
			Name          string
			InheritedFrom string `json:"inherited_from"`
		}
	}
	secretResult(t, scopeCall(t, srv, secChild, secPIDKid, "secret.list", map[string]any{}), &list)
	got := map[string]string{}
	for _, s := range list.Secrets {
		got[s.Name] = s.InheritedFrom
	}
	if len(got) != 2 || got["OWN_KEY"] != "" || got["GH_TOKEN"] != secParent {
		t.Fatalf("child's list %+v", list.Secrets)
	}
	if resp := scopeCall(t, srv, secChild, secPIDKid, "secret.list", map[string]any{"session": secOther}); resp.Error == nil || resp.Error.Code != CodeSessionScope {
		t.Fatalf("listing another tree got %+v", resp.Error)
	}
}

func TestSecretGetBindsToTheHolder(t *testing.T) {
	srv, _, _ := secretServer(t)
	rpcOK(t, srv, "", "secret.set", map[string]any{"session": secParent, "name": "GH_TOKEN", "value": secretValue}, nil)

	var got struct {
		Type, Name, Value, From string
	}
	secretResult(t, scopeCall(t, srv, secParent, secPIDPar, "secret.get", map[string]any{"name": "GH_TOKEN"}), &got)
	if got.Type != "secret_value" || got.Value != secretValue || got.From != secParent {
		t.Fatalf("own get %+v", got)
	}
	secretResult(t, scopeCall(t, srv, secChild, secPIDKid, "secret.get", map[string]any{"name": "GH_TOKEN"}), &got)
	if got.Value != secretValue || got.From != secParent {
		t.Fatalf("inherited get %+v", got)
	}
	if resp := scopeCall(t, srv, secChild, secPIDKid, "secret.get", map[string]any{"name": "NOPE"}); resp.Error == nil || resp.Error.Code != CodeNotFound {
		t.Fatalf("missing name got %+v", resp.Error)
	}
	// The caller field cannot borrow another session's identity: the child's
	// process naming the parent is refused.
	if resp := scopeCall(t, srv, secParent, secPIDKid, "secret.get", map[string]any{"name": "GH_TOKEN"}); resp.Error == nil || resp.Error.Code != CodeSessionScope {
		t.Fatalf("borrowed caller got %+v, want session_scope", resp.Error)
	}
	resp := scopeCall(t, srv, secParent, 999999, "secret.get", map[string]any{"name": "GH_TOKEN"})
	if resp.Error == nil || resp.Error.Code != CodeSessionScope {
		t.Fatalf("a process outside every holder got %+v, want session_scope", resp.Error)
	}
	resp = rpc(t, srv, "", "secret.get", map[string]any{"name": "GH_TOKEN"})
	if resp.Error == nil || resp.Result != nil {
		t.Fatalf("the operator read a secret back: %+v", resp)
	}
}

func TestSecretDeleteAndForget(t *testing.T) {
	srv, _, st := secretServer(t)
	rpcOK(t, srv, "", "secret.set", map[string]any{"session": secOther, "name": "GH_TOKEN", "value": secretValue}, nil)
	if !slices.Contains(srv.exactRedactions(), secretValue) {
		t.Fatal("a live secret is not in the redaction list")
	}
	rpcOK(t, srv, "", "secret.delete", map[string]any{"session": secOther, "name": "GH_TOKEN"}, nil)
	if slices.Contains(srv.exactRedactions(), secretValue) {
		t.Fatal("a deleted secret is still in the redaction list")
	}
	if len(secretEvents(t, srv, secOther, "secret.deleted")) != 1 {
		t.Fatal("no secret.deleted row")
	}
	rpcOK(t, srv, "", "secret.set", map[string]any{"session": secOther, "name": "GH_TOKEN", "value": secretValue}, nil)
	rpcOK(t, srv, "", "session.forget", map[string]any{"id": secOther}, nil)
	if list, _ := st.List(secOther); len(list) != 0 {
		t.Fatalf("secrets left after forget: %+v", list)
	}
}

func TestSecretUnavailableWithoutStore(t *testing.T) {
	srv, _, _ := ptyServer(t, scopeRow("solo", ""))
	if resp := rpc(t, srv, "", "secret.list", map[string]any{"session": "solo"}); resp.Error == nil || resp.Error.Code != CodeUnavailable {
		t.Fatalf("no store got %+v", resp.Error)
	}
}
