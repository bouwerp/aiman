package ui

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"time"

	tea "charm.land/bubbletea/v2"
)

// awsSetupTimeout bounds one aws.setup_script round trip.
const awsSetupTimeout = 30 * time.Second

// copyOSC52 puts text on the terminal's clipboard with an OSC 52 sequence.
// Tests replace it.
var copyOSC52 = func(text string) error {
	seq := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07"
	_, err := os.Stderr.WriteString(seq)
	return err
}

// awsSetupMsg is the answer to aws.setup_script. The script is copied and
// CloudShell opened before it is sent, so it only carries what the page shows.
type awsSetupMsg struct {
	key     string
	userAt  string
	profile string
	user    string
	iamURL  string
	err     error
}

type awsSetupWire struct {
	UserName      string `json:"user_name"`
	Script        string `json:"script"`
	CloudShellURL string `json:"cloudshell_url"`
	IAMURL        string `json:"iam_url"`
}

// startSetup is u on the method question: fetch serve's CloudShell script.
func (m AWSCredentialsModel) startSetup() (AWSCredentialsModel, tea.Cmd) {
	e := m.entries[m.cursor]
	profile := ssoProfile(e)
	m.setupLines = nil
	m.message = fmt.Sprintf("Fetching the sign-in setup script for %s [%s]…", e.userAtHost, e.remoteProfile)
	key, remote, userAt, remoteProfile := e.key, e.remote, e.userAtHost, e.remoteProfile
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), awsSetupTimeout)
		defer cancel()
		raw, err := awsLoginRPC(ctx, remote, "aws.setup_script", map[string]string{"profile": profile})
		out := awsSetupMsg{key: key, userAt: userAt, profile: remoteProfile}
		if err != nil {
			out.err = err
			return out
		}
		var w awsSetupWire
		if err := json.Unmarshal(raw, &w); err != nil {
			out.err = fmt.Errorf("aws.setup_script: decode: %w", err)
			return out
		}
		out.user, out.iamURL = w.UserName, w.IAMURL
		if err := copyOSC52(w.Script); err != nil {
			out.err = fmt.Errorf("could not copy the script to the clipboard: %w", err)
			return out
		}
		if safeSSOURL(w.CloudShellURL) {
			_ = openSSOBrowser(w.CloudShellURL)
		}
		return out
	}
}

// updateSetup handles the answer to aws.setup_script.
func (m AWSCredentialsModel) updateSetup(msg awsSetupMsg) AWSCredentialsModel {
	if msg.err != nil {
		text, ok := consoleErrText(msg.err)
		if !ok {
			text = ssoErrText(msg.err)
		}
		m.message = fmt.Sprintf("✗ Sign-in setup for %s [%s]: %s", msg.userAt, msg.profile, text)
		return m
	}
	user := msg.user
	if user == "" {
		user = "the sign-in user"
	}
	m.message = fmt.Sprintf("Sign-in setup for %s [%s]: script copied, CloudShell opened.", msg.userAt, msg.profile)
	m.setupLines = []string{
		"  1. In CloudShell paste the script (ctrl+shift+v) and run it; it creates " + user + ".",
		"  2. Then open the IAM page and set the console password and add an MFA device for the user:",
		"     " + msg.iamURL,
	}
	return m
}
