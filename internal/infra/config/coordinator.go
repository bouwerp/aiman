package config

import "time"

// CoordinatorConfig configures how a coordinator's children deliver work.
type CoordinatorConfig struct {
	// ChildPRs makes children open a PR into the coordinator's branch. Unset
	// or false lands them with aiman land, which costs no CI run.
	ChildPRs bool `yaml:"child_prs,omitempty"`
	// KeepLandedChildren leaves a child running after its work landed and
	// its item is done. Unset or false terminates it, so it leaves the list.
	KeepLandedChildren bool `yaml:"keep_landed_children,omitempty"`
	// ChildCare tunes the pass that sorts children into verdicts each minute.
	ChildCare ChildCareConfig `yaml:"child_care,omitempty"`
}

// ChildCareConfig is coordinator.child_care. Durations are Go durations; an
// unset or unreadable one keeps its default.
type ChildCareConfig struct {
	// Auto lets the pass end children on a certain signal. Nil is on.
	Auto          *bool  `yaml:"auto,omitempty"`
	BlockedAfter  string `yaml:"blocked_after,omitempty"`
	StalledAfter  string `yaml:"stalled_after,omitempty"`
	SilentAfter   string `yaml:"silent_after,omitempty"`
	FinishedAfter string `yaml:"finished_after,omitempty"`
}

// ChildCareValues is ChildCareConfig with its defaults applied.
type ChildCareValues struct {
	Auto                                                   bool
	BlockedAfter, StalledAfter, SilentAfter, FinishedAfter time.Duration
}

// Child-care defaults, matching coordinator.DefaultCareConfig.
const (
	DefaultChildBlockedAfter  = 5 * time.Minute
	DefaultChildStalledAfter  = 15 * time.Minute
	DefaultChildSilentAfter   = 45 * time.Minute
	DefaultChildFinishedAfter = 10 * time.Minute
)

// Resolve applies the defaults.
func (c ChildCareConfig) Resolve() ChildCareValues {
	return ChildCareValues{
		Auto:          c.Auto == nil || *c.Auto,
		BlockedAfter:  careDuration(c.BlockedAfter, DefaultChildBlockedAfter),
		StalledAfter:  careDuration(c.StalledAfter, DefaultChildStalledAfter),
		SilentAfter:   careDuration(c.SilentAfter, DefaultChildSilentAfter),
		FinishedAfter: careDuration(c.FinishedAfter, DefaultChildFinishedAfter),
	}
}

func careDuration(v string, def time.Duration) time.Duration {
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return def
	}
	return d
}

// CoordinatorChildPRs reports whether children land through a PR. A nil
// config is false.
func (c *Config) CoordinatorChildPRs() bool {
	return c != nil && c.Coordinator.ChildPRs
}
