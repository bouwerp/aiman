package awsdelegation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// maxPolicyVersions is IAM's cap on versions of one managed policy.
const maxPolicyVersions = 5

// SessionPolicyStore reads and writes a delegation's session policy with the
// operator's own AWS credentials.
type SessionPolicyStore struct {
	CLI       AWSCLI
	AccountID string
}

func (s SessionPolicyStore) arn(profile string) string {
	return SessionPolicyARN(s.AccountID, profile)
}

// Read returns the default version's document. A missing policy is
// exists=false with no error.
func (s SessionPolicyStore) Read(ctx context.Context, profile string) (doc, version string, exists bool, err error) {
	arn := s.arn(profile)
	out, err := s.CLI.Run(ctx, "iam", "get-policy", "--policy-arn", arn)
	if err != nil {
		if strings.Contains(err.Error(), "NoSuchEntity") {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	var gp struct {
		Policy struct{ DefaultVersionId string }
	}
	if err := json.Unmarshal(out, &gp); err != nil {
		return "", "", false, fmt.Errorf("iam get-policy: %w", err)
	}
	ver := gp.Policy.DefaultVersionId
	out, err = s.CLI.Run(ctx, "iam", "get-policy-version", "--policy-arn", arn, "--version-id", ver)
	if err != nil {
		return "", "", false, err
	}
	var gv struct {
		PolicyVersion struct{ Document json.RawMessage }
	}
	if err := json.Unmarshal(out, &gv); err != nil {
		return "", "", false, fmt.Errorf("iam get-policy-version: %w", err)
	}
	doc, err = policyDocumentText(gv.PolicyVersion.Document)
	if err != nil {
		return "", "", false, fmt.Errorf("iam get-policy-version: %w", err)
	}
	return doc, ver, true, nil
}

// Write creates the policy or adds a default version, pruning the oldest
// non-default version first when the policy holds five.
func (s SessionPolicyStore) Write(ctx context.Context, profile, doc string) (version string, created bool, err error) {
	arn := s.arn(profile)
	exists := true
	if _, err := s.CLI.Run(ctx, "iam", "get-policy", "--policy-arn", arn); err != nil {
		if !strings.Contains(err.Error(), "NoSuchEntity") {
			return "", false, err
		}
		exists = false
	}
	if !exists {
		out, err := s.CLI.Run(ctx, "iam", "create-policy",
			"--policy-name", SessionPolicyName(profile), "--path", SessionPolicyPath,
			"--policy-document", doc,
			"--description", "aiman session policy for "+profile)
		if err != nil {
			return "", false, err
		}
		var cp struct {
			Policy struct{ DefaultVersionId string }
		}
		if err := json.Unmarshal(out, &cp); err != nil {
			return "", false, fmt.Errorf("iam create-policy: %w", err)
		}
		v := cp.Policy.DefaultVersionId
		if v == "" {
			v = "v1"
		}
		return v, true, nil
	}
	out, err := s.CLI.Run(ctx, "iam", "list-policy-versions", "--policy-arn", arn)
	if err != nil {
		return "", false, err
	}
	var lv struct {
		Versions []struct {
			VersionId        string
			IsDefaultVersion bool
			CreateDate       string
		}
	}
	if err := json.Unmarshal(out, &lv); err != nil {
		return "", false, fmt.Errorf("iam list-policy-versions: %w", err)
	}
	if len(lv.Versions) >= maxPolicyVersions {
		old := lv.Versions[:0:0]
		for _, v := range lv.Versions {
			if !v.IsDefaultVersion {
				old = append(old, v)
			}
		}
		sort.Slice(old, func(i, j int) bool { return old[i].CreateDate < old[j].CreateDate })
		if len(old) > 0 {
			if _, err := s.CLI.Run(ctx, "iam", "delete-policy-version", "--policy-arn", arn, "--version-id", old[0].VersionId); err != nil {
				return "", false, err
			}
		}
	}
	out, err = s.CLI.Run(ctx, "iam", "create-policy-version", "--policy-arn", arn, "--policy-document", doc, "--set-as-default")
	if err != nil {
		return "", false, err
	}
	var cv struct{ PolicyVersion struct{ VersionId string } }
	if err := json.Unmarshal(out, &cv); err != nil {
		return "", false, fmt.Errorf("iam create-policy-version: %w", err)
	}
	return cv.PolicyVersion.VersionId, false, nil
}

// policyDocumentText returns the policy document as JSON text. The AWS CLI
// decodes the document into a JSON object; the IAM API itself sends a
// URL-encoded string, which some clients pass through unchanged.
func policyDocumentText(raw json.RawMessage) (string, error) {
	t := bytes.TrimSpace(raw)
	if len(t) > 0 && t[0] == '{' {
		var buf bytes.Buffer
		if err := json.Compact(&buf, t); err != nil {
			return "", err
		}
		return buf.String(), nil
	}
	var doc string
	if err := json.Unmarshal(t, &doc); err != nil {
		return "", err
	}
	if strings.HasPrefix(doc, "%") {
		if d, err := url.QueryUnescape(doc); err == nil {
			doc = d
		}
	}
	return doc, nil
}
