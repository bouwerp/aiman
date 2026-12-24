package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/ssh"
	"github.com/bouwerp/aiman/internal/ui"
	"github.com/bouwerp/aiman/internal/usecase"
)

const awsGrantUsage = "Usage: aiman aws grant show|add|remove|set|clear --remote NAME [--delegation PROFILE]\n" +
	"         [--profile AWS_PROFILE | --access-key-id ID] [--yes] [--dry-run] [--json] [--no-reissue]\n" +
	"       add:    --action A --resource R [--sid AimanGrantX] (--action and --resource repeat)\n" +
	"               or --statement-file F (one JSON Allow statement)\n" +
	"       remove: --sid AimanGrantX (repeats)\n" +
	"       set:    --file F (a JSON list of statements, or a policy document)\n" +
	"\n" +
	"Edits the grants in the delegation's managed session policy with your own AWS\n" +
	"credentials: --profile, else the delegation's source_profile; with --access-key-id the\n" +
	"secret access key is the first line of stdin and goes only into the aws child's\n" +
	"environment. It prints the change, asks before writing (unless --yes), records it on\n" +
	"serve and re-issues the host's credentials by their owner (unless --no-reissue).\n"

const (
	awsGrantTimeout    = 5 * time.Minute
	awsGrantRPCWait    = 2 * time.Minute
	defaultDelegatedPS = "aiman-delegated"
)

// awsGrantDeps is what runAWSGrant needs from outside.
type awsGrantDeps struct {
	// Config is the laptop config; a missing session_policy_arn is written
	// onto the delegation and saved with Config.Save.
	Config *config.Config
	// CLI builds the aws runner for the operator's credentials. env is extra
	// environment for the aws child only.
	CLI func(profile string, env []string) awsdelegation.AWSCLI
	// RPC calls serve on the named remote and returns the result object.
	RPC    func(remote, method string, params any) (json.RawMessage, error)
	Getenv func(string) string
	// PushLaptop mints the delegation's credentials on the laptop and pushes
	// them to the remote (owner laptop). Nil refuses that re-issue.
	PushLaptop func(ctx context.Context, remote config.Remote, d *config.AWSDelegation) (expires time.Time, note string, err error)
}

// stringsFlag is a repeatable string flag.
type stringsFlag []string

func (s *stringsFlag) String() string     { return strings.Join(*s, ",") }
func (s *stringsFlag) Set(v string) error { *s = append(*s, v); return nil }

type awsGrantOpts struct {
	sub, remote, delegation, profile, accessKeyID string
	actions, resources, sids                      stringsFlag
	statementFile, file                           string
	yes, dryRun, asJSON, noReissue                bool
}

