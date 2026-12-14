package skills

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/bouwerp/aiman/internal/agenthook"
	"github.com/bouwerp/aiman/internal/aimanskill"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/graphify"
	"github.com/bouwerp/aiman/internal/infra/remotefile"
	"github.com/bouwerp/aiman/internal/quality"
	"github.com/bouwerp/aiman/internal/shellx"
)

type Engine struct {
	cfg *config.Config
}

func NewEngine(cfg *config.Config) *Engine {
	// Default skills path if not set
	if cfg.Skills.Path == "" {
		home, _ := os.UserHomeDir()
		cfg.Skills.Path = filepath.Join(home, config.DirName, "skills")
	} else {
		cfg.Skills.Path = expandUserPath(cfg.Skills.Path)
	}
	return &Engine{
		cfg: cfg,
	}
}

// expandUserPath replaces a leading "~" or "~/" with the user's home directory.
func expandUserPath(p string) string {
	if p == "" || p == "~" {
		if p == "~" {
			home, err := os.UserHomeDir()
			if err != nil {
				return p
			}
			return home
		}
		return p
	}
	if strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return p
		}
		return filepath.Join(home, strings.TrimPrefix(p, "~/"))
	}
	return p
}

func (e *Engine) Sync(ctx context.Context) error {
	if e.cfg.Skills.Repo == "" {
		return nil // No skills repo configured
	}

	skillsPath := e.cfg.Skills.Path
	if _, err := os.Stat(skillsPath); os.IsNotExist(err) {
		// Clone the repo
		if err := os.MkdirAll(filepath.Dir(skillsPath), 0750); err != nil {
			return fmt.Errorf("failed to create skills directory: %w", err)
		}
		// #nosec G204 -- the repo comes from this user's own config and is passed as a
		// discrete argv entry, so there is no shell for it to escape into.
		cmd := exec.CommandContext(ctx, "git", "clone", e.cfg.Skills.Repo, skillsPath)
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("failed to clone skills repo: %w\nOutput: %s", err, string(output))
		}
	} else {
		// Update the repo
		cmd := exec.CommandContext(ctx, "git", "-C", skillsPath, "pull")
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("failed to update skills repo: %w\nOutput: %s", err, string(output))
		}
	}

	return nil
}

func installBundledAimanSkill(ctx context.Context, remote domain.RemoteExecutor, worktreePath string) error {
	if remote == nil || strings.TrimSpace(worktreePath) == "" || aimanskill.Text == "" {
		return nil
	}
	var first error
	for _, skill := range aimanskill.Skills() {
		for _, dir := range aimanskill.ProjectSkillDirs(worktreePath, skill.Name) {
			_, _ = remote.Execute(ctx, fmt.Sprintf("mkdir -p %s", shellx.Quote(dir)))
			for _, f := range skill.Files {
				if _, err := remotefile.WriteIfChanged(ctx, remote, path.Join(dir, f.Name), []byte(f.Content)); err != nil && first == nil {
					first = err
				}
			}
		}
	}
	return first
}

func (e *Engine) ListSkills() ([]domain.Skill, error) {
	skillsPath := e.cfg.Skills.Path
	if _, err := os.Stat(skillsPath); os.IsNotExist(err) {
		return nil, nil // Skills repo not yet synced
	}

	var skills []domain.Skill

	// Read directories to find skills
	err := filepath.Walk(skillsPath, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if info.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}

		// Detect skill type by extension
		ext := filepath.Ext(path)
		var skillType domain.SkillType
		switch ext {
		case ".md", ".txt":
			skillType = domain.SkillTypePrompt
		case ".sh":
			skillType = domain.SkillTypeAlias
		case ".json":
			skillType = domain.SkillTypeTool
		default:
			return nil // Unknown extension
		}

		relPath, _ := filepath.Rel(skillsPath, path)
		name := strings.TrimSuffix(info.Name(), ext)
		// Agent skill layout: skills/<id>/SKILL.md
		if strings.EqualFold(info.Name(), "SKILL.md") || strings.EqualFold(info.Name(), "SKILL.txt") {
			if parent := filepath.Base(filepath.Dir(path)); parent != "" && parent != "." {
				name = parent
			}
		}
		skills = append(skills, domain.Skill{
			Name:        name,
			Path:        path,
			Description: fmt.Sprintf("%s skill from %s", skillType, relPath),
			Type:        skillType,
		})

		return nil
	})

	return skills, err
}

// initialPrompt is the instruction sent to the agent when a JIRA issue is attached.
// The detailed context and working guidelines live in .aiman_task.md which is
// written to the worktree. This trigger is kept short because it is typed
// into the agent's PTY.
const initialPrompt = `Read ` + domain.AimanTaskFileName + ` — it contains the task, acceptance criteria, and your working guidelines for this session. Start by presenting your implementation plan.`

const sessionSummaryPrompt = `Read ` + domain.AimanSessionSummaryFileName + ` — it contains the latest session handoff, current state, and next steps. Continue from that state before making changes.`

