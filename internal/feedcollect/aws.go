package feedcollect

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/feedsources"
	"github.com/bouwerp/aiman/internal/redact"
)

const (
	// awsPollTimeout bounds one poll of an aws_* source, every call included.
	awsPollTimeout = 20 * time.Second
	// awsMaxPages bounds the pages one poll reads per scope item (a region's
	// listing, one stack's events).
	awsMaxPages = 5
	// awsErrBytes bounds the CLI error text kept in an error.
	awsErrBytes = 300
)

// awsBase is what every aws_* source shares: the subscription, its profile
// (the subscription's account), its regions and the CLI runner.
type awsBase struct {
	sub     feedsources.Subscription
	profile string
	regions []string
	run     AWSRunner
	now     func() time.Time
}

// newAWSBase checks that the subscription's profile is one of serve's
// aws.delegations and that every scope region is one of that delegation's
// regions. It never reads credentials: the CLI finds them by profile.
func newAWSBase(sub feedsources.Subscription, d Deps) (*awsBase, error) {
	profile := strings.TrimSpace(sub.Account)
	if profile == "" {
		return nil, fmt.Errorf("%s: no aws profile", sub.ID)
	}
	if d.Serve == nil {
		return nil, fmt.Errorf("%s: serve config not loaded", sub.ID)
	}
	var allowed []string
	found := false
	for _, del := range d.Serve.AWS.Delegations {
		if del.Profile == profile {
			found = true
			allowed = append(allowed, del.Regions...)
		}
	}
	if !found {
		return nil, fmt.Errorf("%s: profile %q is not in aws.delegations", sub.ID, profile)
	}
	if len(sub.Scope.Regions) == 0 {
		return nil, fmt.Errorf("%s: no regions", sub.ID)
	}
	for _, r := range sub.Scope.Regions {
		if !slices.Contains(allowed, r) {
			return nil, fmt.Errorf("%s: region %s is not in the %s delegation's regions %v", sub.ID, r, profile, allowed)
		}
	}
	run := d.AWS
	if run == nil {
		run = execAWS
	}
	now := d.Now
	if now == nil {
		now = time.Now
	}
	return &awsBase{sub: sub, profile: profile, regions: slices.Clone(sub.Scope.Regions), run: run, now: now}, nil
}

// execAWS is the default AWSRunner: the host's aws CLI, with no pager and
// stderr kept for the error.
func execAWS(ctx context.Context, profile, region string, args ...string) ([]byte, error) {
	argv := append([]string{"--profile", profile, "--region", region, "--output", "json"}, args...)
	cmd := exec.CommandContext(ctx, "aws", argv...)
	cmd.Env = append(os.Environ(), "AWS_PAGER=")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, errors.New(msg)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// call runs one read action in region and classifies its failure. action
// is the IAM action, "cloudformation:DescribeStacks".
func (b *awsBase) call(ctx context.Context, region, action string, args ...string) ([]byte, error) {
	out, err := b.run(ctx, b.profile, region, args...)
	if err != nil {
		return nil, awsError(err, action)
	}
	return out, nil
}

// test runs the first read action once and reports it as one check.
func (b *awsBase) test(ctx context.Context, action string, args ...string) ([]TestCheck, error) {
	ctx, cancel := context.WithTimeout(ctx, awsPollTimeout)
	defer cancel()
	_, err := b.call(ctx, b.regions[0], action, args...)
	check := TestCheck{Name: action, OK: err == nil}
	if err == nil {
		return []TestCheck{check}, nil
	}
	check.Error = oneLine(err.Error())
	var perm *awsPermissionError
	if errors.As(err, &perm) {
		check.Permission = perm.Action
		return []TestCheck{check}, nil
	}
	return []TestCheck{check}, err
}

// awsPermissionError is a denied action. Its text names the action only.
type awsPermissionError struct{ Action string }

func (e *awsPermissionError) Error() string { return "needs permission " + e.Action }
func (e *awsPermissionError) Unwrap() error { return ErrNeedsPermission }

var (
	awsDeniedRe  = regexp.MustCompile(`AccessDenied|UnauthorizedOperation|AccessDeniedException`)
	awsPerformRe = regexp.MustCompile(`perform: ([a-z0-9-]+:[A-Za-z0-9]+)`)
	awsAuthRe    = regexp.MustCompile(`ExpiredToken|InvalidClientTokenId|config profile \(.*\) could not be found|Unable to locate credentials|Token has expired|UnrecognizedClientException`)
)

// awsError maps a CLI failure: a denial wraps ErrNeedsPermission naming the
// action, an expired or unknown credential or a missing profile wraps
// ErrNeedsAuth, and anything else is the CLI's text, redacted and cut.
func awsError(err error, action string) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	msg := err.Error()
	switch {
	case awsDeniedRe.MatchString(msg):
		if m := awsPerformRe.FindStringSubmatch(msg); m != nil {
			action = m[1]
		}
		return &awsPermissionError{Action: action}
	case awsAuthRe.MatchString(msg):
		return fmt.Errorf("%w: %s: %s", ErrNeedsAuth, action, awsErrText(msg))
	}
	return fmt.Errorf("%s: %s", action, awsErrText(msg))
}

// awsErrText is the CLI's error text on one line, redacted and cut.
func awsErrText(msg string) string {
	line, _ := redact.Line(oneLine(msg), nil)
	return cut(line, awsErrBytes)
}

// awsStopped reports whether the poll's context ended, after which a poll
// returns what it read instead of failing.
func awsStopped(ctx context.Context) bool { return ctx.Err() != nil }

// awsParseTime reads a timestamp as the CLI prints it.
func awsParseTime(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.000000-07:00", "2006-01-02T15:04:05-07:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// awsConsole is the AWS console base URL of a region.
func awsConsole(region string) string {
	return "https://" + region + ".console.aws.amazon.com"
}