func parseAWSGrantArgs(args []string) (awsGrantOpts, error) {
	var o awsGrantOpts
	if len(args) == 0 {
		return o, errors.New("missing subcommand")
	}
	o.sub = args[0]
	switch o.sub {
	case "show", "add", "remove", "set", "clear":
	default:
		return o, fmt.Errorf("unknown subcommand %q", o.sub)
	}
	fs := flag.NewFlagSet("aws grant "+o.sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.remote, "remote", "", "remote name")
	fs.StringVar(&o.delegation, "delegation", "", "delegation profile")
	fs.StringVar(&o.profile, "profile", "", "local AWS profile")
	fs.StringVar(&o.accessKeyID, "access-key-id", "", "access key id")
	fs.Var(&o.actions, "action", "action")
	fs.Var(&o.resources, "resource", "resource")
	fs.Var(&o.sids, "sid", "sid")
	fs.StringVar(&o.statementFile, "statement-file", "", "statement file")
	fs.StringVar(&o.file, "file", "", "grants file")
	fs.BoolVar(&o.yes, "yes", false, "no prompt")
	fs.BoolVar(&o.dryRun, "dry-run", false, "write nothing")
	fs.BoolVar(&o.asJSON, "json", false, "JSON output")
	fs.BoolVar(&o.noReissue, "no-reissue", false, "skip re-issue")
	if err := fs.Parse(args[1:]); err != nil {
		return o, err
	}
	if fs.NArg() != 0 {
		return o, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if o.remote == "" {
		return o, errors.New("--remote is required")
	}
	if o.profile != "" && o.accessKeyID != "" {
		return o, errors.New("--profile and --access-key-id are exclusive")
	}
	switch o.sub {
	case "add":
		if o.statementFile != "" {
			if len(o.actions) > 0 || len(o.resources) > 0 {
				return o, errors.New("--statement-file excludes --action and --resource")
			}
		} else if len(o.actions) == 0 || len(o.resources) == 0 {
			return o, errors.New("add needs --action and --resource, or --statement-file")
		}
		if len(o.sids) > 1 {
			return o, errors.New("add takes one --sid")
		}
	case "remove":
		if len(o.sids) == 0 {
			return o, errors.New("remove needs --sid")
		}
	case "set":
		if o.file == "" {
			return o, errors.New("set needs --file")
		}
	}
	return o, nil
}

// grantCLIError writes {"error":{code,message}} to w.
func grantCLIError(w io.Writer, code, msg string) {
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

// runAWSGrant runs one aws grant subcommand and returns the exit code.
func runAWSGrant(ctx context.Context, args []string, deps awsGrantDeps, stdin io.Reader, stdout, stderr io.Writer) int {
	getenv := deps.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if getenv("AIMAN_ENV") == "1" {
		grantCLIError(stderr, "needs_operator", "aiman aws grant edits IAM with the operator's credentials; run it outside a session")
		return 1
	}
	o, err := parseAWSGrantArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "aiman aws grant: %v\n", err)
		fmt.Fprint(stderr, awsGrantUsage)
		return 2
	}
	g := &awsGrantRun{o: o, deps: deps, in: bufio.NewReader(stdin), out: stdout, errw: stderr}
	if err := g.run(ctx); err != nil {
		fmt.Fprintf(stderr, "aiman aws grant: %v\n", err)
		return 1
	}
	return g.code
}

type awsGrantRun struct {
	o    awsGrantOpts
	deps awsGrantDeps
	in   *bufio.Reader
	out  io.Writer
	errw io.Writer
	code int

	remote config.Remote
	del    *config.AWSDelegation
	cli    awsdelegation.AWSCLI
}

type awsGrantSpec struct {
	Profile        string            `json:"profile"`
	PolicyName     string            `json:"policy_name"`
	Path           string            `json:"path"`
	PolicyARN      string            `json:"policy_arn"`
	LockStatements []json.RawMessage `json:"lock_statements"`
	MaxBytes       int               `json:"max_bytes"`
}

// awsGrantResult is the --json output.
type awsGrantResult struct {
	Profile   string                `json:"profile"`
	PolicyARN string                `json:"policy_arn"`
	Version   string                `json:"version,omitempty"`
	Exists    bool                  `json:"exists"`
	Grants    []awsdelegation.Grant `json:"grants,omitempty"`
	Diff      []string              `json:"diff,omitempty"`
	Written   bool                  `json:"written"`
	Created   bool                  `json:"created,omitempty"`
	DryRun    bool                  `json:"dry_run,omitempty"`
	Warnings  []string              `json:"warnings,omitempty"`
	Reissue   string                `json:"reissue,omitempty"`
}

func (g *awsGrantRun) say(format string, a ...any) {
	w := g.out
	if g.o.asJSON {
		w = g.errw
	}
	fmt.Fprintf(w, format+"\n", a...)
}

