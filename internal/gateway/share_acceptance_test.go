package gateway

// Acceptance tests for docs/specs/SHARE.md piece G. Do not edit.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/bouwerp/aiman/internal/server"
)

func TestShareAllowlist(t *testing.T) {
	for _, m := range []string{"secret.list", "file.list", "file.get"} {
		if !deviceMayCall(m, false) {
			t.Errorf("%s must be a device read method", m)
		}
	}
	if !deviceMayCall("file.delete", false) {
		t.Error("file.delete must be a device write method")
	}
	for _, m := range []string{"secret.set", "secret.delete"} {
		if deviceMayCall(m, false) || !deviceMayCall(m, true) {
			t.Errorf("%s must need allow_destructive", m)
		}
	}
	for _, m := range []string{"secret.get", "file.put_start", "file.put_chunk", "file.put_finish"} {
		if deviceMayCall(m, true) {
			t.Errorf("%s must be on no device list", m)
		}
	}
}

type shareCall struct {
	Method string
	Params map[string]any
}

type shareRig struct {
	h     http.Handler
	mu    sync.Mutex
	calls []shareCall
	got   []byte
}

func newShareRig(t *testing.T) (*shareRig, string) {
	t.Helper()
	rig := &shareRig{}
	sock := startEchoUnix(t, func(conn net.Conn, line []byte) {
		var req server.Request
		_ = json.Unmarshal(line, &req)
		var p map[string]any
		_ = json.Unmarshal(req.Params, &p)
		rig.mu.Lock()
		rig.calls = append(rig.calls, shareCall{req.Method, p})
		var result any
		switch req.Method {
		case "file.put_start":
			result = map[string]any{"type": "file_upload", "upload": "u1", "received": 0}
		case "file.put_chunk":
			d, _ := base64.StdEncoding.DecodeString(p["data"].(string))
			rig.got = append(rig.got, d...)
			result = map[string]any{"type": "file_upload", "upload": "u1", "received": len(rig.got)}
		case "file.put_finish":
			result = map[string]any{"type": "file_shared", "name": "IMG 1.jpg", "path": "/inbox/IMG 1.jpg", "bytes": len(rig.got)}
		default:
			result = map[string]any{"type": "ok"}
		}
		rig.mu.Unlock()
		out, _ := server.EncodeResponse(server.Response{ID: req.ID, Result: result})
		_, _ = conn.Write(out)
	})
	dir := t.TempDir()
	devices := NewDeviceStore(filepath.Join(dir, DevicesFileName))
	_, tok, err := devices.Create("phone", "me@example.com")
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{Socket: sock, Auth: Auth{Token: hostToken, Devices: devices, WhoIs: func(context.Context, string) (string, error) { return "me@example.com", nil }}, Push: mustStore(t), PairCodes: NewPairCodes(filepath.Join(dir, PairCodesFileName))}
	rig.h = srv.Handler()
	return rig, tok
}

func (r *shareRig) post(tok string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/sessions/s-1/files", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+tok)
	for k, v := range hdr {
		req.Header.Set(k, v)
		if k == "Content-Length" {
			req.ContentLength, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, req)
	return rec
}

func TestShareRouteStreamsChunks(t *testing.T) {
	rig, tok := newShareRig(t)
	body := []byte(strings.Repeat("j", server.MaxShareChunkBytes*2+7))
	sum := sha256.Sum256(body)
	rec := rig.post(tok, body, map[string]string{
		"X-Aiman-File-Name":    url.PathEscape("IMG 1.jpg"),
		"X-Aiman-File-Sha256":  hex.EncodeToString(sum[:]),
		"Content-Type":         "image/jpeg",
		"X-Aiman-File-Caption": url.PathEscape("before & after"),
		"X-Aiman-File-Batch":   "b9",
		"X-Aiman-File-Last":    "1",
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "file_shared") {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if string(rig.got) != string(body) {
		t.Fatalf("serve got %d bytes, want %d", len(rig.got), len(body))
	}
	var methods []string
	for _, c := range rig.calls {
		methods = append(methods, c.Method)
	}
	if strings.Join(methods, ",") != "file.put_start,file.put_chunk,file.put_chunk,file.put_chunk,file.put_finish" {
		t.Fatalf("calls %v", methods)
	}
	start := rig.calls[0].Params
	if start["session"] != "s-1" || start["name"] != "IMG 1.jpg" || start["source"] != "phone" || start["mime"] != "image/jpeg" ||
		start["caption"] != "before & after" || start["batch"] != "b9" || start["size"] != float64(len(body)) {
		t.Fatalf("put_start %v", start)
	}
	if last, _ := rig.calls[len(rig.calls)-1].Params["last"].(bool); !last {
		t.Fatalf("put_finish %v", rig.calls[len(rig.calls)-1].Params)
	}
}

func TestShareRouteRefusesBeforeServe(t *testing.T) {
	rig, tok := newShareRig(t)
	sum := sha256.Sum256([]byte("x"))
	good := hex.EncodeToString(sum[:])
	cases := []struct {
		name string
		hdr  map[string]string
		want int
	}{
		{"no name", map[string]string{"X-Aiman-File-Sha256": good}, http.StatusBadRequest},
		{"bad sha", map[string]string{"X-Aiman-File-Name": "a.jpg", "X-Aiman-File-Sha256": "zz"}, http.StatusBadRequest},
		{"too large", map[string]string{"X-Aiman-File-Name": "a.jpg", "X-Aiman-File-Sha256": good, "Content-Length": strconv.Itoa(server.MaxShareFileBytes + 1)}, http.StatusRequestEntityTooLarge},
	}
	for _, c := range cases {
		if rec := rig.post(tok, []byte("x"), c.hdr); rec.Code != c.want {
			t.Errorf("%s: status %d, want %d", c.name, rec.Code, c.want)
		}
	}
	if rec := rig.post("not-a-token", []byte("x"), map[string]string{"X-Aiman-File-Name": "a.jpg", "X-Aiman-File-Sha256": good}); rec.Code != http.StatusUnauthorized {
		t.Errorf("bad token: %d", rec.Code)
	}
	if len(rig.calls) != 0 {
		t.Fatalf("serve was called: %v", rig.calls)
	}
}
