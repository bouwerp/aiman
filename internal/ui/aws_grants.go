package ui

// The grants page (docs/specs/aws-grants.md §5, piece P7): g on an AWS
// credentials row lists the grants in that delegation's session policy, adds
// and removes them with a diff and a confirm, writes the policy with the
// operator's own AWS credentials, records the change on serve and re-issues
// the host's credentials by owner.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/ssh"
	"github.com/bouwerp/aiman/internal/usecase"
)

const (
	// awsGrantsReadTimeout bounds the spec call and the policy read.
	awsGrantsReadTimeout = 60 * time.Second
	// awsGrantsWriteTimeout bounds the policy write and aws.grants_changed.
	awsGrantsWriteTimeout = 90 * time.Second
	// awsGrantsReissueTimeout bounds a re-issue (owner lookup, mint, push).
	awsGrantsReissueTimeout = 2 * time.Minute
)

// awsGrantsRPC calls one aws.* method on the row's remote agent API
// (aws.session_policy_spec, aws.status, aws.grants_changed,
// aws.console_refresh). Tests replace it.
var awsGrantsRPC = func(ctx context.Context, r config.Remote, method string, params any) (json.RawMessage, error) {
	return usecase.ServeRPC(ctx, dialRemoteSSH(r), method, params)
}

// awsGrantsCLI builds the AWS CLI the page reads and writes the session policy
// with. profile is the delegation's source_profile, or "" when the operator
// typed an access key; env then holds AWS_ACCESS_KEY_ID and
// AWS_SECRET_ACCESS_KEY and goes only into the aws child's environment, never
// argv. Tests replace it.
var awsGrantsCLI = func(profile string, env []string) awsdelegation.AWSCLI {
	return grantsExecCLI{profile: profile, env: env}
}

// awsGrantsReissueLaptop re-issues a laptop-owned profile after a write: mint
// with policyARNs (no inline policy), then push. A mint error (the root
// fallback refuses) stops before the push. Tests replace it.
var awsGrantsReissueLaptop = func(ctx context.Context, r config.Remote, d *config.AWSDelegation, remoteProfile string, policyARNs []string) (time.Time, error) {
	fd := freshDelegation(r, d)
	if fd == nil {
		return time.Time{}, errors.New("no AWS delegation config")
	}
	dc := *fd
	dc.SessionPolicyARN = ""
	if len(policyARNs) > 0 {
		dc.SessionPolicyARN = policyARNs[0]
	}
	mgr := ssh.NewManager(ssh.Config{Host: r.Host, User: r.User, Root: r.Root})
	exp, _, err := pushFreshCredentials(ctx, mgr, &dc, remoteProfile)
	return exp, err
}

// grantsExecCLI runs the local aws binary. A typed key goes into the child's
// environment only; the profile, when set, is the only credential flag.
type grantsExecCLI struct {
	profile string
	env     []string
}

func (c grantsExecCLI) Run(ctx context.Context, args ...string) ([]byte, error) {
	full := []string{"--output", "json"}
	if c.profile != "" {
		full = append(full, "--profile", c.profile)
	}
	full = append(full, args...)
	cmd := exec.CommandContext(ctx, "aws", full...) // #nosec G204 -- fixed binary, arguments built by SessionPolicyStore
	if len(c.env) > 0 {
		// A typed key replaces every other credential source the CLI reads.
		var base []string
		for _, kv := range os.Environ() {
			switch strings.SplitN(kv, "=", 2)[0] {
			case "AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_SECURITY_TOKEN":
				continue
			}
			base = append(base, kv)
		}
		base = append(base, c.env...)
		cmd.Env = base
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := firstNonEmptyLine(stderr.String())
		if msg == "" {
			msg = firstNonEmptyLine(stdout.String())
		}
		if msg == "" {
			msg = err.Error()
		}
		sub := strings.Join(args[:min(2, len(args))], " ")
		return nil, fmt.Errorf("aws %s: %s", sub, msg)
	}
	return stdout.Bytes(), nil
}

func firstNonEmptyLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

// grantsSpec is aws.session_policy_spec's answer.
type grantsSpec struct {
	Profile        string            `json:"profile"`
	PolicyName     string            `json:"policy_name"`
	PolicyARN      string            `json:"policy_arn"`
	LockStatements []json.RawMessage `json:"lock_statements"`
	MaxBytes       int               `json:"max_bytes"`
}

type grantsStage int