func (g *awsGrantRun) run(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, awsGrantTimeout)
	defer cancel()
	if err := g.resolve(); err != nil {
		return err
	}
	if err := g.credentials(); err != nil {
		return err
	}
	profile := strings.TrimSpace(g.del.Profile)

	var spec awsGrantSpec
	if err := g.call("aws.session_policy_spec", map[string]any{"profile": profile}, &spec); err != nil {
		return err
	}
	if spec.PolicyARN == "" || len(spec.LockStatements) == 0 {
		return errors.New("serve sent no policy ARN or lock statements")
	}
	store := awsdelegation.SessionPolicyStore{CLI: g.cli, AccountID: arnAccount(spec.PolicyARN, g.del.AccountID)}
	doc, version, exists, err := store.Read(ctx, profile)
	if err != nil {
		return fmt.Errorf("read %s: %w", spec.PolicyARN, err)
	}
	before := []awsdelegation.Grant{}
	if exists {
		if before, err = awsdelegation.ParseSessionPolicy(doc); err != nil {
			return fmt.Errorf("parse %s %s: %w", spec.PolicyARN, version, err)
		}
	}
	res := awsGrantResult{Profile: profile, PolicyARN: spec.PolicyARN, Version: version, Exists: exists, DryRun: g.o.dryRun}

	if g.o.sub == "show" {
		res.Grants = before
		return g.show(res)
	}

	after, err := g.apply(before)
	if err != nil {
		return err
	}
	newDoc, err := buildGrantDoc(spec, after)
	if err != nil {
		return err
	}
	diff := awsdelegation.GrantDiff(before, after)
	res.Grants = after
	if diff == "" {
		g.say("No change to %s.", spec.PolicyARN)
		return g.finishJSON(res)
	}
	for _, l := range strings.Split(strings.TrimRight(diff, "\n"), "\n") {
		if l != "" {
			res.Diff = append(res.Diff, l)
		}
	}
	if !exists {
		g.say("Policy %s does not exist yet; it will be created.", spec.PolicyARN)
	}
	if !g.o.asJSON {
		for _, l := range res.Diff {
			fmt.Fprintln(g.out, l)
		}
	}
	res.Warnings = g.simulate(ctx, before, after)
	for _, w := range res.Warnings {
		fmt.Fprintln(g.errw, "warning: "+w)
	}
	if g.o.dryRun {
		g.say("Dry run: nothing written.")
		return g.finishJSON(res)
	}
	if !g.o.yes && !g.confirm(spec.PolicyARN) {
		g.say("Nothing written.")
		g.code = 1
		return g.finishJSON(res)
	}

	newVersion, created, err := store.Write(ctx, profile, newDoc)
	if err != nil {
		return fmt.Errorf("write %s: %w", spec.PolicyARN, err)
	}
	res.Written, res.Created, res.Version = true, created, newVersion
	g.say("Wrote %s %s (%d grants).", spec.PolicyARN, newVersion, len(after))

	sum := sha256.Sum256([]byte(newDoc))
	recorded := true
	if err := g.call("aws.grants_changed", map[string]any{
		"profile": profile, "version": newVersion, "statements": len(after), "sha256": hex.EncodeToString(sum[:]),
	}, nil); err != nil {
		recorded = false
		fmt.Fprintf(g.errw, "warning: serve did not record the change: %v\n", err)
	}

	if err := g.firstUse(ctx, spec, created, recorded); err != nil {
		return err
	}
	if g.o.noReissue {
		res.Reissue = "skipped"
		g.say("Credentials not re-issued (--no-reissue); the change applies at the next mint.")
		return g.finishJSON(res)
	}
	res.Reissue, err = g.reissue(ctx, profile)
	if err != nil {
		return err
	}
	return g.finishJSON(res)
}

func (g *awsGrantRun) finishJSON(res awsGrantResult) error {
	if !g.o.asJSON {
		return nil
	}
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(g.out, string(b))
	return err
}

func (g *awsGrantRun) show(res awsGrantResult) error {
	if g.o.asJSON {
		return g.finishJSON(res)
	}
	if !res.Exists {
		fmt.Fprintf(g.out, "%s does not exist yet: no grants.\n", res.PolicyARN)
		return nil
	}
	fmt.Fprintf(g.out, "%s %s: %d grants\n", res.PolicyARN, res.Version, len(res.Grants))
	for _, gr := range res.Grants {
		line := fmt.Sprintf("  %s Allow %s on %s", gr.Sid, strings.Join(gr.Action, ","), strings.Join(gr.Resource, ","))
		if len(gr.Condition) > 0 {
			c, _ := json.Marshal(gr.Condition)
			line += " when " + string(c)
		}
		fmt.Fprintln(g.out, line)
	}
	return nil
}

