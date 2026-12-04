package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/bouwerp/aiman/internal/server"
)

// runArtifactDefaults reads or changes the host's default share list.
func runArtifactDefaults(args []string) error {
	method, params, err := artifactDefaultsParams(args, readArtifactDefaults)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return artifactUsage()
	}
	if err := callArtifact(method, params); err != nil {
		return err
	}
	if method == "artifact.defaults_set" {
		fmt.Fprintln(os.Stderr, "Access admits only setup's viewers: run aiman artifact setup with --viewer or --viewer-domain for anyone new. Pages that exist keep their share list.")
	}
	return nil
}

// readArtifactDefaults reads the current defaults from serve, for add and
// remove, which send whole lists.
func readArtifactDefaults() (emails, domains []string, err error) {
	sock, err := socketPath()
	if err != nil {
		return nil, nil, err
	}
	var d struct {
		Share struct {
			Emails  []string `json:"emails"`
			Domains []string `json:"domains"`
		} `json:"share"`
	}
	resp, err := server.Call(sock, "artifact.defaults", map[string]any{})
	if err != nil {
		return nil, nil, err
	}
	if resp.Error != nil {
		return nil, nil, errors.New(resp.Error.Message)
	}
	raw, err := json.Marshal(resp.Result)
	if err != nil {
		return nil, nil, err
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, nil, err
	}
	return d.Share.Emails, d.Share.Domains, nil
}

// artifactDefaultsParams maps the defaults command line onto an RPC. With no
// verb and no flag it reads; add and remove change the lists serve has now;
// clear empties both; --design-pages on|off sets the switch.
func artifactDefaultsParams(args []string, current func() ([]string, []string, error)) (string, map[string]any, error) {
	verb := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "--") {
		verb, args = args[0], args[1:]
	}
	switch verb {
	case "", "add", "remove", "clear":
	default:
		return "", nil, fmt.Errorf("unknown defaults verb %q", verb)
	}
	var emails, domains []string
	params := map[string]any{}
	for len(args) > 0 {
		a := args[0]
		args = args[1:]
		key, val, inline := strings.Cut(strings.TrimPrefix(a, "--"), "=")
		if !strings.HasPrefix(a, "--") {
			return "", nil, fmt.Errorf("unexpected argument %q", a)
		}
		if !inline {
			if len(args) == 0 {
				return "", nil, fmt.Errorf("--%s needs a value", key)
			}
			val, args = args[0], args[1:]
		}
		switch key {
		case "email":
			emails = append(emails, strings.TrimSpace(val))
		case "domain":
			domains = append(domains, strings.TrimSpace(val))
		case "design-pages":
			switch val {
			case "on":
				params["design_pages"] = true
			case "off":
				params["design_pages"] = false
			default:
				return "", nil, fmt.Errorf("--design-pages takes on or off, not %q", val)
			}
		default:
			return "", nil, fmt.Errorf("unknown flag --%s", key)
		}
	}
	switch verb {
	case "":
		if len(emails)+len(domains) > 0 {
			return "", nil, errors.New("--email and --domain need add or remove")
		}
		if len(params) == 0 {
			return "artifact.defaults", map[string]any{}, nil
		}
	case "clear":
		if len(emails)+len(domains) > 0 {
			return "", nil, errors.New("clear takes no --email or --domain")
		}
		params["emails"], params["domains"] = []string{}, []string{}
	case "add", "remove":
		if len(emails)+len(domains) == 0 {
			return "", nil, fmt.Errorf("%s needs --email or --domain", verb)
		}
		curEmails, curDomains, err := current()
		if err != nil {
			return "", nil, err
		}
		if len(emails) > 0 {
			params["emails"] = changeList(curEmails, emails, verb == "add")
		}
		if len(domains) > 0 {
			params["domains"] = changeList(curDomains, domains, verb == "add")
		}
	}
	return "artifact.defaults_set", params, nil
}

// changeList adds or removes entries, ignoring case.
func changeList(cur, change []string, add bool) []string {
	out := make([]string, 0, len(cur)+len(change))
	for _, c := range cur {
		if add || !slices.ContainsFunc(change, func(x string) bool { return strings.EqualFold(x, c) }) {
			out = append(out, c)
		}
	}
	if add {
		out = append(out, change...)
	}
	return out
}