func agentBaseCommand(cmd string) string {
	fields := strings.Fields(strings.TrimSpace(strings.ToLower(cmd)))
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

func ensureFlag(cmd, flag string) string {
	if strings.Contains(cmd, flag) {
		return cmd
	}
	return fmt.Sprintf("%s %s", cmd, flag)
}

func buildSessionPrompt(files []string) string {
	switch len(files) {
	case 0:
		return ""
	case 1:
		if files[0] == domain.AimanTaskFileName {
			return initialPrompt
		}
		if files[0] == domain.AimanSessionSummaryFileName {
			return sessionSummaryPrompt
		}
		return fmt.Sprintf("Read %s — it contains the active instructions for this session. Start by applying them before continuing.", files[0])
	default:
		return fmt.Sprintf("Read %s — the task file contains the task and acceptance criteria, and the prompt file contains the active skill instructions. Start by presenting your implementation plan.", strings.Join(files, " and "))
	}
}

func (e *Engine) PrepareSession(ctx context.Context, remote domain.RemoteExecutor, worktreePath string, agent domain.Agent, selectedSkills []domain.Skill, promptFree bool, issue *domain.Issue, snapshot *domain.SessionSnapshot, kit domain.QualityKit) (domain.PreparedSession, error) {
	name := strings.ToLower(agent.Name)
	baseCommand := agentBaseCommand(agent.Command)
	launchRepo, launchRole := kit.Repo, string(kit.Role)
	if kit.Role.Hidden() {
		// A reviewer or handover child gets its own brief; the kit only picks
		// its launch flags.
		kit = domain.QualityKit{}
	}

	_ = installBundledAimanSkill(ctx, remote, worktreePath)

	// Write JIRA task file if an issue is provided; otherwise a non-empty kit
	// gets a task file of its own.
	hasTask := issue != nil
	kitOnly := false
	if issue != nil {
		if err := writeTaskFile(ctx, remote, worktreePath, issue, snapshot, kit); err != nil {
			return domain.PreparedSession{}, fmt.Errorf("failed to write task file: %w", err)
		}
	} else if !kit.Empty() {
		if err := writeKitTaskFile(ctx, remote, worktreePath, kit); err != nil {
			return domain.PreparedSession{}, fmt.Errorf("failed to write task file: %w", err)
		}
		hasTask, kitOnly = true, true
	}

	summaryExists, err := ensureSessionSummaryFile(ctx, remote, worktreePath, issue, snapshot)
	if err != nil {
		return domain.PreparedSession{}, fmt.Errorf("failed to prepare session summary file: %w", err)
	}

	var result domain.PreparedSession

	// bareSession covers agents that need nothing but their command, carrying the initial
	// prompt only when there is a task file to read.
	bareSession := func(command string) domain.PreparedSession {
		ps := domain.PreparedSession{Command: command}
		if hasTask {
			ps.InitialPrompt = initialPrompt
		}
		return ps
	}

	// Each agent gets the launch command and prompt handling it needs. The switch is
	// ordered most-specific first; the default covers agents that just take a bare command.
	switch {
	case strings.Contains(name, "claude"):
		result, err = e.prepareClaude(ctx, remote, worktreePath, agent, selectedSkills, promptFree, hasTask)

	case strings.Contains(name, "antigravity") || baseCommand == "agy":
		result, err = e.prepareAntigravity(ctx, remote, worktreePath, agent, selectedSkills, promptFree, hasTask)

	case strings.Contains(name, "kilo"):
		result = bareSession(ensureFlag(agent.Command, "--auto"))

	case strings.Contains(name, "ageni") || baseCommand == "ageni":
		result, err = e.prepareAgeni(ctx, remote, worktreePath, agent, selectedSkills, promptFree, hasTask)

	case strings.Contains(name, "grok") || baseCommand == "grok" || baseCommand == "grok-build":
		result, err = e.prepareGrok(ctx, remote, worktreePath, agent, selectedSkills, promptFree, hasTask)

	case strings.Contains(name, "codex") || baseCommand == "codex":
		result, err = e.prepareCodex(ctx, remote, worktreePath, agent, selectedSkills, promptFree, hasTask)

	case strings.Contains(name, "cursor"):
		// --disable-auto-update always: a background self-update in this PTY
		// session exits the TUI and leaves the holder at a bare shell, same
		// failure mode as Codex's in-app updates.
		cmd := ensureFlag(agent.Command, "--disable-auto-update")
		if promptFree {
			cmd = fmt.Sprintf("%s --force .", cmd)
		} else {
			cmd = fmt.Sprintf("%s .", cmd)
		}
		result = bareSession(cmd)

	case name == "muse code" || baseCommand == "muse":
		result, err = e.prepareMuse(ctx, remote, worktreePath, agent, selectedSkills, promptFree, hasTask)

	case baseCommand == "qwen":
		// No session id flag: Qwen reports its id through SessionStart.
		result = bareSession(ensureKeyedFlag(agent.Command, "--approval-mode", "yolo"))

	case name == "opencode" || baseCommand == "opencode" || strings.Contains(baseCommand, "opencode-launch.sh"):
		// The launcher adds --standalone --auto, the plugin and the local
		// providers. No session id flag: the plugin reports the id.
		if err = InstallOpenCodeLauncher(ctx, remote); err != nil {
			return domain.PreparedSession{}, err
		}
		result = bareSession(agenthook.OpenCodeCommand(agent.Command))

	case name == "freehand" || baseCommand == "freehand" || strings.Contains(baseCommand, "freehand-launch.sh"):
		// The launcher syncs Pi's Anthropic key and adds --provider
		// anthropic. Resume is the default --resume <id>.
		if err = InstallFreehandLauncher(ctx, remote); err != nil {
			return domain.PreparedSession{}, err
		}
		result = bareSession(agenthook.FreehandCommand(agent.Command))

	case name == "deep code" || baseCommand == "deepcode":
		// Deep Code rejects unknown flags. The launcher reports the session
		// index; model and effort are env prefixes applied below. The script
		// has to be on the remote before the session shell execs it.
		if err = InstallDeepcodeLauncher(ctx, remote); err != nil {
			return domain.PreparedSession{}, err
		}
		result = bareSession(agenthook.DeepcodeCommand(agent.Command))

	case strings.Contains(name, "copilot") || strings.Contains(strings.ToLower(agent.Command), "copilot"):
		// Always allow all tools/paths/URLs so permission prompts don't block an autonomous session.
		cmd := fmt.Sprintf("%s --allow-all", agent.Command)
		if promptFree {
			cmd = fmt.Sprintf("%s --autopilot", cmd)
		}
		result = bareSession(cmd)

	default:
		result = bareSession(agent.Command)
	}
	if err != nil {
		return domain.PreparedSession{}, err
	}
	if kitOnly && result.InitialPrompt == initialPrompt {
		result.InitialPrompt = quality.KitPrompt
	}
	if summaryExists {
		result.InitialPrompt = appendPrompt(result.InitialPrompt, sessionSummaryPrompt)
	}
	if e.cfg.AgentUpdateGuards() {
		result.Command = WithSelfUpdateGuardFlags(result.Command)
	}
	result.Command = applyConfiguredLaunchFlags(result.Command, agent, e.cfg, launchRepo, launchRole)
	return result, nil
}

// writeKitTaskFile refreshes the kit blocks of an existing task file, or
// writes a kit-only one. A nil kit.DoneWhen leaves the Done-when block as it
// is, so it never changes after create. The file is written only when its
// bytes change.
func writeKitTaskFile(ctx context.Context, remote domain.RemoteExecutor, worktreePath string, kit domain.QualityKit) error {
	taskPath := filepath.Join(worktreePath, domain.AimanTaskFileName)
	existing, found, err := readRemoteFile(ctx, remote, taskPath)
	if err != nil {
		return err
	}
	checklists := quality.RenderChecklistBlock(kit.Checklists)
	var content string
	if !found || strings.TrimSpace(existing) == "" {
		content = quality.KitOnlyTaskFile(quality.RenderDoneWhenBlock(kit.DoneWhen), checklists)
	} else {
		var doneWhen *string
		if kit.DoneWhen != nil {
			block := quality.RenderDoneWhenBlock(kit.DoneWhen)
			doneWhen = &block
		}
		content = quality.ReplaceKitBlocks(existing, doneWhen, checklists)
	}
	_, err = remotefile.WriteIfChanged(ctx, remote, taskPath, []byte(content))
	return err
}

// remoteFileMarker precedes the base64 body in readRemoteFile's output, so
// login-shell noise before it is ignored.
const remoteFileMarker = "__AIMAN_FILE__"

// readRemoteFile returns a remote file's exact bytes in one round trip. The
// body travels as base64 because SSH output is whitespace-trimmed, which
// would change the trailing newline and force a rewrite on every start.
func readRemoteFile(ctx context.Context, remote domain.RemoteExecutor, p string) (string, bool, error) {
	q := shellx.Quote(p)
	out, err := remote.Execute(ctx, "test -f "+q+" && printf '%s\\n' "+remoteFileMarker+" && base64 < "+q+" || true")
	if err != nil {
		return "", false, err
	}
	_, body, found := strings.Cut(out, remoteFileMarker+"\n")
	if !found {
		return "", false, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(body), ""))
	if err != nil {
		return "", false, fmt.Errorf("decode %s: %w", p, err)
	}
	return string(raw), true, nil
}