// resolve finds the remote and the delegation in the laptop config. The
// delegation is the config's own, so firstUse edits what Config.Save writes.
func (g *awsGrantRun) resolve() error {
	if g.deps.Config == nil {
		return errors.New("no laptop config")
	}
	r, err := config.FindRemote(g.deps.Config.Remotes, g.o.remote)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(g.deps.Config.Remotes, func(x config.Remote) bool { return x.Name == r.Name && x.Host == r.Host })
	if i < 0 {
		return fmt.Errorf("remote %s not found", g.o.remote)
	}
	g.remote = g.deps.Config.Remotes[i]
	var names []string
	var match []*config.AWSDelegation
	for _, d := range g.deps.Config.Remotes[i].AllDelegations() {
		if d == nil {
			continue
		}
		names = append(names, d.Profile)
		if g.o.delegation == "" || strings.TrimSpace(d.Profile) == g.o.delegation {
			match = append(match, d)
		}
	}
	switch {
	case len(match) == 1:
		g.del = match[0]
		return nil
	case len(names) == 0:
		return fmt.Errorf("remote %s has no aws delegation", r.Name)
	case g.o.delegation == "":
		return fmt.Errorf("remote %s has several delegations (%s): pass --delegation", r.Name, strings.Join(names, ", "))
	}
	return fmt.Errorf("remote %s has no delegation %q (has: %s)", r.Name, g.o.delegation, strings.Join(names, ", "))
}

// credentials builds the operator's aws runner. The secret is read from the
// first stdin line and lives only in the child's environment.
func (g *awsGrantRun) credentials() error {
	if g.deps.CLI == nil {
		return errors.New("no aws runner")
	}
	if g.o.accessKeyID != "" {
		line, err := g.in.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("read the secret access key from stdin: %w", err)
		}
		secret := strings.TrimSpace(line)
		if secret == "" {
			return errors.New("--access-key-id needs the secret access key as the first line of stdin")
		}
		g.cli = g.deps.CLI("", []string{"AWS_ACCESS_KEY_ID=" + g.o.accessKeyID, "AWS_SECRET_ACCESS_KEY=" + secret})
		return nil
	}
	profile := g.o.profile
	if profile == "" {
		profile = g.del.LocalSourceProfile()
	}
	g.cli = g.deps.CLI(profile, nil)
	return nil
}

// call runs one serve method and decodes its result into v when non-nil.
func (g *awsGrantRun) call(method string, params any, v any) error {
	if g.deps.RPC == nil {
		return errors.New("no serve connection")
	}
	raw, err := g.deps.RPC(g.remote.Name, method, params)
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	if v == nil {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: decode: %w", method, err)
	}
	return nil
}

// apply computes the grants after the subcommand.
func (g *awsGrantRun) apply(before []awsdelegation.Grant) ([]awsdelegation.Grant, error) {
	after := slices.Clone(before)
	switch g.o.sub {
	case "clear":
		return []awsdelegation.Grant{}, nil
	case "remove":
		for _, sid := range g.o.sids {
			i := slices.IndexFunc(after, func(x awsdelegation.Grant) bool { return x.Sid == sid })
			if i < 0 {
				return nil, fmt.Errorf("no grant %s", sid)
			}
			after = slices.Delete(after, i, i+1)
		}
		return after, nil
	case "add":
		var gr awsdelegation.Grant
		var err error
		if g.o.statementFile != "" {
			gr, err = readGrantStatementFile(g.o.statementFile, g.o.sids)
		} else {
			sid := ""
			if len(g.o.sids) == 1 {
				sid = g.o.sids[0]
			}
			gr, err = awsdelegation.NewGrant(g.o.actions, g.o.resources, sid)
		}
		if err != nil {
			return nil, err
		}
		if i := slices.IndexFunc(after, func(x awsdelegation.Grant) bool { return x.Sid == gr.Sid }); i >= 0 {
			after[i] = gr
		} else {
			after = append(after, gr)
		}
		return after, nil
	case "set":
		b, err := os.ReadFile(g.o.file)
		if err != nil {
			return nil, err
		}
		return parseGrantList(b)
	}
	return nil, fmt.Errorf("unknown subcommand %q", g.o.sub)
}

