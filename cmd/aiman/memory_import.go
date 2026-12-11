package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/bouwerp/aiman/internal/server"
)

// memoryImportReply is memory.import's answer as the CLI prints it.
type memoryImportReply struct {
	DryRun   bool           `json:"dry_run"`
	Imported int            `json:"imported"`
	Already  int            `json:"already"`
	Skipped  int            `json:"skipped"`
	Notes    int            `json:"notes"`
	Agent    int            `json:"agent"`
	Banks    map[string]int `json:"banks"`
}

// runMemoryImport is `aiman memory import [--dry-run] [--json]`: serve moves
// every context note and agent-native memory into memory once.
func runMemoryImport(args []string) error {
	fs := flag.NewFlagSet("memory import", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dryRun := fs.Bool("dry-run", false, "count what would be imported; write nothing")
	asJSON := fs.Bool("json", false, "print serve's result")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: aiman memory import [--dry-run] [--json]")
		return errUsage
	}
	sock, err := socketPath()
	if err != nil {
		writeCLIError(server.CodeUnavailable, err.Error())
		return err
	}
	params := map[string]any{}
	if *dryRun {
		params["dry_run"] = true
	}
	resp, err := server.Call(sock, "memory.import", params)
	if err != nil {
		writeCLIError(server.CodeUnavailable, err.Error())
		return err
	}
	if resp.Error != nil {
		writeCLIError(resp.Error.Code, resp.Error.Message)
		return errors.New(resp.Error.Message)
	}
	if *asJSON {
		return writeJSON(resp.Result)
	}
	raw, err := json.Marshal(resp.Result)
	if err != nil {
		return err
	}
	var r memoryImportReply
	if err := json.Unmarshal(raw, &r); err != nil {
		return err
	}
	printMemoryImport(os.Stdout, r)
	return nil
}

func printMemoryImport(w io.Writer, r memoryImportReply) {
	prefix := ""
	if r.DryRun {
		prefix = "dry run: "
	}
	_, _ = fmt.Fprintf(w, "%simported %d (notes %d, agent %d), already %d, skipped %d\n",
		prefix, r.Imported, r.Notes, r.Agent, r.Already, r.Skipped)
	banks := make([]string, 0, len(r.Banks))
	for b := range r.Banks {
		banks = append(banks, b)
	}
	sort.Strings(banks)
	for _, b := range banks {
		_, _ = fmt.Fprintf(w, "  %s %d\n", b, r.Banks[b])
	}
	if !r.DryRun && r.Imported > 0 {
		_, _ = fmt.Fprintln(w, "import spends LLM tokens (consolidation); the daily cap holds the queue")
	}
}
