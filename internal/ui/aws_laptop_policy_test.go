package ui

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/usecase"
)

const laptopAdoptedARN = "arn:aws:iam::420259807815:policy/aiman/aiman-session-dev"

// fakeMintSpecRPC replaces awsMintSpecRPC for one test and counts calls.
func fakeMintSpecRPC(t *testing.T, raw string, err error) *int {
	t.Helper()
	calls := 0
	old := awsMintSpecRPC
	awsMintSpecRPC = func(_ context.Context, _ awsdelegation.RemoteRunner, profile string) (json.RawMessage, error) {
		calls++
		if profile != "dev" {
			t.Errorf("aws.mint_spec profile = %q, want dev", profile)
		}
		if err != nil {
			return nil, err
		}
		return json.RawMessage(raw), nil
	}
	t.Cleanup(func() { awsMintSpecRPC = old })
	return &calls
}

func laptopDelegation() *config.AWSDelegation {
	return &config.AWSDelegation{
		Profile: "dev", SourceProfile: "lab", AccountID: "420259807815", RoleName: "TemporaryDelegatedRole",
		Regions: []string{"us-east-2"}, SyncCredentials: true,
	}
}

func laptopOpts(t *testing.T, d *config.AWSDelegation) awsdelegation.CredentialOptions {
	t.Helper()
	opts, err := laptopMintOptions(context.Background(), nil, d, "")
	if err != nil {
		t.Fatalf("laptopMintOptions: %v", err)
	}
	return opts
}

func TestLaptopPushAdoptedUsesServePolicyARNs(t *testing.T) {
	fakeMintSpecRPC(t, `{"type":"aws_mint_spec","policy":"","policy_arns":["`+laptopAdoptedARN+`"]}`, nil)
	opts := laptopOpts(t, laptopDelegation())
	if !slices.Equal(opts.PolicyARNs, []string{laptopAdoptedARN}) {
		t.Errorf("PolicyARNs = %v, want [%s]", opts.PolicyARNs, laptopAdoptedARN)
	}
	if opts.SessionPolicy != "" {
		t.Errorf("SessionPolicy = %q, want none with a managed policy", opts.SessionPolicy)
	}
	if !strings.HasSuffix(opts.RoleARN, ":role/TemporaryDelegatedRole") {
		t.Errorf("RoleARN = %q, want the delegated role", opts.RoleARN)
	}
}

func TestLaptopPushAdoptedConfigARNSkipsServe(t *testing.T) {
	calls := fakeMintSpecRPC(t, "", errors.New("must not be called"))
	d := laptopDelegation()
	d.SessionPolicyARN = "arn:aws:iam::420259807815:policy/aiman/hand-made"
	opts := laptopOpts(t, d)
	if *calls != 0 {
		t.Errorf("aws.mint_spec called %d times with a laptop ARN", *calls)
	}
	if !slices.Equal(opts.PolicyARNs, []string{d.SessionPolicyARN}) {
		t.Errorf("PolicyARNs = %v, want the laptop ARN", opts.PolicyARNs)
	}
}

func TestLaptopPushAdoptedNoARNKeepsInline(t *testing.T) {
	fakeMintSpecRPC(t, `{"type":"aws_mint_spec","policy":"{}"}`, nil)
	opts := laptopOpts(t, laptopDelegation())
	if len(opts.PolicyARNs) != 0 {
		t.Errorf("PolicyARNs = %v, want none", opts.PolicyARNs)
	}
	if want := awsdelegation.BuildRegionPolicy([]string{"us-east-2"}); opts.SessionPolicy != want {
		t.Errorf("SessionPolicy = %q, want the region policy", opts.SessionPolicy)
	}
}

// A delegation with no account id cannot have an adopted policy on serve, so
// the laptop does not ask.
func TestLaptopPushAdoptedNoAccountSkipsServe(t *testing.T) {
	calls := fakeMintSpecRPC(t, "", errors.New("ssh: connect refused"))
	d := laptopDelegation()
	d.AccountID = ""
	if _, err := laptopMintOptions(context.Background(), nil, d, ""); err != nil {
		t.Fatalf("laptopMintOptions: %v", err)
	}
	if *calls != 0 {
		t.Errorf("aws.mint_spec called %d times with no account id", *calls)
	}
}

func TestLaptopPushFailsClosedOnTransportError(t *testing.T) {
	for _, err := range []error{errors.New("ssh: connect refused"), usecase.ErrServeNotRunning} {
		fakeMintSpecRPC(t, "", err)
		_, got := laptopMintOptions(context.Background(), nil, laptopDelegation(), "")
		if got == nil {
			t.Errorf("%v: want a refusal, got none", err)
			continue
		}
		if !strings.Contains(got.Error(), "session_policy_arn") {
			t.Errorf("refusal %q does not name session_policy_arn", got)
		}
	}
}

// pushFreshCredentials refuses before it mints or pushes anything.
func TestLaptopPushFailsClosedBeforeMint(t *testing.T) {
	fakeMintSpecRPC(t, "", errors.New("ssh: connect refused"))
	d := laptopDelegation()
	d.SourceProfile = "aiman-test-profile-that-does-not-exist"
	_, _, err := pushFreshCredentials(context.Background(), nil, d, "dev")
	if err == nil || !strings.Contains(err.Error(), "session_policy_arn") {
		t.Fatalf("err = %v, want the serve policy refusal", err)
	}
}

func TestLaptopPushFailsClosedUnknownMethodFallsBack(t *testing.T) {
	fakeMintSpecRPC(t, "", usecase.ErrRPCUnsupported)
	opts := laptopOpts(t, laptopDelegation())
	if len(opts.PolicyARNs) != 0 {
		t.Errorf("PolicyARNs = %v, want none from an old serve", opts.PolicyARNs)
	}
	if opts.SessionPolicy == "" {
		t.Error("SessionPolicy is empty, want the inline region policy")
	}
}

// Serve answering a refusal (profile not delegated there, no account id)
// means serve has no adopted policy to give.
func TestLaptopPushFailsClosedServeRefusalFallsBack(t *testing.T) {
	fakeMintSpecRPC(t, "", &usecase.RPCError{Code: "invalid_params", Message: "profile is not delegated on this host"})
	opts := laptopOpts(t, laptopDelegation())
	if len(opts.PolicyARNs) != 0 || opts.SessionPolicy == "" {
		t.Errorf("PolicyARNs %v, SessionPolicy empty %v; want the inline policy", opts.PolicyARNs, opts.SessionPolicy == "")
	}
}
