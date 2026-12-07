package main

// Acceptance tests for docs/specs/SHARE.md piece F (CLI). Do not edit.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/server"
)

type fakeShareCall struct {
	method string
	params map[string]any
}

func TestShareFilesChunksAsOneBatch(t *testing.T) {
	dir := t.TempDir()
	big := []byte(strings.Repeat("z", server.MaxShareChunkBytes+10))
	small := []byte("hello")
	pa, pb := filepath.Join(dir, "big.bin"), filepath.Join(dir, "small.txt")
	os.WriteFile(pa, big, 0o644)
	os.WriteFile(pb, small, 0o644)

	var calls []fakeShareCall
	got := map[string][]byte{}
	cur := ""
	call := func(method string, params any, out any) error {
		b, _ := json.Marshal(params)
		var p map[string]any
		json.Unmarshal(b, &p)
		calls = append(calls, fakeShareCall{method, p})
		var reply any
		switch method {
		case "file.put_start":
			cur = p["name"].(string)
			reply = map[string]any{"type": "file_upload", "upload": "u-" + cur}
		case "file.put_chunk":
			d, _ := base64.StdEncoding.DecodeString(p["data"].(string))
			if len(d) > server.MaxShareChunkBytes {
				t.Fatalf("chunk of %d bytes", len(d))
			}
			got[cur] = append(got[cur], d...)
			reply = map[string]any{"type": "file_upload", "received": len(got[cur])}
		case "file.put_finish":
			sum := sha256.Sum256(got[cur])
			reply = map[string]any{"type": "file_shared", "name": cur, "path": "/inbox/" + cur, "bytes": len(got[cur]), "sha256": hex.EncodeToString(sum[:])}
		}
		rb, _ := json.Marshal(reply)
		return json.Unmarshal(rb, out)
	}
	files, err := shareFiles(call, "care-b", "two files", "cli", []string{pa, pb}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Path != "/inbox/big.bin" || files[1].Bytes != int64(len(small)) {
		t.Fatalf("files %+v", files)
	}
	if string(got["big.bin"]) != string(big) || string(got["small.txt"]) != string(small) {
		t.Fatal("uploaded bytes differ")
	}
	var batch any
	finishes := 0
	for _, c := range calls {
		switch c.method {
		case "file.put_start":
			if c.params["session"] != "care-b" || c.params["source"] != "cli" || c.params["batch"] == nil || c.params["batch"] == "" {
				t.Fatalf("start %+v", c.params)
			}
			if batch == nil {
				batch = c.params["batch"]
			} else if c.params["batch"] != batch {
				t.Fatal("files of one put are in different batches")
			}
			want := sha256.Sum256(map[string][]byte{"big.bin": big, "small.txt": small}[c.params["name"].(string)])
			if c.params["sha256"] != hex.EncodeToString(want[:]) {
				t.Fatalf("sha256 %v", c.params["sha256"])
			}
		case "file.put_finish":
			finishes++
			if last, _ := c.params["last"].(bool); last != (finishes == 2) {
				t.Fatalf("finish %d last=%v", finishes, c.params["last"])
			}
		}
	}
	if finishes != 2 {
		t.Fatalf("%d finishes", finishes)
	}
}

func TestFileMethodsOnRPCAllowlist(t *testing.T) {
	for _, m := range []string{"file.put_start", "file.put_chunk", "file.put_finish", "file.list", "file.get", "file.delete"} {
		if !rpcMethods[m] {
			t.Errorf("%s is not on aiman rpc's allowlist", m)
		}
	}
}
