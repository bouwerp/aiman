package gateway

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/bouwerp/aiman/internal/server"
)

// uploadFile is POST /v1/sessions/{id}/files: the body is the raw file, and
// the gateway streams it to serve as file.put_start, one file.put_chunk per
// server.MaxShareChunkBytes piece and file.put_finish. The body is never held
// whole in memory.
func (s *Server) uploadFile(w http.ResponseWriter, r *http.Request) {
	name, err := url.PathUnescape(r.Header.Get("X-Aiman-File-Name"))
	if err != nil || strings.TrimSpace(name) == "" {
		http.Error(w, "X-Aiman-File-Name is required", http.StatusBadRequest)
		return
	}
	sum := r.Header.Get("X-Aiman-File-Sha256")
	if b, err := hex.DecodeString(sum); err != nil || len(b) != 32 {
		http.Error(w, "X-Aiman-File-Sha256 must be 64 hex characters", http.StatusBadRequest)
		return
	}
	if r.ContentLength < 0 {
		http.Error(w, "Content-Length is required", http.StatusLengthRequired)
		return
	}
	if r.ContentLength > server.MaxShareFileBytes {
		http.Error(w, "file too large", http.StatusRequestEntityTooLarge)
		return
	}
	caption, err := url.PathUnescape(r.Header.Get("X-Aiman-File-Caption"))
	if err != nil {
		http.Error(w, "X-Aiman-File-Caption is not URL-escaped", http.StatusBadRequest)
		return
	}
	last := false
	switch strings.ToLower(r.Header.Get("X-Aiman-File-Last")) {
	case "1", "true":
		last = true
	}

	c := serveClient(s.Socket)
	call := func(method string, params any) (server.Response, error) {
		raw, _ := json.Marshal(params)
		return c.CallRaw(method, raw)
	}
	fail := func(resp server.Response, err error) bool {
		if err == nil && resp.Error == nil {
			return false
		}
		writeSocketResponse(w, resp, err)
		return true
	}

	resp, err := call("file.put_start", map[string]any{
		"session": r.PathValue("id"), "name": name, "size": r.ContentLength,
		"sha256": strings.ToLower(sum), "mime": r.Header.Get("Content-Type"),
		"caption": caption, "batch": r.Header.Get("X-Aiman-File-Batch"), "source": "phone",
	})
	if fail(resp, err) {
		return
	}
	var started struct {
		Upload string `json:"upload"`
	}
	if b, _ := json.Marshal(resp.Result); json.Unmarshal(b, &started) != nil || started.Upload == "" {
		http.Error(w, "serve returned no upload id", http.StatusBadGateway)
		return
	}

	buf := make([]byte, server.MaxShareChunkBytes)
	var off int64
	for off < r.ContentLength {
		want := int64(len(buf))
		if rest := r.ContentLength - off; rest < want {
			want = rest
		}
		n, err := io.ReadFull(r.Body, buf[:want])
		if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
			http.Error(w, "reading the body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if int64(n) < want {
			http.Error(w, "the body ended before Content-Length", http.StatusBadRequest)
			return
		}
		resp, err = call("file.put_chunk", map[string]any{
			"upload": started.Upload, "offset": off,
			"data": base64.StdEncoding.EncodeToString(buf[:n]),
		})
		if fail(resp, err) {
			return
		}
		off += int64(n)
	}
	resp, err = call("file.put_finish", map[string]any{"upload": started.Upload, "last": last})
	writeSocketResponse(w, resp, err)
}