// rawStatement is an operator-written statement: Action and Resource may be a
// string or a list.
type rawStatement struct {
	Sid       string          `json:"Sid"`
	Effect    string          `json:"Effect"`
	Action    json.RawMessage `json:"Action"`
	Resource  json.RawMessage `json:"Resource"`
	Condition map[string]any  `json:"Condition"`
}

func (s rawStatement) grant(sidOverride string) (awsdelegation.Grant, error) {
	if s.Effect != "" && s.Effect != "Allow" {
		return awsdelegation.Grant{}, fmt.Errorf("statement %s: effect must be Allow", s.Sid)
	}
	actions, err := stringOrList(s.Action)
	if err != nil {
		return awsdelegation.Grant{}, fmt.Errorf("statement %s: Action: %w", s.Sid, err)
	}
	resources, err := stringOrList(s.Resource)
	if err != nil {
		return awsdelegation.Grant{}, fmt.Errorf("statement %s: Resource: %w", s.Sid, err)
	}
	sid := s.Sid
	if sidOverride != "" {
		sid = sidOverride
	}
	gr, err := awsdelegation.NewGrant(actions, resources, sid)
	if err != nil {
		return gr, err
	}
	gr.Condition = s.Condition
	return gr, nil
}

func stringOrList(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		return []string{one}, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, errors.New("want a string or a list of strings")
	}
	return list, nil
}

func readGrantStatementFile(path string, sids []string) (awsdelegation.Grant, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return awsdelegation.Grant{}, err
	}
	var s rawStatement
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return awsdelegation.Grant{}, fmt.Errorf("%s: %w", path, err)
	}
	sid := ""
	if len(sids) == 1 {
		sid = sids[0]
	}
	return s.grant(sid)
}

// parseGrantList reads set's file: a JSON list of statements, or a policy
// document whose AimanGrant statements are taken.
func parseGrantList(b []byte) ([]awsdelegation.Grant, error) {
	trimmed := bytes.TrimSpace(b)
	var stmts []rawStatement
	if bytes.HasPrefix(trimmed, []byte("{")) {
		var doc struct {
			Statement []rawStatement `json:"Statement"`
		}
		if err := json.Unmarshal(trimmed, &doc); err != nil {
			return nil, err
		}
		for _, s := range doc.Statement {
			if strings.HasPrefix(s.Sid, awsdelegation.GrantSidPrefix) {
				stmts = append(stmts, s)
			}
		}
	} else if err := json.Unmarshal(trimmed, &stmts); err != nil {
		return nil, fmt.Errorf("want a JSON list of statements or a policy document: %w", err)
	}
	out := []awsdelegation.Grant{}
	seen := map[string]bool{}
	for _, s := range stmts {
		gr, err := s.grant("")
		if err != nil {
			return nil, err
		}
		if seen[gr.Sid] {
			return nil, fmt.Errorf("duplicate grant sid %s", gr.Sid)
		}
		seen[gr.Sid] = true
		out = append(out, gr)
	}
	return out, nil
}

// buildGrantDoc writes serve's lock statements and the grants as one
// compact policy, as BuildSessionPolicy does.
func buildGrantDoc(spec awsGrantSpec, grants []awsdelegation.Grant) (string, error) {
	stmts := slices.Clone(spec.LockStatements)
	seen := map[string]bool{}
	for _, gr := range grants {
		if gr.Effect != "Allow" {
			return "", fmt.Errorf("grant %s: effect must be Allow", gr.Sid)
		}
		if !strings.HasPrefix(gr.Sid, awsdelegation.GrantSidPrefix) {
			return "", fmt.Errorf("grant sid %q must start with %s", gr.Sid, awsdelegation.GrantSidPrefix)
		}
		if seen[gr.Sid] {
			return "", fmt.Errorf("duplicate grant sid %s", gr.Sid)
		}
		seen[gr.Sid] = true
		b, err := json.Marshal(gr)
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
	limit := spec.MaxBytes
	if limit <= 0 {
		limit = awsdelegation.MaxManagedPolicyBytes
	}
	if len(doc) > limit {
		return "", fmt.Errorf("session policy is %d bytes, over the %d byte cap", len(doc), limit)
	}
	return string(doc), nil
}

// arnAccount is the account field of an IAM ARN, else fallback.
func arnAccount(arn, fallback string) string {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) == 6 && parts[4] != "" {
		return parts[4]
	}
	return strings.TrimSpace(fallback)
}