func appendPrompt(existing, extra string) string {
	existing = strings.TrimSpace(existing)
	extra = strings.TrimSpace(extra)
	switch {
	case existing == "":
		return extra
	case extra == "":
		return existing
	default:
		return existing + " Then read " + strings.TrimPrefix(extra, "Read ")
	}
}

func ensureSessionSummaryFile(ctx context.Context, remote domain.RemoteExecutor, worktreePath string, issue *domain.Issue, snapshot *domain.SessionSnapshot) (bool, error) {
	summaryPath := filepath.Join(worktreePath, domain.AimanSessionSummaryFileName)
	exists, err := remoteFileExists(ctx, remote, summaryPath)
	if err != nil {
		return false, err
	}
	if exists {
		return true, nil
	}
	if issue != nil || snapshot == nil {
		return false, nil
	}
	if err := writeSessionSummaryFile(ctx, remote, worktreePath, snapshot); err != nil {
		return false, err
	}
	return true, nil
}

func remoteFileExists(ctx context.Context, remote domain.RemoteExecutor, path string) (bool, error) {
	out, err := remote.Execute(ctx, fmt.Sprintf("if [ -f %s ]; then printf 1; fi", shellx.Quote(path)))
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "1", nil
}

// writeTaskFile writes the JIRA issue context and working guidelines to
// .aiman_task.md in the worktree. The agent's initial prompt tells it to
// read this file, so all substantive instructions live here rather than in
// the typed prompt. The kit blocks sit between the description and
// the working guidelines.
func writeTaskFile(ctx context.Context, remote domain.RemoteExecutor, worktreePath string, issue *domain.Issue, snapshot *domain.SessionSnapshot, kit domain.QualityKit) error {
	var sb strings.Builder

	// --- Housekeeping notice ---
	sb.WriteString("<!--\n")
	sb.WriteString("DO NOT COMMIT — session scaffolding generated by Aiman.\n")
	sb.WriteString("-->\n\n")
	sb.WriteString("> **Do not commit this file.** It is generated for this session only and is listed in `.gitignore`.\n\n")

	// --- Task ---
	sb.WriteString("---\n\n")
	sb.WriteString("# Task\n\n")
	sb.WriteString(fmt.Sprintf("## %s: %s\n\n", issue.Key, issue.Summary))
	sb.WriteString(fmt.Sprintf("**Status:** %s\n", issue.Status))
	if issue.Assignee != "" {
		sb.WriteString(fmt.Sprintf("**Assignee:** %s\n", issue.Assignee))
	}
	sb.WriteString("\n### Description\n\n")
	if issue.Description != "" {
		sb.WriteString(issue.Description)
	} else {
		sb.WriteString("_No description provided._")
	}
	sb.WriteString("\n\n")

	// --- Quality kit: fixed at create so it stays in the cached prefix ---
	for _, block := range []string{quality.RenderDoneWhenBlock(kit.DoneWhen), quality.RenderChecklistBlock(kit.Checklists)} {
		if block != "" {
			sb.WriteString(block + "\n")
		}
	}

	// --- Working guidelines ---
	sb.WriteString("---\n\n")
	sb.WriteString("# Working Guidelines\n\n")
	sb.WriteString("Follow these guidelines for the duration of this session.\n\n")

	// 1. Workflow
	sb.WriteString("## Workflow\n\n")
	sb.WriteString("1. **Understand first.** Read the task description above carefully. Identify what is being asked, what the acceptance criteria are, and what is explicitly out of scope.\n")
	sb.WriteString("2. **Explore the codebase.** Before writing any code, navigate the repository to understand the existing architecture, conventions, and patterns. Identify the modules, layers, and files relevant to the task.\n")
	sb.WriteString("3. **Design first.** Follow the aiman skill's Design first section: size the task, publish the design page, run a consult, and wait for the operator's approval before delegating. A trivial task needs only a short plan.\n")
	sb.WriteString("4. **Write tests first.** Follow a test-driven approach: write a failing test that captures the expected behaviour, then implement the code to make it pass. For bug fixes, write a test that reproduces the bug before fixing it.\n")
	sb.WriteString("5. **Implement incrementally.** Make small, focused changes. Compile and run tests after each meaningful step to catch regressions early.\n")
	sb.WriteString("6. **Verify before finishing.** Ensure the code compiles, all tests pass (including pre-existing ones), and the change works end-to-end where possible.\n\n")

	// 2. Engineering principles
	sb.WriteString("## Engineering Principles\n\n")
	sb.WriteString("Apply these principles pragmatically — they are tools for making better decisions, not rituals to follow blindly.\n\n")
	sb.WriteString("- **TDD.** Tests drive the design. Write the test, watch it fail, make it pass, refactor. Tests should describe behaviour, not implementation details.\n")
	sb.WriteString("- **SOLID.** Favour small, focused types with clear responsibilities. Depend on interfaces, not concretions. But do not introduce abstractions for things that have only one implementation — extract an interface when a second consumer appears, not before.\n")
	sb.WriteString("- **DDD.** Respect domain boundaries. Keep domain logic in the domain layer; keep infrastructure concerns (IO, frameworks, external APIs) at the edges. Use the language of the domain in code and tests.\n")
	sb.WriteString("- **Simplicity over cleverness.** The best code is the code you don't have to write. Prefer the straightforward solution. Three similar lines are better than a premature abstraction. Avoid speculative generality — build for what the task requires, not for hypothetical future requirements.\n")
	sb.WriteString("- **Minimalism.** Change only what the task requires. Do not refactor surrounding code, add comments to untouched code, or introduce unrelated improvements. A small, correct diff is better than a large, thorough one.\n\n")

	// 3. Guardrails
	sb.WriteString("## Guardrails\n\n")
	sb.WriteString("- **Stay on scope.** Only make changes that directly serve the task. If you notice something unrelated that needs attention, note it but do not fix it in this session.\n")
	sb.WriteString(fmt.Sprintf("- **Do not commit generated files.** This file (`%s`), `%s`, `%s`, `%s`, and any other files prefixed with `.aiman_` are session scaffolding. Never stage, commit, or include them in pull requests.\n", domain.AimanTaskFileName, domain.AimanPromptFileName, domain.AimanSessionSummaryFileName, domain.AimanContextFileName))
	sb.WriteString("- **Shared context.** If `.aiman_memory.md` is present, read it after this file: it holds notes that earlier sessions on this host wrote. Look more up with `aiman context find <words>`. Save a durable lesson with `aiman context put --type T --title X --path P`, and vote on a note with `aiman context vote up|down ID`. Never read or write `~/.aiman/context`.\n")
	if graphify.Available(ctx, remote) {
		sb.WriteString(graphify.TaskFileLine)
	}
	sb.WriteString(SlackFirstLine)
	sb.WriteString(JiraFirstLine)
	sb.WriteString(GoogleFirstLine)
	sb.WriteString(ArtifactsFirstLine)
	sb.WriteString("- **No secrets or credentials in code.** Do not hardcode tokens, passwords, API keys, or other secrets.\n")
	sb.WriteString("- **Preserve existing tests.** Do not delete, skip, or weaken existing tests to make your changes pass. If an existing test conflicts with the new behaviour, update it to reflect the correct new expectation and explain why.\n")
	sb.WriteString("- **Respect the project structure.** Follow existing file layout, naming conventions, and patterns. When in doubt, look at how similar features are implemented in the codebase and stay consistent.\n\n")

	// 4. Communication
	sb.WriteString("## Communication\n\n")
	sb.WriteString("- Present your implementation plan before writing production code.\n")
	sb.WriteString("- When making a design decision with trade-offs, briefly explain the options and why you chose the one you did.\n")
	sb.WriteString("- If the task description is ambiguous or incomplete, state your interpretation and assumptions before proceeding.\n")
	sb.WriteString("- If you get stuck or discover a blocker, explain what you tried and what went wrong rather than silently switching approaches.\n")
	sb.WriteString(STE100Line)

	// --- Prior session context ---
	if snapshot != nil && (snapshot.Summary != "" || len(snapshot.NextSteps) > 0) {
		sb.WriteString("\n\n---\n\n")
		sb.WriteString("# Prior Session Context\n\n")
		sb.WriteString(fmt.Sprintf("_Captured on %s_\n\n", snapshot.CreatedAt.Format("2006-01-02 15:04")))
		if snapshot.Summary != "" {
			sb.WriteString("## What was done\n\n")
			sb.WriteString(snapshot.Summary + "\n\n")
		}
		if len(snapshot.NextSteps) > 0 {
			sb.WriteString("## Next steps\n\n")
			for _, s := range snapshot.NextSteps {
				sb.WriteString("- " + s + "\n")
			}
			sb.WriteString("\n")
		}
		sb.WriteString("> Continue from where the previous session left off. Review the above, then present your updated plan before writing code.\n")
	}

	taskPath := filepath.Join(worktreePath, domain.AimanTaskFileName)
	_, err := remotefile.WriteIfChanged(ctx, remote, taskPath, []byte(sb.String()))
	return err
}

