package server

import (
	"slices"
	"strings"
	"testing"
)

// Acceptance test for P1a of docs/specs/aws-console-login.md: the contract for
// console sign-in lands before the engine, the TUI and the phone (D6).
//
// Constants this test fixes (internal/server/protocol.go):
//
//	CodeAWSNoConsole       = "aws_no_console"
//	CodeAWSCLIOld          = "aws_cli_old"
//	CodeAWSConsoleIdentity = "aws_console_identity"

func TestAWSConsoleErrorCodes(t *testing.T) {
	for got, want := range map[string]string{
		CodeAWSNoConsole:       "aws_no_console",
		CodeAWSCLIOld:          "aws_cli_old",
		CodeAWSConsoleIdentity: "aws_console_identity",
	} {
		if got != want {
			t.Errorf("code %q, want %q", got, want)
		}
	}
	codes := specEnum(t, loadOpenAPI(t), "RpcError", "properties", "code")
	for _, c := range []string{"aws_no_sso", "aws_rate_limited", "aws_no_console", "aws_cli_old", "aws_console_identity"} {
		if !slices.Contains(codes, c) {
			t.Errorf("RpcError.code enum lacks %q", c)
		}
	}
}

// consoleSpecNode walks components.schemas.<schema>.<path...>, following a
// $ref at any step, and returns the mapping it ends on (nil when absent).
func consoleSpecNode(spec map[string]any, schema string, path ...string) map[string]any {
	schemas, _ := spec["components"].(map[string]any)["schemas"].(map[string]any)
	resolve := func(m map[string]any) map[string]any {
		for i := 0; i < 8 && m != nil; i++ {
			ref, ok := m["$ref"].(string)
			if !ok {
				return m
			}
			m, _ = schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
		}
		return m
	}
	node := resolve(asMap(schemas[schema]))
	for _, k := range path {
		if node == nil {
			return nil
		}
		node = resolve(asMap(node[k]))
	}
	return node
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func enumOf(m map[string]any) []string {
	var out []string
	list, _ := m["enum"].([]any)
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func TestOpenAPIAWSConsoleContract(t *testing.T) {
	spec := loadOpenAPI(t)

	methods := specEnum(t, spec, "RpcRequest", "properties", "method")
	for _, m := range []string{"aws.status", "aws.login_start", "aws.login_status", "aws.login_code", "aws.logout"} {
		if !slices.Contains(methods, m) {
			t.Errorf("RpcRequest.method lacks %q", m)
		}
	}

	// aws.login_start {profile, method: sso|console}; aws.login_code {login_id, code}.
	method := consoleSpecNode(spec, "RpcParams", "properties", "method")
	if method == nil {
		t.Fatal("RpcParams has no method property (aws.login_start method: sso|console)")
	}
	if got := enumOf(method); !slices.Equal(got, []string{"sso", "console"}) {
		t.Errorf("RpcParams.method enum = %v, want [sso console]", got)
	}
	for _, p := range []string{"profile", "login_id", "code"} {
		if consoleSpecNode(spec, "RpcParams", "properties", p) == nil {
			t.Errorf("RpcParams lacks %q", p)
		}
	}

	// aws.login_start / aws.login_status answers.
	login := consoleSpecNode(spec, "AWSLogin", "properties")
	if login == nil {
		t.Fatal("AWSLogin has no properties")
	}
	for _, p := range []string{"method", "verification_uri"} {
		if login[p] == nil {
			t.Errorf("AWSLogin lacks %q", p)
		}
	}
	if got := enumOf(consoleSpecNode(spec, "AWSLogin", "properties", "method")); !slices.Equal(got, []string{"sso", "console"}) {
		t.Errorf("AWSLogin.method enum = %v, want [sso console]", got)
	}
	states := enumOf(consoleSpecNode(spec, "AWSLogin", "properties", "state"))
	for _, s := range []string{"pending", "awaiting_code", "verifying", "minting", "done", "expired", "failed"} {
		if !slices.Contains(states, s) {
			t.Errorf("AWSLogin.state enum lacks %q (have %v)", s, states)
		}
	}

	// aws.status: per profile console_ready and console_session_ends_at; the
	// host's AWS CLI as cli {version, path, state}.
	prof := consoleSpecNode(spec, "AWSProfileStatus", "properties")
	for _, p := range []string{"console_ready", "console_session_ends_at"} {
		if prof == nil || prof[p] == nil {
			t.Errorf("AWSProfileStatus lacks %q", p)
		}
	}
	cli := consoleSpecNode(spec, "AWSStatusResult", "properties", "cli")
	if cli == nil {
		t.Fatal("AWSStatusResult lacks cli")
	}
	cliProps := asMap(cli["properties"])
	for _, p := range []string{"version", "path", "state"} {
		if cliProps[p] == nil {
			t.Errorf("AWSStatusResult.cli lacks %q", p)
		}
	}
	cliStates := enumOf(consoleSpecNode(spec, "AWSStatusResult", "properties", "cli", "properties", "state"))
	for _, s := range []string{"ok", "installing", "failed", "missing"} {
		if !slices.Contains(cliStates, s) {
			t.Errorf("AWSStatusResult.cli.state enum lacks %q (have %v)", s, cliStates)
		}
	}

	// Ledger kinds.
	kinds := enumOf(consoleSpecNode(spec, "AWSLogEvent", "properties", "kind"))
	for _, k := range []string{"aws.login_started", "aws.login_finished", "aws.console_minted", "aws.console_ended"} {
		if !slices.Contains(kinds, k) {
			t.Errorf("AWSLogEvent.kind enum lacks %q (have %v)", k, kinds)
		}
	}
}
