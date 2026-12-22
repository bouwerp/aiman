package ui

import (
	"context"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// PushDelegationCredentials mints the delegation's host credentials on the
// laptop and pushes them to the remote, as r on the AWS credentials page
// does. The remote profile is the delegation's profile, else "default".
func PushDelegationCredentials(ctx context.Context, mgr awsdelegation.RemoteRunner, remote config.Remote, d *config.AWSDelegation) (time.Time, string, error) {
	profile := "default"
	if d != nil {
		if p := strings.TrimSpace(d.Profile); p != "" {
			profile = p
		}
	}
	return pushFreshCredentials(ctx, mgr, freshDelegation(remote, d), profile)
}