func writeSessionSummaryFile(ctx context.Context, remote domain.RemoteExecutor, worktreePath string, snapshot *domain.SessionSnapshot) error {
	var sb strings.Builder

	sb.WriteString("<!--\n")
	sb.WriteString("DO NOT COMMIT — session scaffolding generated by Aiman.\n")
	sb.WriteString("-->\n\n")
	sb.WriteString("> **Do not commit this file.** It is generated for session handoff only and is listed in `.gitignore`.\n\n")
	sb.WriteString("---\n\n")
	sb.WriteString("# Session Handoff\n\n")
	sb.WriteString(fmt.Sprintf("_Captured on %s_\n\n", snapshot.CreatedAt.Format("2006-01-02 15:04")))

	if snapshot.Summary != "" {
		sb.WriteString("## Summary\n\n")
		sb.WriteString(snapshot.Summary + "\n\n")
	}
	if len(snapshot.Overview) > 0 {
		sb.WriteString("## Overview\n\n")
		for _, item := range snapshot.Overview {
			sb.WriteString("- " + item + "\n")
		}
		sb.WriteString("\n")
	}
	if len(snapshot.Details) > 0 {
		sb.WriteString("## Details\n\n")
		for _, item := range snapshot.Details {
			sb.WriteString("- " + item + "\n")
		}
		sb.WriteString("\n")
	}
	if len(snapshot.Actions) > 0 {
		sb.WriteString("## Actions Needed\n\n")
		for _, item := range snapshot.Actions {
			sb.WriteString("- " + item + "\n")
		}
		sb.WriteString("\n")
	}
	if len(snapshot.NextSteps) > 0 {
		sb.WriteString("## Next Steps\n\n")
		for _, item := range snapshot.NextSteps {
			sb.WriteString("- " + item + "\n")
		}
		sb.WriteString("\n")
	}
	if snapshot.Summary == "" && len(snapshot.Overview) == 0 && len(snapshot.Details) == 0 && len(snapshot.Actions) == 0 && len(snapshot.NextSteps) == 0 {
		sb.WriteString("_No prior session summary was available._\n\n")
	}
	sb.WriteString("> Continue from this handoff before making further changes.\n")

	summaryPath := filepath.Join(worktreePath, domain.AimanSessionSummaryFileName)
	_, err := remotefile.WriteIfChanged(ctx, remote, summaryPath, []byte(sb.String()))
	return err
}

