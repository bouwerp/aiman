package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
)

const awsSigninUserUsage = "Usage: aiman aws signin-user-apply --profile ADMIN_PROFILE [--account ID] [--name aiman-signin]\n" +
	"         [--role TemporaryDelegatedRole] [--dry-run] [--json]\n"

// runSigninUserApply creates the dedicated IAM user console sign-in uses and
// lets it assume the delegated role. Progress goes to progress; out holds the
// console URL and the manual steps, or the result with --json. It creates no
// access key, password or MFA device.
func runSigninUserApply(args []string, out, progress io.Writer) error {
	fs := flag.NewFlagSet("aws signin-user-apply", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	profile := fs.String("profile", "", "admin profile in ~/.aws/config")
	account := fs.String("account", "", "AWS account id; default the admin profile's own")
	name := fs.String("name", awsdelegation.DefaultSigninUserName, "IAM user name")
	role := fs.String("role", awsdelegation.DefaultDelegatedRoleName, "delegated role the user may assume")
	dryRun := fs.Bool("dry-run", false, "read only: change nothing")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || strings.TrimSpace(*profile) == "" {
		fmt.Fprint(os.Stderr, awsSigninUserUsage)
		return errUsage
	}
	spec := awsdelegation.SigninUserSpec{
		Profile:  strings.TrimSpace(*profile),
		Account:  strings.TrimSpace(*account),
		Name:     strings.TrimSpace(*name),
		RoleName: strings.TrimSpace(*role),
		DryRun:   *dryRun,
	}
	if spec.DryRun {
		fmt.Fprintln(progress, "dry run: reading only, nothing is changed")
	}
	fmt.Fprintf(progress, "checking role and user in profile %s\n", spec.Profile)
	res, err := awsdelegation.ApplySigninUser(context.Background(), newAWSCLI(spec.Profile), spec)
	if err != nil {
		return err
	}
	fmt.Fprintf(progress, "user %s: created=%t, trust updated=%t\n", res.UserARN, res.CreatedUser, res.TrustUpdated)
	if *asJSON {
		return json.NewEncoder(out).Encode(res)
	}
	var b strings.Builder
	if spec.DryRun {
		b.WriteString("Dry run: nothing was changed.\n")
	}
	fmt.Fprintf(&b, "Console sign-in URL: %s\nUser: %s\nTwo steps remain, by hand:\n", res.ConsoleURL, res.UserARN)
	for i, s := range res.ManualSteps {
		fmt.Fprintf(&b, "  %d. %s\n", i+1, s)
	}
	_, err = io.WriteString(out, b.String())
	return err
}
