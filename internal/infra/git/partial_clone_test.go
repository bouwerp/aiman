package git

import (
	"context"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// cloneCmd runs EnsureHealthyRepo for a repository that is not on the host,
// with gh answering sizeKiB (empty: gh fails), and returns the clone command.
func cloneCmd(t *testing.T, over, sizeKiB string) string {
	t.Helper()
	remote := &commandRecorderRemote{mockRemote: mockRemote{
		root:    "/home/dev",
		dirs:    map[string]bool{},
		outputs: map[string]string{},
		errors:  map[string]error{},
	}}
	probe := `gh api 'repos/owner/big' -q .size 2>/dev/null`
	if sizeKiB == "" {
		remote.errors[probe] = context.DeadlineExceeded
	} else {
		remote.outputs[probe] = sizeKiB
	}
	mgr := NewManager(&config.GitConfig{PartialCloneOver: over})
	_ = mgr.EnsureHealthyRepo(context.Background(), remote, domain.Repo{Name: "big", URL: "git@github.com:owner/big.git"})
	for _, c := range remote.commandsRun {
		if strings.Contains(c, " clone ") {
			return c
		}
	}
	t.Fatalf("no clone command in %q", remote.commandsRun)
	return ""
}

func TestCloneIsPartialOverTheLimit(t *testing.T) {
	cases := []struct {
		name, over, size string
		partial          bool
	}{
		{"default limit, 1.1 GB repo", "", "1125359", true},
		{"default limit, 50 MB repo", "", "51200", false},
		{"limit raised to 2G", "2G", "1125359", false},
		{"limit lowered to 10M", "10M", "51200", true},
		{"off", "off", "1125359", false},
		{"size unknown", "", "", false},
		{"bad value keeps the default", "lots", "1125359", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Contains(cloneCmd(t, tc.over, tc.size), "--filter=blob:none")
			if got != tc.partial {
				t.Fatalf("partial clone %v, want %v", got, tc.partial)
			}
		})
	}
}

func TestGithubSlug(t *testing.T) {
	for url, want := range map[string]string{
		"git@github.com:bouwerp/MatterForge.git": "bouwerp/MatterForge",
		"https://github.com/o/r":                 "o/r",
		"https://github.com/o/r.git":             "o/r",
		"ssh://git@github.com/o/r.git":           "o/r",
		"git@gitlab.com:o/r.git":                 "",
		"/srv/git/r":                             "",
		"https://github.com/o/r/extra":           "",
	} {
		if got := githubSlug(url); got != want {
			t.Errorf("githubSlug(%q) = %q, want %q", url, got, want)
		}
	}
}