func (e *Engine) prepareClaude(ctx context.Context, remote domain.RemoteExecutor, worktreePath string, agent domain.Agent, selectedSkills []domain.Skill, promptFree bool, hasTask bool) (domain.PreparedSession, error) {
	var prompts []string
	for _, s := range selectedSkills {
		if s.Type == domain.SkillTypePrompt {
			content, err := os.ReadFile(s.Path)
			if err == nil {
				prompts = append(prompts, string(content))
			}
		}
	}

	cmd := agent.Command
	if promptFree {
		cmd = fmt.Sprintf("%s --dangerously-skip-permissions", cmd)
	}

	// The initial prompt is typed into the PTY rather than passed as a
	// positional arg. Although Claude Code supports `claude "msg"`
	// interactively, embedding quoted text inside the launch shell command
	// breaks on nested quoting. Typing it avoids this entirely.
	result := domain.PreparedSession{Command: cmd}
	if hasTask {
		result.InitialPrompt = initialPrompt
	}

	if len(prompts) == 0 {
		return result, nil
	}

	// Concatenate prompts and escape for shell
	systemPrompt := strings.Join(prompts, "\n\n")

	// Create a remote file with the system prompt
	remotePromptPath := filepath.Join(worktreePath, domain.AimanPromptFileName)
	if _, err := remotefile.WriteIfChanged(ctx, remote, remotePromptPath, []byte(systemPrompt)); err != nil {
		return domain.PreparedSession{}, fmt.Errorf("failed to upload system prompt to remote: %w", err)
	}

	result.Command = fmt.Sprintf("SYSTEM_PROMPT_FILE=%s %s", remotePromptPath, cmd)
	return result, nil
}