func (g *awsGrantRun) confirm(arn string) bool {
	fmt.Fprintf(g.errw, "Write this change to %s? [y/N] ", arn)
	line, _ := g.in.ReadString('\n')
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes"
}

// simulate warns when the delegated role itself denies an added action:
// a session policy only narrows the role, it never grants beyond it.
func (g *awsGrantRun) simulate(ctx context.Context, before, after []awsdelegation.Grant) []string {
	type pair struct{ action, resource string }
	old := map[pair]bool{}
	for _, gr := range before {
		for _, a := range gr.Action {
			for _, r := range gr.Resource {
				old[pair{a, r}] = true
			}
		}
	}
	var warnings []string
	roleARN, err := awsdelegation.RoleARNFromParts(g.del.AccountID, g.del.RoleName)
	if err != nil {
		return nil
	}
	for _, gr := range after {
		var actions []string
		for _, a := range gr.Action {
			for _, r := range gr.Resource {
				if !old[pair{a, r}] && !slices.Contains(actions, a) {
					actions = append(actions, a)
				}
			}
		}
		if len(actions) == 0 {
			continue
		}
		args := append([]string{"iam", "simulate-principal-policy", "--policy-source-arn", roleARN, "--action-names"}, actions...)
		args = append(args, "--resource-arns")
		args = append(args, gr.Resource...)
		out, err := g.cli.Run(ctx, args...)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("could not check %s against role %s: %v", gr.Sid, roleARN, err))
			continue
		}
		var sim struct {
			EvaluationResults []struct {
				EvalActionName   string `json:"EvalActionName"`
				EvalResourceName string `json:"EvalResourceName"`
				EvalDecision     string `json:"EvalDecision"`
			} `json:"EvaluationResults"`
		}
		if err := json.Unmarshal(out, &sim); err != nil {
			warnings = append(warnings, fmt.Sprintf("could not read the simulation for %s: %v", gr.Sid, err))
			continue
		}
		for _, r := range sim.EvaluationResults {
			if r.EvalDecision != "allowed" {
				warnings = append(warnings, fmt.Sprintf("role %s does not allow %s on %s (%s); the grant has no effect until the role allows it",
					roleARN, r.EvalActionName, r.EvalResourceName, r.EvalDecision))
			}
		}
	}
	return warnings
}

// firstUse saves the policy ARN on the laptop delegation and, when the
// delegation has the SSO facts and the policy was just made, references it
// from the permission set. recorded is whether serve took aws.grants_changed.
func (g *awsGrantRun) firstUse(ctx context.Context, spec awsGrantSpec, created, recorded bool) error {
	if strings.TrimSpace(g.del.SessionPolicyARN) != spec.PolicyARN {
		g.del.SessionPolicyARN = spec.PolicyARN
		if err := g.deps.Config.Save(); err != nil {
			return fmt.Errorf("save session_policy_arn in the laptop config: %w", err)
		}
		if recorded && g.serveInUse(spec.Profile) {
			g.say("Saved session_policy_arn on delegation %s of %s. Serve already mints with it.", g.del.Profile, g.remote.Name)
		} else {
			g.say("Saved session_policy_arn on delegation %s of %s. Push the serve config (c on the Agent API page) so serve mints with it.",
				g.del.Profile, g.remote.Name)
		}
	}
	if !created || !hasSSOFacts(g.del) {
		return nil
	}
	attached, err := g.attachSSORef(ctx)
	if err != nil {
		fmt.Fprintf(g.errw, "warning: could not reference the policy from permission set %s: %v\n", ssoPermissionSetName(g.del), err)
		return nil
	}
	if attached {
		g.say("Permission set %s now references %s.", ssoPermissionSetName(g.del), spec.PolicyName)
	}
	return nil
}

