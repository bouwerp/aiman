package gateway

import (
	"slices"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

// Acceptance test for P1 of docs/specs/aws-phone-mint.md: the phone reads the
// mint spec with a plain device token, writing credentials needs
// allow_destructive, and aws_expiring reaches the phone.
func TestAllowlistAWSPhoneMint(t *testing.T) {
	if !deviceMayCall("aws.mint_spec", false) {
		t.Error("aws.mint_spec must be a device read method")
	}
	if !slices.Contains(deviceDestructiveMethods, "aws.credentials_put") {
		t.Error("aws.credentials_put must be in deviceDestructiveMethods")
	}
	if deviceMayCall("aws.credentials_put", false) {
		t.Error("aws.credentials_put must need allow_destructive")
	}
	if !deviceMayCall("aws.credentials_put", true) {
		t.Error("aws.credentials_put must be callable with allow_destructive")
	}
}

func TestPushKindsHoldAWSExpiring(t *testing.T) {
	kind := domain.NotifyKind("aws_expiring")
	if !pushKinds[kind] {
		t.Fatal("pushKinds misses aws_expiring")
	}
	if n := phoneSinkSent(t, kind); n != 1 {
		t.Fatalf("aws_expiring pushed %d messages, want 1", n)
	}
}
