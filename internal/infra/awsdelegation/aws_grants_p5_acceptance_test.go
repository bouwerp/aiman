package awsdelegation

// Acceptance tests for docs/specs/aws-grants.md §3 (piece P5): the
// aiman-delegated permission set references the session policy by name.
// Children must not edit this file.
//
// API these tests fix:
//
//	func AttachSessionPolicyRef(ctx context.Context, cli AWSCLI, instanceARN, permissionSetARN, profile string) (attached bool, err error)
//
// The signature carries no account id, so provisioning after the first
// attach targets ALL_PROVISIONED_ACCOUNTS.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

const (
	p5Instance = "arn:aws:sso:::instance/ssoins-1"
	p5PermSet  = "arn:aws:sso:::permissionSet/ssoins-1/ps-aiman"
)

// p5World answers the sso-admin calls AttachSessionPolicyRef may make.
// Provisioning succeeds at once, and a status poll also answers SUCCEEDED.
func p5World(refs []map[string]string) func(args []string) (string, error) {
	return func(args []string) (string, error) {
		j := func(v any) (string, error) {
			b, err := json.Marshal(v)
			return string(b), err
		}
		switch op(args) {
		case "sso-admin list-customer-managed-policy-references-in-permission-set":
			return j(map[string]any{"CustomerManagedPolicyReferences": refs})
		case "sso-admin attach-customer-managed-policy-reference-to-permission-set":
			return "", nil
		case "sso-admin provision-permission-set":
			return j(map[string]any{"PermissionSetProvisioningStatus": map[string]string{"RequestId": "prov-1", "Status": "SUCCEEDED"}})
		case "sso-admin describe-permission-set-provisioning-status":
			return j(map[string]any{"PermissionSetProvisioningStatus": map[string]string{"RequestId": "prov-1", "Status": "SUCCEEDED"}})
		}
		return "", fmt.Errorf("unexpected aws call: %v", args)
	}
}

func p5Calls(cli *scriptedAWS, name string) [][]string {
	var out [][]string
	for _, c := range cli.calls {
		if op(c) == name {
			out = append(out, c)
		}
	}
	return out
}

func p5NeverBoundary(t *testing.T, cli *scriptedAWS) {
	t.Helper()
	for _, c := range cli.calls {
		if strings.Contains(op(c), "permissions-boundary") {
			t.Errorf("permissions boundary call made: %v", c)
		}
	}
}

func TestGrantsPermissionSetAttachesMissingRef(t *testing.T) {
	cli := &scriptedAWS{handle: p5World([]map[string]string{{"Name": "other-policy", "Path": "/"}})}
	attached, err := AttachSessionPolicyRef(context.Background(), cli, p5Instance, p5PermSet, "acme-dev")
	if err != nil {
		t.Fatalf("AttachSessionPolicyRef: %v\ncalls: %v", err, cli.calls)
	}
	if !attached {
		t.Error("attached = false, want true for a missing reference")
	}
	lists := p5Calls(cli, "sso-admin list-customer-managed-policy-references-in-permission-set")
	if len(lists) == 0 {
		t.Fatal("never listed the permission set's customer managed references")
	}
	if got := flagValue(lists[0], "--permission-set-arn"); got != p5PermSet {
		t.Errorf("list --permission-set-arn = %q", got)
	}
	attaches := p5Calls(cli, "sso-admin attach-customer-managed-policy-reference-to-permission-set")
	if len(attaches) != 1 {
		t.Fatalf("attach calls = %d, want 1", len(attaches))
	}
	a := attaches[0]
	for flag, want := range map[string]string{
		"--instance-arn":                      p5Instance,
		"--permission-set-arn":                p5PermSet,
		"--customer-managed-policy-reference": "Name=aiman-session-acme-dev,Path=/aiman/",
	} {
		if got := flagValue(a, flag); got != want {
			t.Errorf("attach %s = %q, want %q", flag, got, want)
		}
	}
	provs := p5Calls(cli, "sso-admin provision-permission-set")
	if len(provs) != 1 {
		t.Fatalf("provision calls = %d, want 1 after the first attach", len(provs))
	}
	p := provs[0]
	for flag, want := range map[string]string{
		"--instance-arn":       p5Instance,
		"--permission-set-arn": p5PermSet,
		"--target-type":        "ALL_PROVISIONED_ACCOUNTS",
	} {
		if got := flagValue(p, flag); got != want {
			t.Errorf("provision %s = %q, want %q", flag, got, want)
		}
	}
	// Order: list, then attach, then provision.
	idx := map[string]int{}
	for i, c := range cli.calls {
		if _, seen := idx[op(c)]; !seen {
			idx[op(c)] = i
		}
	}
	if !(idx["sso-admin list-customer-managed-policy-references-in-permission-set"] < idx["sso-admin attach-customer-managed-policy-reference-to-permission-set"] &&
		idx["sso-admin attach-customer-managed-policy-reference-to-permission-set"] < idx["sso-admin provision-permission-set"]) {
		t.Errorf("call order = %v, want list, attach, provision", cli.calls)
	}
	p5NeverBoundary(t, cli)
}