const (
	grantsStageKeyID grantsStage = iota
	grantsStageSecret
	grantsStageLoading
	grantsStageList
	grantsStageAdd
	grantsStageConfirm
	grantsStageWriting
)

// AWSGrantsModel is the grants page. AWSCredentialsModel holds it while it is
// open: keys go to it, and AWSCredentialsModel.viewString renders it in place
// of the table.
type AWSGrantsModel struct {
	open bool
	// seq numbers each opening, so an answer for an earlier one is dropped.
	seq    int
	key    string // credentials row key
	remote config.Remote
	del    *config.AWSDelegation
	// profile is the delegation's profile; remoteProfile the host section.
	profile, remoteProfile string
	userAtHost             string

	// srcProfile is the delegation's source_profile; when empty, keyID and
	// secret are the typed access key, kept in memory while the page is open.
	srcProfile    string
	keyID, secret string

	stage   grantsStage
	spec    grantsSpec
	grants  []awsdelegation.Grant
	version string
	exists  bool
	cursor  int

	keyInput, secretInput textinput.Model
	actionInput, resInput textinput.Model
	resFocus              bool
	pending               []awsdelegation.Grant // the grants after the change
	diff                  string
	message               string
	busy                  bool // a write or re-issue is running
}

// --- messages ---

type awsGrantsLoadedMsg struct {
	seq     int
	spec    grantsSpec
	grants  []awsdelegation.Grant
	version string
	exists  bool
	err     error
}

type awsGrantsWrittenMsg struct {
	seq      int
	grants   []awsdelegation.Grant
	version  string
	created  bool
	recorded error // aws.grants_changed failed after the write
	err      error
}

type awsGrantsReissuedMsg struct {
	seq  int
	note string
	err  error
}

func newGrantsInput(placeholder string, secret bool) textinput.Model {
	ti := textinput.New()
	ti.Placeholder = placeholder
	ti.CharLimit = 2048
	ti.SetWidth(60)
	if secret {
		ti.EchoMode = textinput.EchoPassword
		ti.EchoCharacter = '•'
	}
	return ti
}

// GrantsOpen reports whether the grants page is shown, so the dashboard hands
// esc to it instead of leaving the credentials page.
func (m AWSCredentialsModel) GrantsOpen() bool { return m.grants.open }

// openGrants handles g on the selected row.
func (m AWSCredentialsModel) openGrants() (tea.Model, tea.Cmd) {
	if m.cursor >= len(m.entries) {
		return m, nil
	}
	e := m.entries[m.cursor]
	if e.del == nil {
		m.message = fmt.Sprintf("No grants for [%s]: no local delegation config for this profile.", e.remoteProfile)
		return m, nil
	}
	var missing []string
	if strings.TrimSpace(e.del.AccountID) == "" {
		missing = append(missing, "account_id")
	}
	if len(e.del.Regions) == 0 {
		missing = append(missing, "regions")
	}
	if len(missing) > 0 {
		m.message = fmt.Sprintf("Grants need the delegation's %s for [%s] on %s; add it in the config.",
			strings.Join(missing, " and "), e.remoteProfile, e.userAtHost)
		return m, nil
	}
	g := AWSGrantsModel{
		open:          true,
		seq:           m.grants.seq + 1,
		key:           e.key,
		remote:        e.remote,
		del:           e.del,
		profile:       delegationProfileName(e.del),
		remoteProfile: e.remoteProfile,
		userAtHost:    e.userAtHost,
		srcProfile:    strings.TrimSpace(e.del.SourceProfile),
		actionInput:   newGrantsInput("s3:GetObject, s3:ListBucket", false),
		resInput:      newGrantsInput("arn:aws:s3:::bucket/*", false),
	}
	m.grants = g
	if g.srcProfile == "" {
		m.grants.stage = grantsStageKeyID
		m.grants.keyInput = newGrantsInput("AKIA…", true)
		m.grants.secretInput = newGrantsInput("", true)
		m.grants.keyInput.Focus()
		return m, textinput.Blink
	}
	m.grants.stage = grantsStageLoading
	return m, m.grants.loadCmd()
}

// closeGrants leaves the page and forgets a typed key.
func (m AWSCredentialsModel) closeGrants() AWSCredentialsModel {
	g := &m.grants
	g.open = false
	g.keyID, g.secret = "", ""
	g.keyInput.SetValue("")
	g.secretInput.SetValue("")
	g.pending, g.diff = nil, ""
	if !g.busy {
		g.message = ""
	}
	return m
}

