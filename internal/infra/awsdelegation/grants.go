package awsdelegation

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const (
	// SessionPolicyPath is the IAM path of every session policy.
	SessionPolicyPath = "/aiman/"
	// SessionPolicyPrefix starts every session policy name.
	SessionPolicyPrefix = "aiman-session-"
	// GrantSidPrefix starts the Sid of every operator grant.
	GrantSidPrefix = "AimanGrant"
	// MaxManagedPolicyBytes is IAM's cap on a managed policy document.
	MaxManagedPolicyBytes = 6144

	guardSid = "AimanGuard"
)

var (
	policyNameBad = regexp.MustCompile(`[^A-Za-z0-9+=,.@_-]`)
	grantSidRe    = regexp.MustCompile(`^AimanGrant[A-Za-z0-9]{1,54}$`)
	actionRe      = regexp.MustCompile(`^[A-Za-z0-9-]+:[A-Za-z0-9*?]+$`)
)

// guardActions are the policy calls a session may not make on aiman's own
// session policies.
var guardActions = []string{
	"iam:CreatePolicy",
	"iam:CreatePolicyVersion",
	"iam:DeletePolicy",
	"iam:DeletePolicyVersion",
	"iam:SetDefaultPolicyVersion",
	"iam:TagPolicy",
	"iam:UntagPolicy",
}

// Grant is one Allow statement the operator added.
type Grant struct {
	Sid       string         `json:"Sid"`
	Effect    string         `json:"Effect"` // always "Allow"
	Action    []string       `json:"Action"`
	Resource  []string       `json:"Resource"`
	Condition map[string]any `json:"Condition,omitempty"`
}

// SessionPolicyName is the managed policy name for a delegation profile.
func SessionPolicyName(profile string) string {
	n := SessionPolicyPrefix + policyNameBad.ReplaceAllString(profile, "-")
	if len(n) > 128 {
		n = n[:128]
	}
	return n
}

// SessionPolicyARN is the managed policy ARN for a delegation profile.
func SessionPolicyARN(accountID, profile string) string {
	return "arn:aws:iam::" + accountID + ":policy" + SessionPolicyPath + SessionPolicyName(profile)
}