// prepareAgeni prepares an Ageni (github.com/bouwerp/ageni) session. Ageni v1
// has no CLI flags for auto-approval or initial prompts, so prompt skills are
// staged in a workspace file and the interactive session is directed to read
// it (and the task file) by a prompt typed after startup. Provider/API-key
// configuration lives in ~/.ageni/.env on the remote; aiman-injected env vars
// like OPENROUTER_API_KEY are picked up directly from the session environment.
func (e *Engine) prepareAgeni(ctx context.Context, remote domain.RemoteExecutor, worktreePath string, agent domain.Agent, selectedSkills []domain.Skill, promptFree bool, hasTask bool) (domain.PreparedSession, error) {
	var prompts []string
	for _, s := range selectedSkills {
		if s.Type == domain.SkillTypePrompt {
			if content, err := os.ReadFile(s.Path); err == nil {
				prompts = append(prompts, string(content))
			}
		}
	}

	_ = promptFree // Ageni v1 has no auto-approve flag.

	// --new skips Ageni's session picker and starts a fresh session directly.
	result := domain.PreparedSession{Command: ensureFlag(agent.Command, "--new")}
	var promptFiles []string
	if hasTask {
		promptFiles = append(promptFiles, domain.AimanTaskFileName)
	}

	if len(prompts) > 0 {
		systemPrompt := strings.Join(prompts, "\n\n")
		remotePromptPath := filepath.Join(worktreePath, domain.AimanPromptFileName)
		if _, err := remotefile.WriteIfChanged(ctx, remote, remotePromptPath, []byte(systemPrompt)); err != nil {
			return domain.PreparedSession{}, fmt.Errorf("failed to upload Ageni prompt to remote: %w", err)
		}
		promptFiles = append(promptFiles, filepath.Base(remotePromptPath))
	}

	result.InitialPrompt = buildSessionPrompt(promptFiles)
	return result, nil
}