func (g AWSGrantsModel) cli() awsdelegation.AWSCLI {
	if g.srcProfile != "" {
		return awsGrantsCLI(g.srcProfile, nil)
	}
	return awsGrantsCLI("", []string{"AWS_ACCESS_KEY_ID=" + g.keyID, "AWS_SECRET_ACCESS_KEY=" + g.secret})
}

func (g AWSGrantsModel) store() awsdelegation.SessionPolicyStore {
	return awsdelegation.SessionPolicyStore{CLI: g.cli(), AccountID: strings.TrimSpace(g.del.AccountID)}
}

func (g AWSGrantsModel) loadCmd() tea.Cmd {
	seq, remote, profile := g.seq, g.remote, g.profile
	store := g.store()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), awsGrantsReadTimeout)
		defer cancel()
		raw, err := awsGrantsRPC(ctx, remote, "aws.session_policy_spec", map[string]any{"profile": profile})
		if err != nil {
			return awsGrantsLoadedMsg{seq: seq, err: fmt.Errorf("aws.session_policy_spec: %w", err)}
		}
		var spec grantsSpec
		if err := json.Unmarshal(raw, &spec); err != nil {
			return awsGrantsLoadedMsg{seq: seq, err: fmt.Errorf("aws.session_policy_spec: %w", err)}
		}
		if len(spec.LockStatements) == 0 {
			return awsGrantsLoadedMsg{seq: seq, err: errors.New("aws.session_policy_spec sent no lock statements")}
		}
		doc, version, exists, err := store.Read(ctx, profile)
		if err != nil {
			return awsGrantsLoadedMsg{seq: seq, err: fmt.Errorf("read session policy: %w", err)}
		}
		grants := []awsdelegation.Grant{}
		if exists {
			if grants, err = awsdelegation.ParseSessionPolicy(doc); err != nil {
				return awsGrantsLoadedMsg{seq: seq, err: fmt.Errorf("parse session policy: %w", err)}
			}
		}
		return awsGrantsLoadedMsg{seq: seq, spec: spec, grants: grants, version: version, exists: exists}
	}
}

// grantsDocument is the policy: the spec's lock statements byte for byte, then
// the grants.
func grantsDocument(lock []json.RawMessage, grants []awsdelegation.Grant, maxBytes int) (string, error) {
	stmts := make([]json.RawMessage, 0, len(lock)+len(grants))
	stmts = append(stmts, lock...)
	for _, g := range grants {
		b, err := json.Marshal(g)
		if err != nil {
			return "", err
		}
		stmts = append(stmts, b)
	}
	doc, err := json.Marshal(struct {
		Version   string            `json:"Version"`
		Statement []json.RawMessage `json:"Statement"`
	}{"2012-10-17", stmts})
	if err != nil {
		return "", err
	}
	if maxBytes > 0 && len(doc) > maxBytes {
		return "", fmt.Errorf("the policy would be %d bytes, over the %d byte cap", len(doc), maxBytes)
	}
	return string(doc), nil
}

func (g AWSGrantsModel) writeCmd() tea.Cmd {
	seq, remote, profile := g.seq, g.remote, g.profile
	grants := append([]awsdelegation.Grant(nil), g.pending...)
	doc, docErr := grantsDocument(g.spec.LockStatements, grants, g.spec.MaxBytes)
	store := g.store()
	return func() tea.Msg {
		if docErr != nil {
			return awsGrantsWrittenMsg{seq: seq, err: docErr}
		}
		ctx, cancel := context.WithTimeout(context.Background(), awsGrantsWriteTimeout)
		defer cancel()
		version, created, err := store.Write(ctx, profile, doc)
		if err != nil {
			return awsGrantsWrittenMsg{seq: seq, err: fmt.Errorf("write session policy: %w", err)}
		}
		sum := sha256.Sum256([]byte(doc))
		_, rerr := awsGrantsRPC(ctx, remote, "aws.grants_changed", map[string]any{
			"profile": profile, "version": version, "statements": len(grants), "sha256": hex.EncodeToString(sum[:]),
		})
		return awsGrantsWrittenMsg{seq: seq, grants: grants, version: version, created: created, recorded: rerr}
	}
}

