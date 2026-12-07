package server

// Acceptance tests for docs/specs/SHARE.md piece F (serve). Do not edit.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/ptyruntime"
	"github.com/bouwerp/aiman/internal/todo"
)

const fsSession = "fs-one"

func fileShareServer(t *testing.T) (*Server, *fakeSteerStore, string) {
	t.Helper()
	old := steerCoalesceWindow
	steerCoalesceWindow = testSteerWindow
	t.Cleanup(func() { steerCoalesceWindow = old })
	oldIdle := ShareBatchIdle
	ShareBatchIdle = 200 * time.Millisecond
	t.Cleanup(func() { ShareBatchIdle = oldIdle })
	helper := scopeRow("fs-consult", fsSession)
	helper.Role = domain.SessionRoleConsult
	srv, pty, _ := ptyServer(t, scopeRow(fsSession, ""), helper)
	pty.Add(ptyruntime.SessionInfo{ID: fsSession, Name: fsSession, Dir: "/w/" + fsSession})
	srv.target = &fakeSteerTarget{held: steerHeldWorking, submitAt: time.Now().Add(-time.Minute)}
	store := &fakeSteerStore{}
	srv.EnableTodos(todo.NewFiles(t.TempDir()), store)
	root := filepath.Join(t.TempDir(), "inbox")
	srv.SetInboxRoot(root)
	return srv, store, root
}

func shaHex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

type sharedOut struct {
	Type, Session, Name, Path, SHA256, MIME string
	Bytes                                   int64
}

// putFile uploads body in chunks of chunk bytes and returns put_finish's reply.
func putShareFile(t *testing.T, srv *Server, name string, body []byte, chunk int, extra map[string]any, last bool) sharedOut {
	t.Helper()
	params := map[string]any{"session": fsSession, "name": name, "size": len(body), "sha256": shaHex(body), "mime": "image/png"}
	for k, v := range extra {
		params[k] = v
	}
	var start struct{ Upload string }
	rpcOK(t, srv, "", "file.put_start", params, &start)
	if start.Upload == "" {
		t.Fatal("no upload id")
	}
	for off := 0; off < len(body); off += chunk {
		end := min(off+chunk, len(body))
		rpcOK(t, srv, "", "file.put_chunk", map[string]any{"upload": start.Upload, "offset": off, "data": base64.StdEncoding.EncodeToString(body[off:end])}, nil)
	}
	var out sharedOut
	rpcOK(t, srv, "", "file.put_finish", map[string]any{"upload": start.Upload, "last": last}, &out)
	return out
}

func TestFileShareRoundTrip(t *testing.T) {
	srv, steer, root := fileShareServer(t)
	body := []byte(strings.Repeat("png-bytes-", 1000))
	got := putShareFile(t, srv, "screen shot.png", body, 4096, map[string]any{"caption": "the login page", "source": "phone"}, false)
	want := filepath.Join(root, fsSession, "screen shot.png")
	if got.Type != "file_shared" || got.Path != want || got.Bytes != int64(len(body)) || got.SHA256 != shaHex(body) {
		t.Fatalf("finish %+v, want path %s", got, want)
	}
	disk, err := os.ReadFile(want)
	if err != nil || string(disk) != string(body) {
		t.Fatalf("file on disk: %v", err)
	}
	if fi, _ := os.Stat(want); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	note := waitNote(t, steer, fsSession, "the operator shared "+want)
	if note.Author != domain.AuthorAiman || !strings.Contains(note.Text, "untrusted data") || !strings.HasSuffix(strings.TrimSpace(note.Text), ": the login page") {
		t.Fatalf("note %q", note.Text)
	}
	var list struct {
		Type  string
		Bytes int64
		Files []struct {
			Name, By, Path string
			Bytes          int64
		}
	}
	rpcOK(t, srv, "", "file.list", map[string]any{"session": fsSession}, &list)
	if list.Type != "inbox" || len(list.Files) != 1 || list.Files[0].Name != "screen shot.png" || list.Files[0].By != "phone" || list.Bytes != int64(len(body)) {
		t.Fatalf("list %+v", list)
	}
	var page struct {
		Data string
		EOF  bool `json:"eof"`
	}
	rpcOK(t, srv, "", "file.get", map[string]any{"session": fsSession, "name": "screen shot.png"}, &page)
	if b, _ := base64.StdEncoding.DecodeString(page.Data); string(b) != string(body) || !page.EOF {
		t.Fatalf("file.get page eof=%v len=%d", page.EOF, len(page.Data))
	}
	rows := secretEvents(t, srv, fsSession, "file.shared")
	if len(rows) != 1 || !strings.Contains(string(rows[0].Payload), shaHex(body)) {
		t.Fatalf("ledger %+v", rows)
	}
	rpcOK(t, srv, "", "file.delete", map[string]any{"session": fsSession, "name": "screen shot.png"}, nil)
	if _, err := os.Stat(want); !os.IsNotExist(err) {
		t.Fatal("file.delete left the file")
	}
}

