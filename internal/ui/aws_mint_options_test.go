package ui

import (
	"slices"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
)

func TestDelegationMintOptionsPolicyARN(t *testing.T) {
	const arn = "arn:aws:iam::123456789012:policy/aiman/aiman-session-lab"
	cases := []struct {
		name       string
		d          config.AWSDelegation
		managed    string
		wantRole   string
		wantPolicy string
		wantARNs   []string
	}{
		{"arn wins over regions", config.AWSDelegation{AccountID: "123456789012", Regions: []string{"us-east-2"}, SessionPolicyARN: arn},
			"", "arn:aws:iam::123456789012:role/" + awsdelegation.DefaultDelegatedRoleName, "", []string{arn}},
		{"arn with managed role", config.AWSDelegation{AccountID: "123456789012", SessionPolicyARN: arn},
			"arn:aws:iam::123456789012:role/managed", "arn:aws:iam::123456789012:role/managed", "", []string{arn}},
		{"regions only", config.AWSDelegation{AccountID: "123456789012", Regions: []string{"us-east-2"}},
			"", "arn:aws:iam::123456789012:role/" + awsdelegation.DefaultDelegatedRoleName, awsdelegation.BuildRegionPolicy([]string{"us-east-2"}), nil},
		{"no restriction", config.AWSDelegation{AccountID: "123456789012"}, "", "", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := delegationMintOptions(&tc.d, tc.managed)
			if err != nil {
				t.Fatal(err)
			}
			if got.RoleARN != tc.wantRole || got.SessionPolicy != tc.wantPolicy || !slices.Equal(got.PolicyARNs, tc.wantARNs) {
				t.Errorf("got %+v", got)
			}
		})
	}
}