// reissueCmd re-issues the host's credentials by the owner aws.status reports.
func (g AWSGrantsModel) reissueCmd() tea.Cmd {
	seq, remote, profile, remoteProfile, del := g.seq, g.remote, g.profile, g.remoteProfile, g.del
	arn := g.spec.PolicyARN
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), awsGrantsReissueTimeout)
		defer cancel()
		owner := "unknown"
		if raw, err := awsGrantsRPC(ctx, remote, "aws.status", map[string]any{}); err == nil {
			var st struct {
				Profiles []struct {
					Profile string `json:"profile"`
					Owner   string `json:"owner"`
				} `json:"profiles"`
			}
			if json.Unmarshal(raw, &st) == nil {
				for _, p := range st.Profiles {
					if p.Profile == remoteProfile || p.Profile == profile {
						if p.Owner != "" {
							owner = p.Owner
						}
						break
					}
				}
			}
		}
		switch owner {
		case "console":
			if _, err := awsGrantsRPC(ctx, remote, "aws.console_refresh", map[string]any{"profile": profile}); err != nil {
				return awsGrantsReissuedMsg{seq: seq, err: fmt.Errorf("re-issue (console session): %w", err)}
			}
			return awsGrantsReissuedMsg{seq: seq, note: "Re-issued: the console session minted again with the new grants."}
		case "laptop":
			exp, err := awsGrantsReissueLaptop(ctx, remote, del, remoteProfile, []string{arn})
			if err != nil {
				return awsGrantsReissuedMsg{seq: seq, err: fmt.Errorf("re-issue refused: %w", err)}
			}
			return awsGrantsReissuedMsg{seq: seq, note: fmt.Sprintf("Re-issued from the laptop; credentials expire %s.", exp.Local().Format("15:04"))}
		case "phone":
			return awsGrantsReissuedMsg{seq: seq, note: "The phone owns this profile: mint again on the phone to apply the grants."}
		case "sso":
			return awsGrantsReissuedMsg{seq: seq, note: "SSO owns this profile: nothing pushed; the next SSO sign-in applies the grants."}
		}
		return awsGrantsReissuedMsg{seq: seq, note: "Owner unknown: re-issue with r (laptop), L (console or SSO) or a phone mint."}
	}
}

// updateGrantsMsg handles the grants page's messages and keys.
func (m AWSCredentialsModel) updateGrantsMsg(msg tea.Msg) (tea.Model, tea.Cmd) {
	g := &m.grants
	switch msg := msg.(type) {
	case awsGrantsLoadedMsg:
		if msg.seq != g.seq || !g.open {
			return m, nil
		}
		if msg.err != nil {
			g.stage = grantsStageList
			g.message = "✗ " + msg.err.Error()
			return m, nil
		}
		g.spec, g.grants, g.version, g.exists = msg.spec, msg.grants, msg.version, msg.exists
		g.stage = grantsStageList
		g.cursor = 0
		return m, nil
	case awsGrantsWrittenMsg:
		if msg.seq != g.seq {
			return m, nil
		}
		if msg.err != nil {
			g.busy = false
			m.noteGrants("✗ " + msg.err.Error())
			if g.open {
				g.stage = grantsStageList
			}
			return m, nil
		}
		text := fmt.Sprintf("Wrote grants for [%s]: policy version %s (%d grants).", g.profile, msg.version, len(msg.grants))
		if msg.created {
			text = fmt.Sprintf("Created the session policy for [%s]: version %s (%d grants).", g.profile, msg.version, len(msg.grants))
		}
		if msg.recorded != nil {
			text += " ✗ serve did not record it: " + msg.recorded.Error()
		}
		if g.open {
			g.grants, g.version, g.exists = msg.grants, msg.version, true
			g.stage = grantsStageList
			if g.cursor >= len(g.grants) {
				g.cursor = max(0, len(g.grants)-1)
			}
		}
		m.noteGrants(text + " Re-issuing…")
		return m, g.reissueCmd()
	case awsGrantsReissuedMsg:
		if msg.seq != g.seq {
			return m, nil
		}
		g.busy = false
		base := strings.TrimSuffix(g.message, " Re-issuing…")
		if !g.open {
			base = strings.TrimSuffix(m.message, " Re-issuing…")
		}
		if msg.err != nil {
			m.noteGrants(base + " ✗ " + msg.err.Error())
		} else {
			m.noteGrants(base + " " + msg.note)
		}
		return m, nil
	case tea.KeyPressMsg:
		return m.updateGrantsKey(msg)
	case tea.PasteMsg:
		return m.grantsPaste(msg.Content), nil
	}
	return m, nil
}

// noteGrants shows text on the grants page, or on the table when the page is
// closed.
func (m *AWSCredentialsModel) noteGrants(text string) {
	if m.grants.open {
		m.grants.message = text
	} else {
		m.message = text
	}
}

