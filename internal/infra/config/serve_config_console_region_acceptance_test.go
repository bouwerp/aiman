package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Acceptance test for P1a of docs/specs/aws-console-login.md: a delegation's
// console_region (the region aws login --remote signs in to) reaches serve.
func TestMarshalServeConfigCarriesConsoleRegion(t *testing.T) {
	cfg := &Config{Remotes: []Remote{{
		Name: "dev", Host: "h1", User: "u",
		AWSDelegations: []*AWSDelegation{
			{Profile: "dev", AccountID: "420259807815", SyncCredentials: true, Regions: []string{"us-east-2"}, ConsoleRegion: "us-east-2"},
			{Profile: "lab", AccountID: "120345345908", SyncCredentials: true},
		},
	}}}
	body, err := cfg.MarshalServeConfig("h1")
	if err != nil {
		t.Fatalf("MarshalServeConfig: %v", err)
	}
	if !strings.Contains(string(body), "console_region: us-east-2") {
		t.Fatalf("serve config lacks console_region:\n%s", body)
	}
	var got ServeConfig
	if err := yaml.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.AWS.Delegations) != 2 {
		t.Fatalf("delegations = %+v", got.AWS.Delegations)
	}
	if got.AWS.Delegations[0].ConsoleRegion != "us-east-2" {
		t.Errorf("dev ConsoleRegion = %q, want us-east-2", got.AWS.Delegations[0].ConsoleRegion)
	}
	if got.AWS.Delegations[1].ConsoleRegion != "" {
		t.Errorf("lab ConsoleRegion = %q, want empty", got.AWS.Delegations[1].ConsoleRegion)
	}
	if strings.Count(string(body), "console_region") != 1 {
		t.Errorf("an unset console_region must be omitted:\n%s", body)
	}

	// The laptop config reads and writes the same key.
	var d AWSDelegation
	if err := yaml.Unmarshal([]byte("profile: dev\nconsole_region: eu-west-1\n"), &d); err != nil {
		t.Fatal(err)
	}
	if d.ConsoleRegion != "eu-west-1" {
		t.Fatalf("AWSDelegation.ConsoleRegion = %q, want eu-west-1 from yaml console_region", d.ConsoleRegion)
	}
}
