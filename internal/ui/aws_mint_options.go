package ui

import (
	"fmt"
	"strings"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// delegationMintOptions is how the laptop mints a delegation's host
// credentials. A managed session policy (session_policy_arn) wins over the
// inline or region policy. A restriction needs assume-role, so the role ARN is
// managedRoleARN when the managed role path set one, else built from the
// account and role name; with no restriction and no managed role the mint is
// get-session-token.
func delegationMintOptions(d *config.AWSDelegation, managedRoleARN string) (awsdelegation.CredentialOptions, error) {
	opts := awsdelegation.CredentialOptions{
		DurationSeconds: d.DurationSeconds,
		SessionName:     "aiman",
		RoleARN:         managedRoleARN,
	}
	if arn := strings.TrimSpace(d.SessionPolicyARN); arn != "" {
		opts.PolicyARNs = []string{arn}
	} else {
		opts.SessionPolicy = d.SessionPolicy
		if opts.SessionPolicy == "" && len(d.Regions) > 0 {
			opts.SessionPolicy = awsdelegation.BuildRegionPolicy(d.Regions)
		}
	}
	restricted := len(opts.PolicyARNs) > 0 || opts.SessionPolicy != ""
	if opts.RoleARN == "" && restricted && strings.TrimSpace(d.AccountID) != "" {
		arn, err := awsdelegation.RoleARNFromParts(d.AccountID, d.RoleName)
		if err != nil {
			return opts, fmt.Errorf("build role ARN: %w", err)
		}
		opts.RoleARN = arn
	}
	return opts, nil
}