func (m AWSCredentialsModel) grantsPaste(s string) AWSCredentialsModel {
	g := &m.grants
	s = strings.TrimSpace(s)
	switch g.stage {
	case grantsStageKeyID:
		g.keyInput.SetValue(g.keyInput.Value() + s)
	case grantsStageSecret:
		g.secretInput.SetValue(g.secretInput.Value() + s)
	case grantsStageAdd:
		if g.resFocus {
			g.resInput.SetValue(g.resInput.Value() + s)
		} else {
			g.actionInput.SetValue(g.actionInput.Value() + s)
		}
	}
	return m
}

func (m AWSCredentialsModel) updateGrantsKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	g := &m.grants
	k := msg.String()
	switch g.stage {
	case grantsStageKeyID:
		switch k {
		case "esc":
			return m.closeGrants(), nil
		case "enter":
			if strings.TrimSpace(g.keyInput.Value()) == "" {
				return m, nil
			}
			g.keyInput.Blur()
			g.stage = grantsStageSecret
			g.secretInput.Focus()
			return m, textinput.Blink
		}
		var cmd tea.Cmd
		g.keyInput, cmd = g.keyInput.Update(msg)
		return m, cmd
	case grantsStageSecret:
		switch k {
		case "esc":
			return m.closeGrants(), nil
		case "enter":
			if g.secretInput.Value() == "" {
				return m, nil
			}
			g.keyID = strings.TrimSpace(g.keyInput.Value())
			g.secret = g.secretInput.Value()
			g.keyInput.SetValue("")
			g.secretInput.SetValue("")
			g.secretInput.Blur()
			g.stage = grantsStageLoading
			return m, g.loadCmd()
		}
		var cmd tea.Cmd
		g.secretInput, cmd = g.secretInput.Update(msg)
		return m, cmd
	case grantsStageAdd:
		switch k {
		case "esc":
			g.stage = grantsStageList
			g.actionInput.Blur()
			g.resInput.Blur()
			return m, nil
		case "tab", "shift+tab":
			g.resFocus = !g.resFocus
			if g.resFocus {
				g.actionInput.Blur()
				g.resInput.Focus()
			} else {
				g.resInput.Blur()
				g.actionInput.Focus()
			}
			return m, textinput.Blink
		case "enter":
			return m.grantsAddDiff(), nil
		}
		var cmd tea.Cmd
		if g.resFocus {
			g.resInput, cmd = g.resInput.Update(msg)
		} else {
			g.actionInput, cmd = g.actionInput.Update(msg)
		}
		return m, cmd
	case grantsStageConfirm:
		switch k {
		case "y":
			g.stage = grantsStageWriting
			g.busy = true
			g.message = "Writing the session policy…"
			return m, g.writeCmd()
		case "esc", "n":
			g.stage = grantsStageList
			g.pending, g.diff = nil, ""
			g.message = "No change written."
		}
		return m, nil
	case grantsStageLoading, grantsStageWriting:
		if k == "esc" {
			return m.closeGrants(), nil
		}
		return m, nil
	}
	// list
	switch k {
	case "esc":
		return m.closeGrants(), nil
	case "up", "k":
		if g.cursor > 0 {
			g.cursor--
		}
	case "down", "j":
		if g.cursor < len(g.grants)-1 {
			g.cursor++
		}
	case "a":
		if len(g.spec.LockStatements) == 0 {
			g.message = "The grants could not be read; esc and press g again."
			return m, nil
		}
		g.stage = grantsStageAdd
		g.resFocus = false
		g.actionInput.SetValue("")
		g.resInput.SetValue("")
		g.resInput.Blur()
		g.actionInput.Focus()
		g.message = ""
		return m, textinput.Blink
	case "d":
		if g.cursor < 0 || g.cursor >= len(g.grants) {
			return m, nil
		}
		after := make([]awsdelegation.Grant, 0, len(g.grants)-1)
		after = append(after, g.grants[:g.cursor]...)
		after = append(after, g.grants[g.cursor+1:]...)
		g.pending = after
		g.diff = awsdelegation.GrantDiff(g.grants, after)
		g.stage = grantsStageConfirm
		g.message = ""
	}
	return m, nil
}

