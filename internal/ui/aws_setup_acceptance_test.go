package ui

// Acceptance test for P2 of docs/specs/aws-signin-setup.md: the AWS page sets
// up the sign-in user through AWS CloudShell.
//
// Behaviour this test fixes:
//   - L on a console-capable row with the SSO facts asks s (SSO), c (console)
//     or u (set up the console sign-in user).
//   - u calls aws.setup_script {profile} through awsLoginRPC, copies the script
//     with OSC 52 through the package var copyOSC52, opens cloudshell_url
//     through openSSOBrowser, and shows iam_url and the two IAM steps (console
//     password, MFA device). It starts no sign-in.
//   - Errors read as sentences: aws_no_console names account_id; others show
//     serve's message.
//
// API this test fixes:
//
//	var copyOSC52 = func(text string) error // writes OSC 52 to the terminal

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/usecase"
)

const (
	tuiSetupScript     = "#!/usr/bin/env bash\nset -euo pipefail\necho 'aiman-signin ready'\n"
	tuiSetupCloudShell = "https://us-east-2.console.aws.amazon.com/cloudshell/home?region=us-east-2"
	tuiSetupIAM        = "https://console.aws.amazon.com/iam/home#/users/details/aiman-signin?section=security_credentials"
)

func stubOSC52(t *testing.T) *[]string {
	t.Helper()
	var copied []string
	prev := copyOSC52
	copyOSC52 = func(text string) error { copied = append(copied, text); return nil }
	t.Cleanup(func() { copyOSC52 = prev })
	return &copied
}

func setupAnswer() json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"type": "aws_setup_script", "profile": "dev", "user_name": "aiman-signin",
		"script": tuiSetupScript, "cloudshell_url": tuiSetupCloudShell, "iam_url": tuiSetupIAM,
	})
	return b
}

// pressSetup presses L then u on the dev row and drives the result.
func pressSetup(t *testing.T, done func(AWSCredentialsModel) bool) AWSCredentialsModel {
	t.Helper()
	m, cmd := feedSSO(t, consoleModel(true), pressKey("L"))
	if cmd != nil {
		t.Fatal("L with both methods must ask first")
	}
	view := strings.ToLower(m.viewString())
	if !strings.Contains(view, "set up") {
		t.Fatalf("the question must offer set up (u):\n%s", m.viewString())
	}
	m, cmd = feedSSO(t, m, pressKey("u"))
	if cmd == nil {
		t.Fatal("u started nothing")
	}
	return driveConsole(t, m, cmd, 3, done)
}

func TestAWSSetupCopiesScriptAndOpensCloudShell(t *testing.T) {
	opened := stubBrowser(t)
	copied := stubOSC52(t)
	f := &fakeAWSLoginRPC{answer: func(method string) (json.RawMessage, error) {
		if method == "aws.setup_script" {
			return setupAnswer(), nil
		}
		return nil, errors.New("unexpected " + method)
	}}
	f.install(t)

	m := pressSetup(t, func(AWSCredentialsModel) bool { return len(*copied) > 0 })

	f.mu.Lock()
	calls := append([]string(nil), f.calls...)
	var params map[string]string
	if len(f.params) > 0 {
		b, _ := json.Marshal(f.params[0])
		_ = json.Unmarshal(b, &params)
	}
	f.mu.Unlock()
	if len(calls) != 1 || calls[0] != "aws.setup_script" || params["profile"] != "dev" {
		t.Fatalf("calls = %v params %v, want one aws.setup_script {profile: dev}", calls, params)
	}
	if len(*copied) != 1 || (*copied)[0] != tuiSetupScript {
		t.Fatalf("copied %q, want the script once", *copied)
	}
	if len(*opened) != 1 || (*opened)[0] != tuiSetupCloudShell {
		t.Fatalf("opened %v, want cloudshell_url once", *opened)
	}
	view := m.viewString()
	low := strings.ToLower(view)
	if !strings.Contains(view, tuiSetupIAM) {
		t.Errorf("the page must show iam_url:\n%s", view)
	}
	for _, want := range []string{"cloudshell", "password", "mfa"} {
		if !strings.Contains(low, want) {
			t.Errorf("the page must mention %q:\n%s", want, view)
		}
	}
	if m.SSOPolling() {
		t.Error("setup must not start a sign-in")
	}
}

func TestAWSSetupErrorsAreReadable(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"no console", &usecase.RPCError{Code: "aws_no_console", Message: "profile has no account_id"}, "account_id"},
		{"other", &usecase.RPCError{Code: "unavailable", Message: "aws: no delegations on this host"}, "no delegations on this host"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opened := stubBrowser(t)
			copied := stubOSC52(t)
			f := &fakeAWSLoginRPC{answer: func(string) (json.RawMessage, error) { return nil, tc.err }}
			f.install(t)
			m := pressSetup(t, func(m AWSCredentialsModel) bool {
				f.mu.Lock()
				n := len(f.calls)
				f.mu.Unlock()
				return n == 1 && !m.Busy()
			})
			if !strings.Contains(m.viewString(), tc.want) {
				t.Fatalf("view lacks %q:\n%s", tc.want, m.viewString())
			}
			if len(*copied) != 0 || len(*opened) != 0 {
				t.Errorf("copied %v opened %v after an error, want nothing", *copied, *opened)
			}
		})
	}
}