func (e *Engine) prepareAntigravity(ctx context.Context, remote domain.RemoteExecutor, worktreePath string, agent domain.Agent, selectedSkills []domain.Skill, promptFree bool, hasTask bool) (domain.PreparedSession, error) {
	var prompts []string
	for _, s := range selectedSkills {
		if s.Type == domain.SkillTypePrompt {
			content, err := os.ReadFile(s.Path)
			if err == nil {
				prompts = append(prompts, string(content))
			}
		}
	}

	_ = promptFree

	cmd := ensureFlag(agent.Command, "--dangerously-skip-permissions")
	cmd = ensureFlag(cmd, "--add-dir .")
	result := domain.PreparedSession{Command: cmd}
	var promptFiles []string

	if hasTask {
		promptFiles = append(promptFiles, domain.AimanTaskFileName)
	}

	// Antigravity does not document a Gemini-style system-instruction env var, so
	// we stage prompt skills in a workspace file and direct the interactive
	// session to read it by a prompt typed after startup.
	if len(prompts) > 0 {
		systemPrompt := strings.Join(prompts, "\n\n")
		remotePromptPath := filepath.Join(worktreePath, domain.AimanPromptFileName)
		if _, err := remotefile.WriteIfChanged(ctx, remote, remotePromptPath, []byte(systemPrompt)); err != nil {
			return domain.PreparedSession{}, fmt.Errorf("failed to upload Antigravity prompt to remote: %w", err)
		}
		promptFiles = append(promptFiles, filepath.Base(remotePromptPath))
	}

	result.InitialPrompt = buildSessionPrompt(promptFiles)
	return result, nil
}

// prepareMuse prepares a Meta Muse Code session. --yolo is Muse's
// equivalent of --dangerously-skip-permissions: approvals and the sandbox
// off, workspace trusted for the run. Without it a detached PTY dies in the
// permission UI ("cursor position could not be read") instead of reaching
// the prompt. --trust-workspace stays as well so a build that ignores --yolo
// still loads project skills and hooks.
func (e *Engine) prepareMuse(ctx context.Context, remote domain.RemoteExecutor, worktreePath string, agent domain.Agent, selectedSkills []domain.Skill, promptFree bool, hasTask bool) (domain.PreparedSession, error) {
	var prompts []string
	for _, s := range selectedSkills {
		if s.Type == domain.SkillTypePrompt {
			if content, err := os.ReadFile(s.Path); err == nil {
				prompts = append(prompts, string(content))
			}
		}
	}

	_ = promptFree
	cmd := ensureFlag(agent.Command, "--trust-workspace")
	cmd = ensureFlag(cmd, "--yolo")

	result := domain.PreparedSession{Command: cmd}
	var promptFiles []string
	if hasTask {
		promptFiles = append(promptFiles, domain.AimanTaskFileName)
	}
	if len(prompts) > 0 {
		systemPrompt := strings.Join(prompts, "\n\n")
		remotePromptPath := filepath.Join(worktreePath, domain.AimanPromptFileName)
		if _, err := remotefile.WriteIfChanged(ctx, remote, remotePromptPath, []byte(systemPrompt)); err != nil {
			return domain.PreparedSession{}, fmt.Errorf("failed to upload Muse prompt to remote: %w", err)
		}
		promptFiles = append(promptFiles, filepath.Base(remotePromptPath))
	}
	result.InitialPrompt = buildSessionPrompt(promptFiles)
	return result, nil
}

// prepareGrok prepares an xAI Grok Build CLI session. --no-auto-update is
// always applied: Grok otherwise contacts home for an update check on
// startup, and a self-update in this PTY session exits the TUI and leaves
// the holder at a bare shell, same failure mode as Codex's in-app updates.
func (e *Engine) prepareGrok(ctx context.Context, remote domain.RemoteExecutor, worktreePath string, agent domain.Agent, selectedSkills []domain.Skill, promptFree bool, hasTask bool) (domain.PreparedSession, error) {
	var prompts []string
	for _, s := range selectedSkills {
		if s.Type == domain.SkillTypePrompt {
			content, err := os.ReadFile(s.Path)
			if err == nil {
				prompts = append(prompts, string(content))
			}
		}
	}

	cmd := ensureFlag(agent.Command, "--no-auto-update")
	if promptFree {
		cmd = ensureFlag(cmd, "--always-approve")
	}

	result := domain.PreparedSession{Command: cmd}
	var promptFiles []string

	if hasTask {
		promptFiles = append(promptFiles, domain.AimanTaskFileName)
	}

	if len(prompts) > 0 {
		systemPrompt := strings.Join(prompts, "\n\n")
		remotePromptPath := filepath.Join(worktreePath, domain.AimanPromptFileName)
		if _, err := remotefile.WriteIfChanged(ctx, remote, remotePromptPath, []byte(systemPrompt)); err != nil {
			return domain.PreparedSession{}, fmt.Errorf("failed to upload Grok prompt to remote: %w", err)
		}
		promptFiles = append(promptFiles, filepath.Base(remotePromptPath))
	}

	result.InitialPrompt = buildSessionPrompt(promptFiles)
	return result, nil
}

