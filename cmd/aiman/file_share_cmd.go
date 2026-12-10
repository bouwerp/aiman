package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/bouwerp/aiman/internal/server"
	"github.com/bouwerp/aiman/internal/usecase"
)

const fileShareUsage = `usage:
  aiman file put --session S [--caption C] PATH...
  aiman file ls [--session S] [--json]   no --session in a session: its own inbox
  aiman file rm --session S NAME`

// rpcCaller calls one serve method and decodes its result into out.
type rpcCaller func(method string, params any, out any) error

// sharedFile is what serve stored for one shared file.
type sharedFile = usecase.SharedFile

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
	if *session == "" && verb != "ls" {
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
		params := map[string]any{}
		if *session != "" {
			params["session"] = *session
		}
		if err := call("file.list", params, &out); err != nil {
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

// shareFiles uploads each path as one batch through usecase.ShareFiles.
func shareFiles(call rpcCaller, session, caption, source string, paths []string, progress func(name string, sent, total int64)) ([]sharedFile, error) {
	return usecase.ShareFiles(usecase.ShareCall(call), session, caption, source, paths, progress)
}