// grantsAddDiff builds the grant from the form and shows the diff.
func (m AWSCredentialsModel) grantsAddDiff() AWSCredentialsModel {
	g := &m.grants
	grant, err := awsdelegation.NewGrant(splitGrantList(g.actionInput.Value()), splitGrantList(g.resInput.Value()), "")
	if err != nil {
		g.message = "✗ " + err.Error()
		return m
	}
	for _, have := range g.grants {
		if have.Sid == grant.Sid {
			g.message = "✗ " + grant.Sid + " is already granted."
			return m
		}
	}
	after := append(append([]awsdelegation.Grant(nil), g.grants...), grant)
	if _, err := grantsDocument(g.spec.LockStatements, after, g.spec.MaxBytes); err != nil {
		g.message = "✗ " + err.Error()
		return m
	}
	g.pending = after
	g.diff = awsdelegation.GrantDiff(g.grants, after)
	g.actionInput.Blur()
	g.resInput.Blur()
	g.stage = grantsStageConfirm
	g.message = ""
	return m
}

// splitGrantList splits on commas and whitespace.
func splitGrantList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' })
}

func (g AWSGrantsModel) viewString() string {
	var b strings.Builder
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	selectedBg := lipgloss.NewStyle().Background(lipgloss.Color("236"))
	addStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	delStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("1"))

	b.WriteString("\n  " + titleStyle.Render(fmt.Sprintf("AWS grants: [%s] on %s", g.profile, g.userAtHost)) + "\n")
	creds := "AWS credentials: profile " + g.srcProfile
	if g.srcProfile == "" {
		creds = "AWS credentials: a typed access key (kept in memory while this page is open)"
	}
	b.WriteString("  " + dimStyle.Render(creds) + "\n\n")

	switch g.stage {
	case grantsStageKeyID:
		b.WriteString("  No source_profile for this delegation: enter an IAM access key that may edit the session policy.\n\n")
		b.WriteString("  Access key id: " + g.keyInput.View() + "\n\n")
		b.WriteString(dimStyle.Render("  enter next  •  esc back") + "\n")
		return b.String()
	case grantsStageSecret:
		b.WriteString("  Access key id: " + strings.Repeat("•", 8) + "\n")
		b.WriteString("  Secret access key: " + g.secretInput.View() + "\n\n")
		b.WriteString(dimStyle.Render("  enter read the grants  •  esc back") + "\n")
		return b.String()
	case grantsStageLoading:
		b.WriteString("  Reading the session policy…\n")
		if g.message != "" {
			b.WriteString("\n  " + g.message + "\n")
		}
		return b.String()
	}

	policy := g.spec.PolicyName
	if policy == "" {
		policy = awsdelegation.SessionPolicyName(g.profile)
	}
	switch {
	case g.exists:
		b.WriteString(fmt.Sprintf("  Policy %s, version %s\n\n", policy, g.version))
	case len(g.spec.LockStatements) > 0:
		b.WriteString(fmt.Sprintf("  Policy %s does not exist yet; the first grant creates it.\n\n", policy))
	}
	if len(g.grants) == 0 {
		b.WriteString(dimStyle.Render("  no grants") + "\n")
	}
	for i, gr := range g.grants {
		line := fmt.Sprintf("  %-22s %s on %s", gr.Sid, strings.Join(gr.Action, ", "), strings.Join(gr.Resource, ", "))
		if i == g.cursor && g.stage == grantsStageList {
			line = selectedBg.Render(line)
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\n")

	switch g.stage {
	case grantsStageAdd:
		action, res := "  Action:   ", "  Resource: "
		b.WriteString(action + g.actionInput.View() + "\n")
		b.WriteString(res + g.resInput.View() + "\n")
		b.WriteString(dimStyle.Render("  comma-separated  •  tab switch field  •  enter show the change  •  esc cancel") + "\n\n")
	case grantsStageConfirm:
		b.WriteString("  Change:\n")
		for _, l := range strings.Split(strings.TrimRight(g.diff, "\n"), "\n") {
			switch {
			case strings.HasPrefix(l, "+"):
				l = addStyle.Render(l)
			case strings.HasPrefix(l, "-"):
				l = delStyle.Render(l)
			}
			b.WriteString("    " + l + "\n")
		}
		b.WriteString("\n  " + titleStyle.Render("y write the policy and re-issue  •  esc cancel") + "\n\n")
	}
	if g.message != "" {
		b.WriteString("  " + g.message + "\n\n")
	}
	if g.stage == grantsStageList {
		b.WriteString(dimStyle.Render("  a add a grant  •  d remove selected  •  j/k move  •  esc back") + "\n")
	}
	return b.String()
}
