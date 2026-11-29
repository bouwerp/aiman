package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
)

type roRunner struct{ calls []string }

func (r *roRunner) Run(_ context.Context, args ...string) ([]byte, error) {
	r.calls = append(r.calls, strings.Join(args, " "))
	switch {
	case args[0] == "sts":
		return []byte(`{"Account":"111122223333"}`), nil
	case args[1] == "get-role":
		return []byte(`{"Role":{"Arn":"arn:aws:iam::111122223333:role/TemporaryDelegatedRole","AssumeRolePolicyDocument":{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":"arn:aws:iam::1:root"},"Action":"sts:AssumeRole"}]}}}`), nil
	}
	return nil, errNoUser
}

var errNoUser = errString("An error occurred (NoSuchEntity) when calling the GetUser operation")

type errString string

func (e errString) Error() string { return string(e) }

func TestSigninUserApplyDryRun(t *testing.T) {
	r := &roRunner{}
	old := newAWSCLI
	newAWSCLI = func(string) awsdelegation.AWSCLI { return r }
	defer func() { newAWSCLI = old }()

	var out, prog bytes.Buffer
	if err := runSigninUserApply([]string{"--profile", "admin", "--dry-run"}, &out, &prog); err != nil {
		t.Fatal(err)
	}
	for _, c := range r.calls {
		if strings.Contains(c, "create-") || strings.Contains(c, "attach-") || strings.Contains(c, "put-") || strings.Contains(c, "update-") {
			t.Errorf("dry run mutated: %s", c)
		}
	}
	for _, want := range []string{"https://111122223333.signin.aws.amazon.com/console", "password", "MFA", "aiman-signin"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "checking role") {
		t.Errorf("progress leaked to stdout")
	}
}

func TestSigninUserApplyNeedsProfile(t *testing.T) {
	if err := runSigninUserApply(nil, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
		t.Fatal("want usage error")
	}
}