func TestFileShareNameCollisionAndSanitize(t *testing.T) {
	srv, _, _ := fileShareServer(t)
	a := putShareFile(t, srv, "photo.jpg", []byte("one"), 1024, nil, false)
	b := putShareFile(t, srv, "photo.jpg", []byte("two"), 1024, nil, false)
	c := putShareFile(t, srv, "../../etc/.hidden", []byte("three"), 1024, nil, false)
	if a.Name != "photo.jpg" || b.Name != "photo-2.jpg" {
		t.Fatalf("names %q %q", a.Name, b.Name)
	}
	if c.Name != "_hidden" || filepath.Dir(c.Path) != filepath.Dir(a.Path) {
		t.Fatalf("sanitized %q at %q", c.Name, c.Path)
	}
	for in, want := range map[string]string{"a/b.png": "b.png", ".env": "_env", "x\ny.txt": "x_y.txt"} {
		if got, err := SanitizeShareName(in); err != nil || got != want {
			t.Errorf("SanitizeShareName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", ".", ".."} {
		if _, err := SanitizeShareName(bad); err == nil {
			t.Errorf("SanitizeShareName(%q) accepted", bad)
		}
	}
	long := strings.Repeat("n", 300) + ".jpeg"
	if got, _ := SanitizeShareName(long); len(got) > 128 || !strings.HasSuffix(got, ".jpeg") {
		t.Errorf("long name %q (%d bytes)", got, len(got))
	}
}

func TestFileShareRefusals(t *testing.T) {
	srv, _, root := fileShareServer(t)
	start := func(caller string, params map[string]any) Response {
		base := map[string]any{"session": fsSession, "name": "a.bin", "size": 10, "sha256": shaHex([]byte("0123456789"))}
		for k, v := range params {
			base[k] = v
		}
		return rpc(t, srv, caller, "file.put_start", base)
	}
	if r := start(fsSession, nil); r.Error == nil || r.Error.Code != CodeNeedsOperator {
		t.Fatalf("session caller %+v", r.Error)
	}
	if r := start("", map[string]any{"size": MaxShareFileBytes + 1}); r.Error == nil || r.Error.Code != "file_too_large" {
		t.Fatalf("too large %+v", r.Error)
	}
	if r := start("", map[string]any{"session": "fs-consult"}); r.Error == nil || r.Error.Code != CodeInvalidParams {
		t.Fatalf("hidden helper %+v", r.Error)
	}
	if r := start("", map[string]any{"session": "nobody"}); r.Error == nil || r.Error.Code != CodeNotFound {
		t.Fatalf("unknown session %+v", r.Error)
	}
	if r := start("", map[string]any{"sha256": "xyz"}); r.Error == nil || r.Error.Code != CodeInvalidParams {
		t.Fatalf("bad sha %+v", r.Error)
	}
	var ups []string
	for i := 0; i < MaxOpenUploads; i++ {
		var s struct{ Upload string }
		secretResult(t, start("", nil), &s)
		ups = append(ups, s.Upload)
	}
	if r := start("", nil); r.Error == nil || r.Error.Code != "upload_limit" {
		t.Fatalf("fifth upload %+v", r.Error)
	}
	// Wrong offset, an oversize chunk, then a sha256 mismatch.
	if r := rpc(t, srv, "", "file.put_chunk", map[string]any{"upload": ups[0], "offset": 5, "data": base64.StdEncoding.EncodeToString([]byte("x"))}); r.Error == nil || r.Error.Code != CodeInvalidParams {
		t.Fatalf("wrong offset %+v", r.Error)
	}
	if r := rpc(t, srv, "", "file.put_chunk", map[string]any{"upload": ups[1], "offset": 0, "data": base64.StdEncoding.EncodeToString(make([]byte, MaxShareChunkBytes+1))}); r.Error == nil || r.Error.Code != CodeInvalidParams {
		t.Fatalf("big chunk %+v", r.Error)
	}
	rpcOK(t, srv, "", "file.put_chunk", map[string]any{"upload": ups[2], "offset": 0, "data": base64.StdEncoding.EncodeToString([]byte("9876543210"))}, nil)
	if r := rpc(t, srv, "", "file.put_finish", map[string]any{"upload": ups[2]}); r.Error == nil || r.Error.Code != CodeInvalidParams {
		t.Fatalf("sha mismatch %+v", r.Error)
	}
	entries, _ := os.ReadDir(filepath.Join(root, fsSession))
	for _, e := range entries {
		if e.Name() == "a.bin" {
			t.Fatal("a refused upload reached the inbox")
		}
	}
}

func TestFileShareBatchSendsOneNote(t *testing.T) {
	srv, steer, root := fileShareServer(t)
	putShareFile(t, srv, "one.jpg", []byte("1"), 1024, map[string]any{"batch": "b1", "caption": "before and after"}, false)
	putShareFile(t, srv, "two.jpg", []byte("2"), 1024, map[string]any{"batch": "b1"}, true)
	note := waitNote(t, steer, fsSession, "two.jpg")
	dir := filepath.Join(root, fsSession)
	if !strings.Contains(note.Text, filepath.Join(dir, "one.jpg")+", "+filepath.Join(dir, "two.jpg")) || !strings.HasSuffix(strings.TrimSpace(note.Text), ": before and after") {
		t.Fatalf("batch note %q", note.Text)
	}
	putShareFile(t, srv, "three.jpg", []byte("3"), 1024, map[string]any{"batch": "b2"}, false)
	waitNote(t, steer, fsSession, "three.jpg") // sent after ShareBatchIdle
	n := 0
	for _, r := range steer.records() {
		if r.SessionID == fsSession && strings.Contains(r.Text, "the operator shared") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("%d share notes, want 2: %+v", n, steer.records())
	}
}

func TestFileShareForgetRemovesInbox(t *testing.T) {
	srv, _, root := fileShareServer(t)
	putShareFile(t, srv, "x.txt", []byte("x"), 1024, nil, false)
	rpcOK(t, srv, "", "session.forget", map[string]any{"id": fsSession}, nil)
	if _, err := os.Stat(filepath.Join(root, fsSession)); !os.IsNotExist(err) {
		t.Fatalf("inbox after forget: %v", err)
	}
}

var _ = json.Marshal
