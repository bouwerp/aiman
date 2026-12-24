package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/usecase"
)

// awsMintSpecRPC asks serve on the remote for aws.mint_spec. Tests replace it.
var awsMintSpecRPC = func(ctx context.Context, mgr awsdelegation.RemoteRunner, profile string) (json.RawMessage, error) {
	return usecase.ServeRPC(ctx, mgr, "aws.mint_spec", map[string]any{"profile": profile})
}

// laptopMintOptions is how every laptop push mints d: delegationMintOptions on
// d with the managed session policy withServePolicy decides.
func laptopMintOptions(ctx context.Context, mgr awsdelegation.RemoteRunner, d *config.AWSDelegation, managedRoleARN string) (awsdelegation.CredentialOptions, error) {
	md, err := withServePolicy(ctx, mgr, d)
	if err != nil {
		return awsdelegation.CredentialOptions{}, err
	}
	return delegationMintOptions(md, managedRoleARN)
}

// withServePolicy returns d with the policy ARN a laptop mint must name. The
// laptop's session_policy_arn wins. Without one, serve may have adopted the
// managed policy after a grants change, so the laptop asks aws.mint_spec and
// uses its policy_arns. It fails closed: when serve cannot be asked, the push
// is refused rather than minted without grants serve would apply. An old
// serve that does not know the method cannot adopt, so its answer means no
// ARN.
func withServePolicy(ctx context.Context, mgr awsdelegation.RemoteRunner, d *config.AWSDelegation) (*config.AWSDelegation, error) {
	if d == nil || strings.TrimSpace(d.SessionPolicyARN) != "" {
		return d, nil
	}
	profile := strings.TrimSpace(d.Profile)
	// Serve adopts only for a delegated profile with an account id.
	if profile == "" || strings.TrimSpace(d.AccountID) == "" {
		return d, nil
	}
	raw, err := awsMintSpecRPC(ctx, mgr, profile)
	if err != nil {
		if servePolicyAbsent(err) {
			return d, nil
		}
		return nil, fmt.Errorf("cannot ask serve whether %s has an adopted session policy (%w); start serve on the remote or set session_policy_arn on the delegation", profile, err)
	}
	var spec struct {
		PolicyARNs []string `json:"policy_arns"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, fmt.Errorf("aws.mint_spec answer for %s: %w", profile, err)
	}
	if len(spec.PolicyARNs) == 0 || strings.TrimSpace(spec.PolicyARNs[0]) == "" {
		return d, nil
	}
	dc := *d
	dc.SessionPolicyARN = strings.TrimSpace(spec.PolicyARNs[0])
	return &dc, nil
}

// servePolicyAbsent reports an answer that settles "serve has no adopted
// ARN": the method is unknown (old serve), or serve refused because the
// profile is not delegated there, has no account id, or serve has no AWS
// delegations. Anything else (transport, serve down) leaves it unknown.
func servePolicyAbsent(err error) bool {
	if errors.Is(err, usecase.ErrRPCUnsupported) {
		return true
	}
	var re *usecase.RPCError
	if !errors.As(err, &re) {
		return false
	}
	switch re.Code {
	case "invalid_params", "aws_no_console", "unavailable":
		return true
	}
	return false
}
