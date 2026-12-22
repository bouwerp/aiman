package awsconsole

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
)

// ---- AWS CLI helpers (the defaults for Options.Identity and AssumeRole) ----

// CLI runs sts calls with the aws binary under a login profile, in the same
// clean environment as the sign-in.
type CLI struct {
	Home    string
	AWSPath func() string
}

func (c CLI) run(ctx context.Context, args ...string) ([]byte, error) {
	path := "aws"
	if c.AWSPath != nil {
		path = c.AWSPath()
	}
	ctx, cancel := context.WithTimeout(ctx, identityWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, append(args, "--output", "json", "--no-cli-pager")...) //nolint:gosec // G204: serve's aws binary with serve-built arguments
	cmd.Env = childEnv(c.Home)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		return nil, fmt.Errorf("aws %s: %s", args[0]+" "+args[1], line)
	}
	return out, nil
}

// Identity is sts get-caller-identity for a login profile.
func (c CLI) Identity(ctx context.Context, loginProfile string) (string, string, error) {
	out, err := c.run(ctx, "sts", "get-caller-identity", "--profile", loginProfile)
	if err != nil {
		return "", "", err
	}
	var v struct{ Account, Arn string }
	if err := json.Unmarshal(out, &v); err != nil {
		return "", "", errors.New("aws sts get-caller-identity: unreadable answer")
	}
	return v.Account, v.Arn, nil
}

// AssumeRole is sts assume-role for a login profile.
func (c CLI) AssumeRole(ctx context.Context, loginProfile string, in AssumeRoleInput) (*awsdelegation.SessionCredentials, error) {
	args := []string{"sts", "assume-role", "--profile", loginProfile,
		"--role-arn", in.RoleARN, "--role-session-name", in.SessionName}
	if len(in.PolicyARNs) > 0 {
		args = append(args, "--policy-arns")
		for _, a := range in.PolicyARNs {
			args = append(args, "arn="+a)
		}
	} else {
		args = append(args, "--policy", in.Policy)
	}
	args = append(args, "--duration-seconds", fmt.Sprint(in.DurationSeconds))
	out, err := c.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	var v struct {
		Credentials awsdelegation.SessionCredentials
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, errors.New("aws sts assume-role: unreadable answer")
	}
	return &v.Credentials, nil
}

// ---- login profile region ----

func configPath(home string) string {
	if p := os.Getenv("AWS_CONFIG_FILE"); p != "" {
		return p
	}
	return filepath.Join(home, ".aws", "config")
}

var regionLineRe = regexp.MustCompile(`^\s*region\s*=`)

// ensureProfileRegion sets region in [profile name] of the AWS config file, so
// the CLI never prompts for one. Other sections and lines stay as they are.
func ensureProfileRegion(path, profile, region string) error {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	mode := fs.FileMode(0o600)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	lines := strings.Split(string(data), "\n")
	header := "[profile " + profile + "]"
	start := -1
	for i, ln := range lines {
		if strings.TrimSpace(ln) == header {
			start = i
			break
		}
	}
	want := "region = " + region
	switch {
	case start < 0:
		for len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, header, want, "")
	default:
		end := len(lines)
		for i := start + 1; i < len(lines); i++ {
			if strings.HasPrefix(strings.TrimSpace(lines[i]), "[") {
				end = i
				break
			}
		}
		replaced := false
		for i := start + 1; i < end; i++ {
			if regionLineRe.MatchString(lines[i]) {
				lines[i] = want
				replaced = true
				break
			}
		}
		if !replaced {
			lines = append(lines[:start+1], append([]string{want}, lines[start+1:]...)...)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(strings.Join(lines, "\n")); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ---- persistence and resume ----

type savedSession struct {
	Profile   string    `json:"profile"`
	EndsAt    time.Time `json:"ends_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (m *Manager) statePath() string {
	return filepath.Join(m.opts.Home, ".aiman", "aws-console-sessions.json")
}

// persistLocked records the live sessions (profile and times only; no
// credential) so a serve restart can resume them. Call with m.mu held.
func (m *Manager) persistLocked() {
	if m.opts.Home == "" {
		return
	}
	var out []savedSession
	for p, s := range m.sessions {
		out = append(out, savedSession{Profile: p, EndsAt: s.endsAt, ExpiresAt: s.expires})
	}
	b, err := json.Marshal(out)
	if err != nil {
		return
	}
	path := m.statePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// Resume restarts the refresher of each session a previous serve left, when its
// login cache is still live for the same IAM user and the host profile still
// holds what that serve minted. Anything else is dropped.
func (m *Manager) Resume(ctx context.Context, delegations []Delegation) {
	data, err := os.ReadFile(m.statePath())
	if err != nil {
		return
	}
	var saved []savedSession
	if json.Unmarshal(data, &saved) != nil {
		return
	}
	for _, sv := range saved {
		var d *Delegation
		for i := range delegations {
			if delegations[i].Profile == sv.Profile {
				d = &delegations[i]
			}
		}
		if d == nil || d.AccountID == "" || !sv.EndsAt.After(m.opts.Now().Add(time.Duration(minMintSeconds)*time.Second)) {
			continue
		}
		if m.opts.Replaced != nil && m.opts.Replaced(sv.Profile, sv.ExpiresAt) {
			continue
		}
		lp := LoginProfile(sv.Profile)
		ictx, cancel := context.WithTimeout(ctx, identityWait)
		account, arn, err := m.opts.Identity(ictx, lp)
		cancel()
		if err != nil || !identityOK(*d, account, arn) {
			m.logoutQuietly(lp)
			continue
		}
		s := &session{d: *d, loginProfile: lp, endsAt: sv.EndsAt, expires: sv.ExpiresAt, stop: make(chan struct{})}
		m.mu.Lock()
		if m.closed || m.sessions[sv.Profile] != nil {
			m.mu.Unlock()
			continue
		}
		m.sessions[sv.Profile] = s
		m.wg.Add(1)
		m.mu.Unlock()
		go m.refresh(s)
	}
	m.mu.Lock()
	m.persistLocked()
	m.mu.Unlock()
}