// serveInUse asks serve again whether it mints with the session policy. An
// old serve sends no in_use, and an error counts as no: the operator then
// still sees the push step.
func (g *awsGrantRun) serveInUse(profile string) bool {
	if profile == "" {
		profile = strings.TrimSpace(g.del.Profile)
	}
	var spec struct {
		InUse *bool `json:"in_use"`
	}
	if err := g.call("aws.session_policy_spec", map[string]any{"profile": profile}, &spec); err != nil {
		return false
	}
	return spec.InUse != nil && *spec.InUse
}

func hasSSOFacts(d *config.AWSDelegation) bool {
	return strings.TrimSpace(d.SSOStartURL) != "" && strings.TrimSpace(d.SSORegion) != "" && strings.TrimSpace(d.SSOAccountID) != ""
}

func ssoPermissionSetName(d *config.AWSDelegation) string {
	if n := strings.TrimSpace(d.SSORoleName); n != "" {
		return n
	}
	return defaultDelegatedPS
}

// attachSSORef finds the Identity Center instance and the delegated
// permission set, then calls AttachSessionPolicyRef.
func (g *awsGrantRun) attachSSORef(ctx context.Context) (bool, error) {
	region := strings.TrimSpace(g.del.SSORegion)
	var inst struct {
		Instances []struct {
			InstanceArn string `json:"InstanceArn"`
		} `json:"Instances"`
	}
	if err := grantAWSJSON(ctx, g.cli, &inst, "sso-admin", "list-instances", "--region", region); err != nil {
		return false, err
	}
	if len(inst.Instances) != 1 {
		return false, fmt.Errorf("found %d Identity Center instances in %s, want 1", len(inst.Instances), region)
	}
	instanceARN := inst.Instances[0].InstanceArn
	name := ssoPermissionSetName(g.del)
	token := ""
	for {
		args := []string{"sso-admin", "list-permission-sets", "--region", region, "--instance-arn", instanceARN}
		if token != "" {
			args = append(args, "--next-token", token)
		}
		var list struct {
			PermissionSets []string `json:"PermissionSets"`
			NextToken      string   `json:"NextToken"`
		}
		if err := grantAWSJSON(ctx, g.cli, &list, args...); err != nil {
			return false, err
		}
		for _, ps := range list.PermissionSets {
			var d struct {
				PermissionSet struct {
					Name string `json:"Name"`
				} `json:"PermissionSet"`
			}
			if err := grantAWSJSON(ctx, g.cli, &d, "sso-admin", "describe-permission-set", "--region", region,
				"--instance-arn", instanceARN, "--permission-set-arn", ps); err != nil {
				return false, err
			}
			if d.PermissionSet.Name == name {
				return awsdelegation.AttachSessionPolicyRef(ctx, regionCLI{g.cli, region}, instanceARN, ps, g.del.Profile)
			}
		}
		if list.NextToken == "" {
			return false, fmt.Errorf("no permission set named %s", name)
		}
		token = list.NextToken
	}
}

// regionCLI adds --region to every call, for the sso-admin calls
// AttachSessionPolicyRef makes.
type regionCLI struct {
	cli    awsdelegation.AWSCLI
	region string
}

func (r regionCLI) Run(ctx context.Context, args ...string) ([]byte, error) {
	return r.cli.Run(ctx, append(slices.Clone(args), "--region", r.region)...)
}

func grantAWSJSON(ctx context.Context, cli awsdelegation.AWSCLI, v any, args ...string) error {
	out, err := cli.Run(ctx, args...)
	if err != nil {
		return err
	}
	return json.Unmarshal(out, v)
}

