package awsdelegation

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

const (
	sessionRefPollInterval = 2 * time.Second
	sessionRefPollTimeout  = 2 * time.Minute
)

// AttachSessionPolicyRef makes the permission set reference the profile's
// session policy as a customer managed policy. It lists the set's references
// first and attaches only when the reference is absent, then provisions the
// set to every provisioned account and waits for it. It reports whether it
// attached. It never touches a permissions boundary or another reference.
func AttachSessionPolicyRef(ctx context.Context, cli AWSCLI, instanceARN, permissionSetARN, profile string) (bool, error) {
	name := SessionPolicyName(profile)
	var listed struct {
		Refs []struct {
			Name string `json:"Name"`
			Path string `json:"Path"`
		} `json:"CustomerManagedPolicyReferences"`
	}
	if err := ssoRun(ctx, cli, &listed, "list-customer-managed-policy-references-in-permission-set",
		"--instance-arn", instanceARN, "--permission-set-arn", permissionSetARN); err != nil {
		return false, err
	}
	for _, r := range listed.Refs {
		if r.Name == name && r.Path == SessionPolicyPath {
			return false, nil
		}
	}
	if err := ssoRun(ctx, cli, nil, "attach-customer-managed-policy-reference-to-permission-set",
		"--instance-arn", instanceARN, "--permission-set-arn", permissionSetARN,
		"--customer-managed-policy-reference", "Name="+name+",Path="+SessionPolicyPath); err != nil {
		return false, err
	}
	var prov struct {
		Status requestStatus `json:"PermissionSetProvisioningStatus"`
	}
	if err := ssoRun(ctx, cli, &prov, "provision-permission-set",
		"--instance-arn", instanceARN, "--permission-set-arn", permissionSetARN,
		"--target-type", "ALL_PROVISIONED_ACCOUNTS"); err != nil {
		return false, err
	}
	st := prov.Status
	deadline := time.Now().Add(sessionRefPollTimeout)
	for {
		switch st.Status {
		case statusSucceeded:
			return true, nil
		case statusFailed:
			return false, fmt.Errorf("provisioning %s failed: %s", st.RequestID, st.FailureReason)
		}
		if st.RequestID == "" {
			return false, fmt.Errorf("provisioning response has status %q and no RequestId to poll", st.Status)
		}
		if !time.Now().Before(deadline) {
			return false, fmt.Errorf("provisioning %s still %s after %s; it may still complete", st.RequestID, st.Status, sessionRefPollTimeout)
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(sessionRefPollInterval):
		}
		var poll struct {
			Status requestStatus `json:"PermissionSetProvisioningStatus"`
		}
		if err := ssoRun(ctx, cli, &poll, "describe-permission-set-provisioning-status",
			"--instance-arn", instanceARN, "--provision-permission-set-request-id", st.RequestID); err != nil {
			return false, err
		}
		st = poll.Status
	}
}

func ssoRun(ctx context.Context, cli AWSCLI, v any, sub string, args ...string) error {
	full := append([]string{"sso-admin", sub}, args...)
	out, err := cli.Run(ctx, full...)
	if err != nil {
		return fmt.Errorf("aws sso-admin %s: %w", sub, err)
	}
	if v == nil || len(out) == 0 {
		return nil
	}
	if err := json.Unmarshal(out, v); err != nil {
		return fmt.Errorf("aws sso-admin %s: parse output: %w", sub, err)
	}
	return nil
}
