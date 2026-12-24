package config

// Acceptance test for docs/specs/aws-grants.md §1 Config (piece P1). Children
// must not edit this file.

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestGrantsSessionPolicyARNPushed(t *testing.T) {
	raw := `remotes:
  - name: box
    host: box.example
    aws_delegations:
      - profile: acme
        account_id: "123456789012"
        regions: [eu-west-1]
        sync_credentials: true
        session_policy_arn: arn:aws:iam::123456789012:policy/aiman/aiman-session-acme
`
	var cfg Config
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Remotes[0].AWSDelegations[0].SessionPolicyARN; got != "arn:aws:iam::123456789012:policy/aiman/aiman-session-acme" {
		t.Fatalf("laptop SessionPolicyARN = %q", got)
	}
	out, err := cfg.MarshalServeConfig("box.example")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "session_policy_arn: arn:aws:iam::123456789012:policy/aiman/aiman-session-acme") {
		t.Errorf("serve config lacks session_policy_arn:\n%s", out)
	}
	var sc ServeConfig
	if err := yaml.Unmarshal(out, &sc); err != nil {
		t.Fatal(err)
	}
	if len(sc.AWS.Delegations) != 1 || sc.AWS.Delegations[0].SessionPolicyARN == "" {
		t.Errorf("serve delegation = %+v", sc.AWS.Delegations)
	}
}