func cleanList(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// NewGrant validates and builds an Allow grant. An empty sid is derived from
// the actions and resources.
func NewGrant(actions, resources []string, sid string) (Grant, error) {
	actions, resources = cleanList(actions), cleanList(resources)
	if len(actions) == 0 {
		return Grant{}, errors.New("grant needs at least one action")
	}
	if len(resources) == 0 {
		return Grant{}, errors.New("grant needs at least one resource")
	}
	for _, a := range actions {
		if a != "*" && !actionRe.MatchString(a) {
			return Grant{}, fmt.Errorf("action %q must be service:Name or *", a)
		}
	}
	if sid == "" {
		a := append([]string(nil), actions...)
		r := append([]string(nil), resources...)
		sort.Strings(a)
		sort.Strings(r)
		sum := sha256.Sum256([]byte(strings.Join(append(a, r...), "\n")))
		sid = GrantSidPrefix + hex.EncodeToString(sum[:])[:8]
	} else if !grantSidRe.MatchString(sid) {
		return Grant{}, fmt.Errorf("sid %q must match %s", sid, grantSidRe)
	}
	return Grant{Sid: sid, Effect: "Allow", Action: actions, Resource: resources}, nil
}

func guardStatement() map[string]any {
	return map[string]any{
		"Sid":      guardSid,
		"Effect":   "Deny",
		"Action":   guardActions,
		"Resource": "arn:aws:iam::*:policy/aiman/*",
	}
}

// SessionLockStatements returns the region lock and the guard statement as
// compact JSON, exactly as BuildSessionPolicy writes them.
func SessionLockStatements(regions []string) ([]json.RawMessage, error) {
	lock := regionPolicyDocument(regions)
	if lock == nil || len(regions) == 0 {
		return nil, errors.New("session policy needs at least one region")
	}
	var out []json.RawMessage
	for _, s := range lock.Statement {
		b, err := json.Marshal(s)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	b, err := json.Marshal(guardStatement())
	if err != nil {
		return nil, err
	}
	return append(out, b), nil
}

// BuildSessionPolicy writes the lock, the guard and the grants as one policy.
func BuildSessionPolicy(regions []string, grants []Grant) (string, error) {
	stmts, err := SessionLockStatements(regions)
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	for _, g := range grants {
		if g.Effect != "Allow" {
			return "", fmt.Errorf("grant %s: effect must be Allow", g.Sid)
		}
		if !strings.HasPrefix(g.Sid, GrantSidPrefix) {
			return "", fmt.Errorf("grant sid %q must start with %s", g.Sid, GrantSidPrefix)
		}
		if seen[g.Sid] {
			return "", fmt.Errorf("duplicate grant sid %s", g.Sid)
		}
		seen[g.Sid] = true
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
	if len(doc) > MaxManagedPolicyBytes {
		return "", fmt.Errorf("session policy is %d bytes, over the %d byte cap", len(doc), MaxManagedPolicyBytes)
	}
	return string(doc), nil
}

func stringList(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}, nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil {
		return nil, err
	}
	return many, nil
}

// ParseSessionPolicy returns the grant statements of a session policy.
func ParseSessionPolicy(doc string) ([]Grant, error) {
	var p struct {
		Statement json.RawMessage `json:"Statement"`
	}
	if err := json.Unmarshal([]byte(doc), &p); err != nil {
		return nil, fmt.Errorf("parse session policy: %w", err)
	}
	var raws []json.RawMessage
	if len(p.Statement) > 0 {
		if json.Unmarshal(p.Statement, &raws) != nil {
			raws = []json.RawMessage{p.Statement}
		}
	}
	out := []Grant{}
	for _, r := range raws {
		var s struct {
			Sid       string          `json:"Sid"`
			Effect    string          `json:"Effect"`
			Action    json.RawMessage `json:"Action"`
			Resource  json.RawMessage `json:"Resource"`
			Condition map[string]any  `json:"Condition"`
		}
		if err := json.Unmarshal(r, &s); err != nil {
			return nil, fmt.Errorf("parse session policy statement: %w", err)
		}
		if !strings.HasPrefix(s.Sid, GrantSidPrefix) {
			continue
		}
		a, err := stringList(s.Action)
		if err != nil {
			return nil, fmt.Errorf("grant %s action: %w", s.Sid, err)
		}
		res, err := stringList(s.Resource)
		if err != nil {
			return nil, fmt.Errorf("grant %s resource: %w", s.Sid, err)
		}
		out = append(out, Grant{Sid: s.Sid, Effect: s.Effect, Action: a, Resource: res, Condition: s.Condition})
	}
	return out, nil
}

func grantLine(g Grant) string {
	return fmt.Sprintf("%s Allow %s on %s", g.Sid, strings.Join(g.Action, ","), strings.Join(g.Resource, ","))
}

// GrantDiff lists the grants added and removed, sorted by Sid.
func GrantDiff(before, after []Grant) string {
	b, a := map[string]Grant{}, map[string]Grant{}
	sids := map[string]bool{}
	for _, g := range before {
		b[g.Sid], sids[g.Sid] = g, true
	}
	for _, g := range after {
		a[g.Sid], sids[g.Sid] = g, true
	}
	keys := make([]string, 0, len(sids))
	for k := range sids {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		gb, inB := b[k]
		ga, inA := a[k]
		if inB && inA {
			x, _ := json.Marshal(gb)
			y, _ := json.Marshal(ga)
			if bytes.Equal(x, y) {
				continue
			}
		}
		if inB {
			sb.WriteString("- " + grantLine(gb) + "\n")
		}
		if inA {
			sb.WriteString("+ " + grantLine(ga) + "\n")
		}
	}
	return sb.String()
}