func TestGrantsPermissionSetKeepsExistingRef(t *testing.T) {
	cli := &scriptedAWS{handle: p5World([]map[string]string{
		{"Name": "other-policy", "Path": "/"},
		{"Name": "aiman-session-acme-dev", "Path": "/aiman/"},
	})}
	attached, err := AttachSessionPolicyRef(context.Background(), cli, p5Instance, p5PermSet, "acme-dev")
	if err != nil {
		t.Fatalf("AttachSessionPolicyRef: %v", err)
	}
	if attached {
		t.Error("attached = true, want false when the reference is already listed")
	}
	if n := len(p5Calls(cli, "sso-admin attach-customer-managed-policy-reference-to-permission-set")); n != 0 {
		t.Errorf("attach calls = %d, want 0", n)
	}
	if n := len(p5Calls(cli, "sso-admin provision-permission-set")); n != 0 {
		t.Errorf("provision calls = %d, want 0", n)
	}
	p5NeverBoundary(t, cli)
}

func TestGrantsPermissionSetSanitisedName(t *testing.T) {
	cli := &scriptedAWS{handle: p5World(nil)}
	if _, err := AttachSessionPolicyRef(context.Background(), cli, p5Instance, p5PermSet, "a b/c"); err != nil {
		t.Fatal(err)
	}
	attaches := p5Calls(cli, "sso-admin attach-customer-managed-policy-reference-to-permission-set")
	if len(attaches) != 1 {
		t.Fatalf("attach calls = %d", len(attaches))
	}
	want := "Name=" + SessionPolicyName("a b/c") + ",Path=" + SessionPolicyPath
	if got := flagValue(attaches[0], "--customer-managed-policy-reference"); got != want {
		t.Errorf("reference = %q, want %q", got, want)
	}
}

func TestGrantsPermissionSetAttachError(t *testing.T) {
	base := p5World(nil)
	cli := &scriptedAWS{handle: func(args []string) (string, error) {
		if op(args) == "sso-admin attach-customer-managed-policy-reference-to-permission-set" {
			return "", errors.New("An error occurred (AccessDeniedException) when calling the AttachCustomerManagedPolicyReferenceToPermissionSet operation")
		}
		return base(args)
	}}
	attached, err := AttachSessionPolicyRef(context.Background(), cli, p5Instance, p5PermSet, "acme-dev")
	if err == nil || attached {
		t.Fatalf("attached=%v err=%v, want an error", attached, err)
	}
	if n := len(p5Calls(cli, "sso-admin provision-permission-set")); n != 0 {
		t.Errorf("provisioned after a failed attach (%d calls)", n)
	}
}

// permission-set-apply on an existing set must keep a customer managed
// reference it finds: it never detaches one and never sets a boundary.
func TestGrantsPermissionSetApplyKeepsRef(t *testing.T) {
	w := defaultWorld()
	withExisting(w)
	cli := &scriptedAWS{handle: func(args []string) (string, error) {
		switch op(args) {
		case "sso-admin list-customer-managed-policy-references-in-permission-set":
			return `{"CustomerManagedPolicyReferences":[{"Name":"aiman-session-acme","Path":"/aiman/"}]}`, nil
		}
		return w.handle(args)
	}}
	var log strings.Builder
	if _, err := Apply(context.Background(), cli, fastSpec(t), &log); err != nil {
		t.Fatalf("Apply: %v\nlog:\n%s", err, log.String())
	}
	for _, c := range cli.calls {
		o := op(c)
		if strings.HasPrefix(o, "sso-admin detach-") || strings.Contains(o, "permissions-boundary") || o == "sso-admin delete-permission-set" {
			t.Errorf("Apply made %q, which would drop the session policy reference: %v", o, c)
		}
	}
}