// reissue gets the host new credentials under the new policy, by owner.
func (g *awsGrantRun) reissue(ctx context.Context, profile string) (string, error) {
	var status struct {
		Profiles []struct {
			Profile string `json:"profile"`
			Owner   string `json:"owner"`
		} `json:"profiles"`
	}
	if err := g.call("aws.status", map[string]any{}, &status); err != nil {
		g.say("Could not read the owner of %s: %v. %s", profile, err, mintPaths)
		return "unknown", nil
	}
	owner := "unknown"
	for _, p := range status.Profiles {
		if p.Profile == profile && p.Owner != "" {
			owner = p.Owner
		}
	}
	switch owner {
	case "laptop":
		if g.deps.PushLaptop == nil {
			return owner, errors.New("owner laptop: no laptop push wired")
		}
		exp, note, err := g.deps.PushLaptop(ctx, g.remote, g.del)
		if err != nil {
			return owner, fmt.Errorf("re-issue from the laptop: %w", err)
		}
		if note != "" {
			g.say("%s", note)
		}
		g.say("Pushed new credentials for %s to %s, expiring %s.", profile, g.remote.Name, exp.Format(time.RFC3339))
	case "console":
		var r struct {
			ExpiresAt string `json:"expires_at"`
		}
		if err := g.call("aws.console_refresh", map[string]any{"profile": profile}, &r); err != nil {
			return owner, fmt.Errorf("re-issue the console session: %w", err)
		}
		g.say("Console session for %s minted again, expiring %s.", profile, r.ExpiresAt)
	case "phone":
		g.say("Owner phone: mint %s again on the phone to apply the change.", profile)
	case "sso":
		g.say("Owner sso: nothing pushed. The permission set references the policy; the next SSO sign-in for %s gets it.", profile)
	default:
		owner = "unknown"
		g.say("Owner of %s unknown: nothing pushed. %s", profile, mintPaths)
	}
	return owner, nil
}

const mintPaths = "Mint again with one of: r on the AWS credentials page (laptop), L on that page (SSO or console sign-in), or the phone's mint."

// realAWSGrantDeps wires runAWSGrant to the aws CLI, the remote's serve and
// the laptop's mint and push.
func realAWSGrantDeps(cfg *config.Config) awsGrantDeps {
	return awsGrantDeps{
		Config: cfg,
		CLI: func(profile string, env []string) awsdelegation.AWSCLI {
			if profile != "" {
				return awsdelegation.ExecAWSCLI{Profile: profile}
			}
			return awsdelegation.KeyAWSCLI{Env: env}
		},
		RPC: func(remote, method string, params any) (json.RawMessage, error) {
			r, err := config.FindRemote(cfg.Remotes, remote)
			if err != nil {
				return nil, err
			}
			mgr := ssh.NewManager(ssh.Config{Host: r.Host, User: r.User, Root: r.Root})
			ctx, cancel := context.WithTimeout(context.Background(), awsGrantRPCWait)
			defer cancel()
			switch method {
			case "aws.session_policy_spec":
				return usecase.ServeRPC(ctx, mgr, "aws.session_policy_spec", params)
			case "aws.grants_changed":
				return usecase.ServeRPC(ctx, mgr, "aws.grants_changed", params)
			case "aws.status":
				return usecase.ServeRPC(ctx, mgr, "aws.status", params)
			case "aws.console_refresh":
				return usecase.ServeRPC(ctx, mgr, "aws.console_refresh", params)
			}
			return nil, fmt.Errorf("aws grant does not call %s", method)
		},
		Getenv: os.Getenv,
		PushLaptop: func(ctx context.Context, remote config.Remote, d *config.AWSDelegation) (time.Time, string, error) {
			mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
			return ui.PushDelegationCredentials(ctx, mgr, remote, d)
		},
	}
}

// runAWSGrantCommand is runAWS's route for "grant".
func runAWSGrantCommand(args []string, cfg *config.Config, out io.Writer) error {
	if code := runAWSGrant(context.Background(), args, realAWSGrantDeps(cfg), os.Stdin, out, os.Stderr); code != 0 {
		return cliExit{code: code}
	}
	return nil
}
