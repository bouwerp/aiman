package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"text/tabwriter"

	"github.com/bouwerp/aiman/internal/cgroup"
	"github.com/bouwerp/aiman/internal/server"
)

const resourcesUsage = "Usage: aiman resources [--session NAME] [--json]\n" +
	"       aiman resources settings [--session-memory-high S] [--session-memory-max S] [--session-swap-max S] [--slice-memory-high S|derived] [--force] [--json]\n"

// runLimitsOrResources routes `aiman limits` (provider limits) and `aiman
// resources` (session memory and CPU), the two read-only usage reports.
func runLimitsOrResources(args []string, in io.Reader, out io.Writer) error {
	if args[0] == "resources" {
		return runResources(args[1:], out)
	}
	return runLimits(args[1:], in, out)
}

// runResources is `aiman resources`: each session's memory, CPU and
// pressure against its limits, with the slice and host totals.
func runResources(args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "settings" {
		return runResourcesSettings(args[1:], out)
	}
	flags, rest := takeFlags(args)
	if len(rest) != 0 {
		fmt.Fprint(os.Stderr, resourcesUsage)
		return errUsage
	}
	sock, err := socketPath()
	if err != nil {
		writeCLIError(server.CodeServerNotRunning, err.Error())
		return err
	}
	params := map[string]any{}
	if v := flags["session"]; v != "" {
		params["session"] = v
	}
	if flags["json"] != "" {
		return callAndPrint(sock, "resources.get", params)
	}
	resp, err := server.Call(sock, "resources.get", params)
	if err != nil {
		writeCLIError(server.CodeServerNotRunning, err.Error())
		return err
	}
	if resp.Error != nil {
		writeCLIResponseError(resp.Error)
		return errors.New(resp.Error.Message)
	}
	return printResources(out, resp.Result)
}

