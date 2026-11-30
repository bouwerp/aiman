package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/awscli"
	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/server"
)

const awsVerifyWait = 10 * time.Second

// wireAWSPhoneMint wires aws.credentials_put: the kill switch, the writer that
// shares the sign-in engines' lock, the identity check and the expiry
// notifier. Call it after wireAWSLogin.
func wireAWSPhoneMint(ctx context.Context, srv *server.Server, delegations []config.ServeAWSDelegation, phoneMint *bool, home string, cli func() awscli.Info) {
	if home == "" || len(delegations) == 0 {
		return
	}
	srv.SetAWSPhoneMint(phoneMint)
	srv.SetAWSCredentialsWriter(awsCredentialsWriterFor(home))
	if cli != nil {
		srv.SetAWSCredentialVerifier(awsCredentialVerifier(cli))
	}
	go srv.RunAWSExpiry(ctx)
}

// awsCredentialVerifier runs sts get-caller-identity with the credentials in
// the child's environment only, never argv, a file or the log.
func awsCredentialVerifier(cli func() awscli.Info) server.AWSCredentialVerifier {
	return func(ctx context.Context, c awsdelegation.SessionCredentials) (string, string, error) {
		info := cli()
		if info.State != awscli.StateOK || info.Path == "" {
			return "", "", fmt.Errorf("aws cli is not ready")
		}
		ctx, cancel := context.WithTimeout(ctx, awsVerifyWait)
		defer cancel()
		cmd := exec.CommandContext(ctx, info.Path, "sts", "get-caller-identity", "--output", "json", "--no-cli-pager") //nolint:gosec // the host's own AWS CLI
		cmd.Env = append(cleanAWSEnv(os.Environ()),
			"AWS_ACCESS_KEY_ID="+c.AccessKeyID,
			"AWS_SECRET_ACCESS_KEY="+c.SecretAccessKey,
			"AWS_SESSION_TOKEN="+c.SessionToken,
			"AWS_CONFIG_FILE="+os.DevNull,
			"AWS_SHARED_CREDENTIALS_FILE="+filepath.Join(os.TempDir(), "aiman-no-credentials"),
		)
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			return "", "", fmt.Errorf("sts get-caller-identity failed")
		}
		var id struct {
			Account string `json:"Account"`
			Arn     string `json:"Arn"`
		}
		if err := json.Unmarshal(out.Bytes(), &id); err != nil {
			return "", "", fmt.Errorf("sts get-caller-identity: bad answer")
		}
		return id.Account, id.Arn, nil
	}
}

// cleanAWSEnv drops every AWS_ variable so only the handed-in credentials
// are in play.
func cleanAWSEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if !strings.HasPrefix(kv, "AWS_") {
			out = append(out, kv)
		}
	}
	return out
}
