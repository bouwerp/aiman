package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/bouwerp/aiman/internal/server"
)

const fileShareUsage = `usage:
  aiman file put --session S [--caption C] PATH...
  aiman file ls --session S [--json]
  aiman file rm --session S NAME`

// rpcCaller calls one serve method and decodes its result into out.
type rpcCaller func(method string, params any, out any) error

// sharedFile is what serve stored for one shared file.
type sharedFile struct {
	Name, Path, SHA256, MIME string
	Bytes                    int64
}

// runFileShare is `aiman file`: the operator's side of a session's inbox.
func runFileShare(args []string) error {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, fileShareUsage)
		return errors.New("aiman file needs put, ls or rm")
	}
	verb, args := args[0], args[1:]
	fs := flag.NewFlagSet("file "+verb, flag.ContinueOnError)
	session := fs.String("session", "", "target session (id or name)")
	caption := fs.String("caption", "", "caption for the agent's note (put)")
	asJSON := fs.Bool("json", false, "print JSON (ls)")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, fileShareUsage) }
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *session == "" {
		fs.Usage()
		return errors.New("--session is required")
	}
	call := serveCaller()
	switch verb {
	case "put":
		if fs.NArg() == 0 {
			fs.Usage()
			return errors.New("put needs at least one path")
		}
		progress := func(name string, sent, total int64) {
			fmt.Fprintf(os.Stderr, "\r%s: %d/%d bytes", name, sent, total)
			if sent == total {
				fmt.Fprintln(os.Stderr)
			}
		}
		files, err := shareFiles(call, *session, *caption, "cli", fs.Args(), progress)
		if err != nil {
			return err
		}
		for _, f := range files {
			fmt.Printf("%s\t%d bytes\t%s\n", f.Path, f.Bytes, f.SHA256)
		}
		return nil
	case "ls":
		var out struct {
			Session string `json:"session"`
			Bytes   int64  `json:"bytes"`
			Files   []struct {
				Name   string    `json:"name"`
				Bytes  int64     `json:"bytes"`
				MIME   string    `json:"mime"`
				SHA256 string    `json:"sha256"`
				SentAt time.Time `json:"sent_at"`
				By     string    `json:"by"`
				Path   string    `json:"path"`
			} `json:"files"`
		}
		if err := call("file.list", map[string]any{"session": *session}, &out); err != nil {
			return err
		}
		if *asJSON {
			return writeJSON(out)
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		for _, f := range out.Files {
			fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\n", f.Name, f.Bytes, f.MIME, f.By, f.SentAt.Local().Format("2006-01-02 15:04"))
		}
		_ = tw.Flush()
		fmt.Printf("%d files, %d bytes\n", len(out.Files), out.Bytes)
		return nil
	case "rm":
		if fs.NArg() != 1 {
			fs.Usage()
			return errors.New("rm needs one file name")
		}
		return call("file.delete", map[string]any{"session": *session, "name": fs.Arg(0)}, &struct{}{})
	}
	fs.Usage()
	return fmt.Errorf("unknown file verb %q", verb)
}

// serveCaller calls this host's serve over its socket.
func serveCaller() rpcCaller {
	return func(method string, params any, out any) error {
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		sock, err := socketPath()
		if err != nil {
			return err
		}
		resp, err := server.CallRaw(sock, method, raw)
		if err != nil {
			return err
		}
		if resp.Error != nil {
			return fmt.Errorf("%s: %s", resp.Error.Code, resp.Error.Message)
		}
		b, err := json.Marshal(resp.Result)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, out)
	}
}

// shareFiles uploads each path in MaxShareChunkBytes chunks as one batch and
// returns what serve stored. progress may be nil.
func shareFiles(call rpcCaller, session, caption, source string, paths []string, progress func(name string, sent, total int64)) ([]sharedFile, error) {
	batch, err := randomBatchID()
	if err != nil {
		return nil, err
	}
	out := make([]sharedFile, 0, len(paths))
	for i, path := range paths {
		f, err := shareOneFile(call, session, caption, source, batch, path, i == len(paths)-1, progress)
		if err != nil {
			return out, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, f)
	}
	return out, nil
}

func shareOneFile(call rpcCaller, session, caption, source, batch, path string, last bool, progress func(string, int64, int64)) (sharedFile, error) {
	fh, err := os.Open(path)
	if err != nil {
		return sharedFile{}, err
	}
	defer fh.Close()
	fi, err := fh.Stat()
	if err != nil {
		return sharedFile{}, err
	}
	if !fi.Mode().IsRegular() {
		return sharedFile{}, errors.New("not a regular file")
	}
	h := sha256.New()
	if _, err := io.Copy(h, fh); err != nil {
		return sharedFile{}, err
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
		return sharedFile{}, err
	}
	if _, err := fh.Seek(0, io.SeekStart); err != nil {
		return sharedFile{}, err
	}
	buf := make([]byte, server.MaxShareChunkBytes)
	var sent int64
	for sent < size {
		n, err := io.ReadFull(fh, buf[:min(int64(len(buf)), size-sent)])
		if err != nil {
			return sharedFile{}, err
		}
		var ack struct {
			Received int64 `json:"received"`
		}
		if err := call("file.put_chunk", map[string]any{
			"upload": start.Upload, "offset": sent, "data": base64.StdEncoding.EncodeToString(buf[:n]),
		}, &ack); err != nil {
			return sharedFile{}, err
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
		return sharedFile{}, err
	}
	return sharedFile{Name: done.Name, Path: done.Path, SHA256: done.SHA256, MIME: done.MIME, Bytes: done.Bytes}, nil
}

func randomBatchID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
