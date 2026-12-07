package usecase

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
)

// ShareChunkBytes is the chunk size of an upload. It equals
// server.MaxShareChunkBytes, which usecase cannot import.
const ShareChunkBytes = 512 << 10

// ShareCall calls one serve method and decodes its result into out.
type ShareCall func(method string, params any, out any) error

// SharedFile is what serve stored for one shared file.
type SharedFile struct {
	Name, Path, SHA256, MIME string
	Bytes                    int64
}

// ShareFiles uploads each path in MaxShareChunkBytes chunks as one batch and
// returns what serve stored. progress may be nil.
func ShareFiles(call ShareCall, session, caption, source string, paths []string, progress func(name string, sent, total int64)) ([]SharedFile, error) {
	batch, err := randomBatchID()
	if err != nil {
		return nil, err
	}
	out := make([]SharedFile, 0, len(paths))
	for i, path := range paths {
		f, err := shareOneFile(call, session, caption, source, batch, path, i == len(paths)-1, progress)
		if err != nil {
			return out, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, f)
	}
	return out, nil
}

func shareOneFile(call ShareCall, session, caption, source, batch, path string, last bool, progress func(string, int64, int64)) (SharedFile, error) {
	fh, err := os.Open(path)
	if err != nil {
		return SharedFile{}, err
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		return SharedFile{}, err
	}
	if !fi.Mode().IsRegular() {
		return SharedFile{}, errors.New("not a regular file")
	}
	h := sha256.New()
	if _, err := io.Copy(h, fh); err != nil {
		return SharedFile{}, err
	}
	name := filepath.Base(path)
	size := fi.Size()
	params := map[string]any{
		"session": session, "name": name, "size": size, "sha256": hex.EncodeToString(h.Sum(nil)),
		"batch": batch, "source": source,
	}
	if mt := mime.TypeByExtension(filepath.Ext(name)); mt != "" {
		params["mime"] = mt
	}
	if caption != "" {
		params["caption"] = caption
	}
	var start struct {
		Upload string `json:"upload"`
	}
	if err := call("file.put_start", params, &start); err != nil {
		return SharedFile{}, err
	}
	if _, err := fh.Seek(0, io.SeekStart); err != nil {
		return SharedFile{}, err
	}
	buf := make([]byte, ShareChunkBytes)
	var sent int64
	for sent < size {
		n, err := io.ReadFull(fh, buf[:min(int64(len(buf)), size-sent)])
		if err != nil {
			return SharedFile{}, err
		}
		var ack struct {
			Received int64 `json:"received"`
		}
		if err := call("file.put_chunk", map[string]any{
			"upload": start.Upload, "offset": sent, "data": base64.StdEncoding.EncodeToString(buf[:n]),
		}, &ack); err != nil {
			return SharedFile{}, err
		}
		sent += int64(n)
		if progress != nil {
			progress(name, sent, size)
		}
	}
	var done struct {
		Name   string `json:"name"`
		Path   string `json:"path"`
		Bytes  int64  `json:"bytes"`
		SHA256 string `json:"sha256"`
		MIME   string `json:"mime"`
	}
	if err := call("file.put_finish", map[string]any{"upload": start.Upload, "last": last}, &done); err != nil {
		return SharedFile{}, err
	}
	return SharedFile{Name: done.Name, Path: done.Path, SHA256: done.SHA256, MIME: done.MIME, Bytes: done.Bytes}, nil
}

func randomBatchID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