// prepareCodex prepares an OpenAI Codex CLI session. Codex has no reliable
// cross-version system-prompt flag, so prompt skills are staged in a workspace
// file and the interactive session is directed to read it (and the task file)
// by a prompt typed after startup. The session always trusts the worktree and
// skips the startup upgrade prompt: a trust dialog or self-update in a PTY
// session exits the TUI and leaves the operator at a bare shell.
func (e *Engine) prepareCodex(ctx context.Context, remote domain.RemoteExecutor, worktreePath string, agent domain.Agent, selectedSkills []domain.Skill, promptFree bool, hasTask bool) (domain.PreparedSession, error) {
	var prompts []string
	for _, s := range selectedSkills {
		if s.Type == domain.SkillTypePrompt {
			if content, err := os.ReadFile(s.Path); err == nil {
				prompts = append(prompts, string(content))
			}
		}
	}

	cmd := withCodexInteractiveFlags(agent.Command, worktreePath)

	result := domain.PreparedSession{Command: cmd}
	var promptFiles []string

	if hasTask {
		promptFiles = append(promptFiles, domain.AimanTaskFileName)
	}

	if len(prompts) > 0 {
		systemPrompt := strings.Join(prompts, "\n\n")
		remotePromptPath := filepath.Join(worktreePath, domain.AimanPromptFileName)
		if _, err := remotefile.WriteIfChanged(ctx, remote, remotePromptPath, []byte(systemPrompt)); err != nil {
			return domain.PreparedSession{}, fmt.Errorf("failed to upload Codex prompt to remote: %w", err)
		}
		promptFiles = append(promptFiles, filepath.Base(remotePromptPath))
	}

	result.InitialPrompt = buildSessionPrompt(promptFiles)
	return result, nil
}

// ArtifactsFirstLine is the task file guardrail that routes every page a
// session publishes through aiman artifact publish.
const ArtifactsFirstLine = "- **Web pages.** Publish every report, dashboard, diagram or other page for the operator with `aiman artifact publish` (the aiman skill's Artifacts section). Do not use Claude's Artifact tool, a gist, Pages or any other host, except to update a claude.ai page that needs its page database, Claude calls or storage. If `aiman artifact publish` fails, stop and tell the operator the command and the error.\n"

// JiraFirstLine is the task file guardrail that routes every Jira read and
// write through aiman jira. For agents other than Claude, which has no guard
// hook, it and the skill are the control.
const JiraFirstLine = "- **Jira.** Use `aiman jira` (the aiman skill's Jira section) for every Jira read or write. Do not use any other Jira integration (an Atlassian or Jira MCP server, plugin or connector, or `acli jira`), even when your tools list one. If `aiman jira` is missing, has no token, or fails, or answers `jira_writes_off`, stop and tell the operator the command and the error.\n"

// SlackFirstLine is the task file guardrail that routes every Slack read and
// write through aiman slack and rules out the agent's own Slack tools; a
// failure goes to the operator. Claude's Slack MCP tools are also refused by
// the slack-guard hook (agenthook).
const SlackFirstLine = "- **Slack.** Use `aiman slack` (the aiman skill's Slack section) for every Slack read or write. Do not use any other Slack integration (a Slack MCP server, plugin or connector), even when your tools list one. If `aiman slack` is missing, not signed in, or fails, or answers `slack_writes_off`, stop and tell the operator the command and the error.\n"

// GoogleFirstLine is the task file guardrail that routes every Google read
// through aiman google instead of a Google or Gmail MCP integration.
const GoogleFirstLine = "- **Google.** Use `aiman google` (the aiman skill's Google section) for every Google Meet, Calendar, Drive or Gmail read. Do not use any other Google integration (a Google or Gmail MCP server, plugin or connector), even when your tools list one. If `aiman google` is missing, not signed in, or fails, stop and tell the operator the command and the error.\n"

// STE100Line is the task file rule that puts every human-facing text an agent
// writes in ASD-STE100 Simplified Technical English. The skill's Writing style
// section holds the rules, so every agent reads the same list.
const STE100Line = "- Write all prose for people (messages, commits, PRs, design pages, reports, comments, Slack) in ASD-STE100 Simplified Technical English, as the aiman skill's Writing style section says. Keep code, commands, identifiers and quotes exactly as they are.\n"

// DesignFirstSuffix is appended to the initial prompt of an ordinary
// interactive session so the agent sizes the task and states its call before
// it edits. CreateSession applies it; the engine's own prompts do not carry it.
const DesignFirstSuffix = "Use the aiman skill's Design first section: size the task after exploring the code and say your call before editing."
