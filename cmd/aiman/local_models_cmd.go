package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/ssh"
	"github.com/bouwerp/aiman/internal/localmodels"
	"github.com/bouwerp/aiman/internal/server"
	"github.com/bouwerp/aiman/internal/usecase"
)

const localModelsUsage = `Usage: aiman local-models [list] [--json] [--remote NAME]
       aiman local-models detect
       aiman local-models add <url> [--name N] [--key-env VAR] [--no-lean]
       aiman local-models enable|disable|remove <id>
       aiman local-models lean on|off <id>
       aiman local-models rename <id> <name>
Every subcommand takes --json and --remote NAME (run on that remote's serve).
`

const localModelsTooOld = "the host's aiman is too old for local models; update it (aiman host update)"

const localModelsTimeout = 30 * time.Second

// localModelsArgs parses the subcommands into a method, params and the
// remote name. --json is accepted anywhere and read by localModelsJSON.
func localModelsArgs(args []string) (method string, params map[string]any, remote string, ok bool) {
	var pos []string
	params = map[string]any{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--json":
		case "--no-lean":
			params["lean"] = false
		case "--remote", "--name", "--key-env":
			if i+1 >= len(args) {
				return "", nil, "", false
			}
			i++
			switch a {
			case "--remote":
				remote = args[i]
			case "--name":
				params["name"] = args[i]
			default:
				params["key_ref"] = args[i]
			}
		default:
			if strings.HasPrefix(a, "-") {
				return "", nil, "", false
			}
			pos = append(pos, a)
		}
	}
	if len(pos) == 0 {
		pos = []string{"list"}
	}
	verb, rest := pos[0], pos[1:]
	// Only add takes --name, --key-env and --no-lean.
	if verb != "add" && len(params) > 0 {
		return "", nil, "", false
	}
	fail := func() (string, map[string]any, string, bool) { return "", nil, "", false }
	switch verb {
	case "list", "detect":
		if len(rest) != 0 {
			return fail()
		}
		return "local_models." + verb, map[string]any{}, remote, true
	case "add":
		if len(rest) != 1 {
			return fail()
		}
		params["base_url"] = rest[0]
		return "local_models.add", params, remote, true
	case "enable", "disable":
		if len(rest) != 1 {
			return fail()
		}
		return "local_models.set", map[string]any{"id": rest[0], "enabled": verb == "enable"}, remote, true
	case "lean":
		if len(rest) != 2 || (rest[0] != "on" && rest[0] != "off") {
			return fail()
		}
		return "local_models.set", map[string]any{"id": rest[1], "lean": rest[0] == "on"}, remote, true
	case "rename":
		if len(rest) != 2 {
			return fail()
		}
		return "local_models.set", map[string]any{"id": rest[0], "name": rest[1]}, remote, true
	case "remove":
		if len(rest) != 1 {
			return fail()
		}
		return "local_models.remove", map[string]any{"id": rest[0]}, remote, true
	}
	return fail()
}

func localModelsJSON(args []string) bool {
	for _, a := range args {
		if a == "--json" {
			return true
		}
	}
	return false
}

// runLocalModels is `aiman local-models`.
func runLocalModels(args []string) error {
	method, params, remote, ok := localModelsArgs(args)
	if !ok {
		fmt.Fprint(os.Stderr, localModelsUsage)
		return errUsage
	}
	call, err := localModelsCaller(remote)
	if err != nil {
		return err
	}
	return localModelsRun(method, params, localModelsJSON(args), call, os.Stdout)
}

type localModelsCall func(method string, params map[string]any) (json.RawMessage, error)

// localModelsCaller calls the local serve's socket, or the named remote's
// serve over the RPC stream.
func localModelsCaller(remote string) (localModelsCall, error) {
	if remote == "" {
		sock, err := socketPath()
		if err != nil {
			writeCLIError(server.CodeServerNotRunning, err.Error())
			return nil, err
		}
		return func(method string, params map[string]any) (json.RawMessage, error) {
			resp, err := server.Call(sock, method, params)
			if err != nil {
				return nil, err
			}
			if resp.Error != nil {
				return nil, errors.New(resp.Error.Message)
			}
			raw, err := json.Marshal(resp.Result)
			return raw, err
		}, nil
	}
	cfg, err := config.Load()
	if err != nil {
		return nil, fmt.Errorf("read the laptop config: %w", err)
	}
	r, err := config.FindRemote(cfg.Remotes, remote)
	if err != nil {
		return nil, err
	}
	mgr := ssh.NewManager(ssh.Config{Host: r.Host, User: r.User, Root: r.Root})
	return func(method string, params map[string]any) (json.RawMessage, error) {
		ctx, cancel := context.WithTimeout(context.Background(), localModelsTimeout)
		defer cancel()
		switch method {
		case "local_models.list":
			return usecase.ServeRPC(ctx, mgr, "local_models.list", params)
		case "local_models.detect":
			return usecase.ServeRPC(ctx, mgr, "local_models.detect", params)
		case "local_models.add":
			return usecase.ServeRPC(ctx, mgr, "local_models.add", params)
		case "local_models.set":
			return usecase.ServeRPC(ctx, mgr, "local_models.set", params)
		case "local_models.remove":
			return usecase.ServeRPC(ctx, mgr, "local_models.remove", params)
		}
		return nil, fmt.Errorf("unknown method %s", method)
	}, nil
}

func localModelsRun(method string, params map[string]any, asJSON bool, call localModelsCall, out io.Writer) error {
	raw, err := call(method, params)
	if err != nil {
		if strings.Contains(err.Error(), "unknown method") || errors.Is(err, usecase.ErrRPCUnsupported) {
			err = errors.New(localModelsTooOld)
		}
		writeCLIError(server.CodeInvalidParams, err.Error())
		return err
	}
	if asJSON {
		_, err := fmt.Fprintln(out, string(raw))
		return err
	}
	switch method {
	case "local_models.list", "local_models.detect":
		var r localmodels.State
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		return printLocalModels(out, r.Endpoints)
	case "local_models.remove":
		fmt.Fprintf(out, "removed %v\n", params["id"])
		return nil
	}
	var r struct {
		Endpoint localmodels.EndpointState `json:"endpoint"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return err
	}
	return printLocalModels(out, []localmodels.EndpointState{r.Endpoint})
}

func printLocalModels(w io.Writer, eps []localmodels.EndpointState) error {
	if len(eps) == 0 {
		_, err := fmt.Fprintln(w, "no local model endpoints (aiman local-models detect, or add <url>)")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tKIND\tURL\tENABLED\tLEAN\tREACHABLE\tMODELS\tAPPLIED")
	for _, e := range eps {
		models := e.Models
		if len(models) == 0 {
			models = e.Observed
		}
		applied := "-"
		switch {
		case !e.Enabled:
		case e.Applied.OK:
			applied = "ok"
		case e.Applied.Error != "":
			applied = "error: " + e.Applied.Error
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", e.ID, dash(e.Name), dash(e.Kind), e.BaseURL,
			yesNo(e.Enabled), yesNo(e.Lean), yesNo(e.Reachable), strconv.Itoa(len(models)), applied)
	}
	return tw.Flush()
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