func printResources(out io.Writer, result any) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	var body struct {
		Resources server.ResourcesReport `json:"resources"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return err
	}
	r := body.Resources
	if !r.Supported {
		fmt.Fprintln(out, "unsupported: this host has no user systemd, so sessions run without their own limits")
		return nil
	}
	fmt.Fprintf(out, "host pressure: memory %.0f%%  cpu %.0f%%  io %.0f%%\n", r.Host.Memory, r.Host.CPU, r.Host.IO)
	if u := r.UserSlice; u != nil {
		fmt.Fprintf(out, "user slice:    %s\n", memoryOfLimit(u.MemoryCurrent, u.MemoryHigh))
	}
	if u := r.SessionsSlice; u != nil {
		fmt.Fprintf(out, "all sessions:  %s\n", memoryOfLimit(u.MemoryCurrent, u.MemoryHigh))
	}
	if u := r.ServeUnit; u != nil {
		fmt.Fprintf(out, "serve unit:    %s\n", memoryOfLimit(u.MemoryCurrent, u.MemoryHigh))
	}
	for _, u := range r.Unscoped {
		name := u.Name
		if name == "" {
			name = u.ID
		}
		fmt.Fprintf(out, "unscoped:      %s runs without limits; restart to move its memory and scratch\n", name)
	}
	if r.Missing != "" {
		fmt.Fprintf(out, "session %s has no scope: it runs without limits until its terminal is restarted or the operator runs aiman session adopt-scope\n", r.Missing)
		return nil
	}
	if len(r.Sessions) == 0 {
		fmt.Fprintln(out, "no session scopes")
		return nil
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "SESSION\tMEMORY\tMAX\tANON\tSHMEM\tPRESSURE\tCPU\tPIDS\tOOM")
	for _, s := range r.Sessions {
		name := s.Name
		if name == "" {
			name = s.ID
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%.0f%%\t%.0f%%\t%d\t%d\n", name,
			memoryOfLimit(s.MemoryCurrent, s.MemoryHigh), cgroup.FormatSize(s.MemoryMax),
			cgroup.FormatSize(s.Anon), cgroup.FormatSize(s.Shmem), s.MemoryPressure, s.CPUPercent, s.Pids, s.OOMKills)
	}
	return w.Flush()
}

// memoryOfLimit renders "5.2G/6G (87%)", or the bare size with no limit.
func memoryOfLimit(cur, high int64) string {
	if high <= 0 {
		return cgroup.FormatSize(cur)
	}
	return fmt.Sprintf("%s/%s (%d%%)", cgroup.FormatSize(cur), cgroup.FormatSize(high), cur*100/high)
}

// runResourcesSettings is `aiman resources settings`: the host's session
// defaults and sessions slice, and with a size flag a change of them that
// serve applies to every running session at once.
func runResourcesSettings(args []string, out io.Writer) error {
	flags, rest := takeFlags(args)
	if len(rest) != 0 {
		fmt.Fprint(os.Stderr, resourcesUsage)
		return errUsage
	}
	sock, err := socketPath()
	if err != nil {
		writeCLIError(server.CodeServerNotRunning, err.Error())
		return err
	}
	session := map[string]any{}
	for flag, param := range map[string]string{
		"session-memory-high": "memory_high", "session-memory-max": "memory_max", "session-swap-max": "memory_swap_max",
	} {
		if v, ok := flags[flag]; ok {
			session[param] = v
		}
	}
	params := map[string]any{}
	if len(session) > 0 {
		params["session"] = session
	}
	if v, ok := flags["slice-memory-high"]; ok {
		if v == "derived" {
			v = ""
		}
		params["sessions_slice"] = map[string]any{"memory_high": v}
	}
	method := "resources.settings"
	if len(params) > 0 {
		method = "resources.settings_set"
		if flags["force"] != "" {
			params["force"] = true
		}
	}
	if flags["json"] != "" {
		return callAndPrint(sock, method, params)
	}
	resp, err := server.Call(sock, method, params)
	if err != nil {
		writeCLIError(server.CodeServerNotRunning, err.Error())
		return err
	}
	if resp.Error != nil {
		writeCLIResponseError(resp.Error)
		return errors.New(resp.Error.Message)
	}
	return printResourcesSettings(out, resp.Result)
}

func printResourcesSettings(out io.Writer, result any) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	var r struct {
		server.ResourcesSettings
		Applied    []string             `json:"applied"`
		Overridden []string             `json:"overridden"`
		OverHigh   []server.HeldSession `json:"over_high"`
		Failed     []server.FailedScope `json:"failed"`
		SliceError string               `json:"slice_error"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return err
	}
	l := r.Session
	fmt.Fprintf(out, "source:         %s\n", r.Source)
	fmt.Fprintf(out, "session:        high %s  max %s  swap %s\n",
		cgroup.FormatSize(l.MemoryHigh), cgroup.FormatSize(l.MemoryMax), cgroup.FormatSize(l.MemorySwapMax))
	slice := "none"
	if r.SessionsSlice.MemoryHigh > 0 {
		slice = cgroup.FormatSize(r.SessionsSlice.MemoryHigh)
	}
	if r.SessionsSlice.Derived {
		slice += " (derived)"
	}
	fmt.Fprintf(out, "sessions slice: %s\n", slice)
	if u := r.UserSlice; u.MemoryHigh > 0 || u.MemoryMax > 0 {
		fmt.Fprintf(out, "user slice:     high %s  max %s\n", cgroup.FormatSize(u.MemoryHigh), cgroup.FormatSize(u.MemoryMax))
	}
	if !r.Supported {
		fmt.Fprintln(out, "unsupported: this host has no user systemd, so the limits do nothing")
	}
	if r.Applied != nil {
		fmt.Fprintf(out, "applied to %d running sessions", len(r.Applied))
		if len(r.Overridden) > 0 {
			fmt.Fprintf(out, " (%d keep their own override)", len(r.Overridden))
		}
		fmt.Fprintln(out)
	}
	for _, h := range r.OverHigh {
		fmt.Fprintf(out, "over memory_high: %s holds %s and is throttled\n", nameOr(h.Name, h.ID), cgroup.FormatSize(h.Held))
	}
	for _, f := range r.Failed {
		fmt.Fprintf(out, "failed: %s: %s\n", f.ID, f.Error)
	}
	if r.SliceError != "" {
		fmt.Fprintf(out, "sessions slice not changed: %s\n", r.SliceError)
	}
	for _, w := range r.Warnings {
		fmt.Fprintf(out, "warning: %s\n", w)
	}
	return nil
}

func nameOr(name, id string) string {
	if name != "" {
		return name
	}
	return id
}
