package agent

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/bouwerp/aiman/internal/domain"
)

// knownAgents defines the agents we know how to scan for.
var knownAgents = []domain.Agent{
	{
		Name:        "Claude Code",
		Command:     "claude",
		Description: "Anthropic's Claude Code CLI",
	},
	{
		Name:        "Antigravity CLI",
		Command:     "agy",
		Description: "Google's Antigravity CLI",
	},
	{
		Name:        "Grok Build CLI",
		Command:     "grok",
		Description: "xAI's Grok Build CLI",
	},
	{
		Name:        "Codex CLI",
		Command:     "codex",
		Description: "OpenAI Codex CLI",
	},
	{
		Name:        "Kilo Code",
		Command:     "kilo",
		Description: "Kilo Code CLI (kilo.ai)",
	},
	{
		Name:        "GitHub Copilot CLI",
		Command:     "copilot",
		Description: "GitHub Copilot in the CLI",
	},
	{
		Name:        "Cursor",
		Command:     "cursor-agent",
		Description: "Cursor AI Code Editor CLI",
	},
	{
		Name:        "Pi",
		Command:     "pi",
		Description: "Pi coding agent (pi.dev)",
	},
	{
		Name:        "Muse Code",
		Command:     "muse",
		Description: "Meta Muse Code CLI",
	},
	{
		Name:        "Deep Code",
		Command:     "deepcode",
		Description: "DeepSeek Deep Code CLI (@vegamo/deepcode-cli)",
	},
	{
		Name:        "Qwen Code",
		Command:     "qwen",
		Description: "Qwen Code CLI (@qwen-code/qwen-code)",
	},
	{
		Name:        "OpenCode",
		Command:     "opencode",
		Description: "OpenCode 2 CLI (@opencode/cli)",
	},
	{
		Name:        "FreeHand",
		Command:     "freehand",
		Description: "FreeHand coding agent (freehand-ai)",
	},
	{
		Name:        "Ageni",
		Command:     "ageni",
		Description: "Ageni multi-provider coding agent (github.com/bouwerp/ageni)",
	},
}

// KnownAgents returns every agent aiman knows how to install and drive, as a copy callers
// can freely modify. Used for defaults lists and anywhere a host scan is not possible.
func KnownAgents() []domain.Agent {
	out := make([]domain.Agent, len(knownAgents))
	copy(out, knownAgents)
	return out
}

// FindKnown resolves a persisted domain.Session.AgentName back into a runnable
// domain.Agent (with its launch Command) without a remote scan. Used to
// restart/resume a session whose agent identity is already known instead of
// forcing the user through the agent picker again.
func FindKnown(name string) (domain.Agent, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return domain.Agent{}, false
	}
	for _, a := range knownAgents {
		if a.Name == name || a.Command == name {
			return a, true
		}
	}
	return domain.Agent{}, false
}

// Executor defines the interface for executing remote commands.
type Executor interface {
	Execute(ctx context.Context, cmd string) (string, error)
}

// Scanner scans for available agents on a remote server.
type Scanner struct {
	executor Executor
}

// NewScanner creates a new agent scanner.
func NewScanner(executor Executor) *Scanner {
	return &Scanner{
		executor: executor,
	}
}

// ScanAgents checks which agents are available on the remote server.
// It returns a list of agents that have their binaries in PATH.
func (s *Scanner) ScanAgents(ctx context.Context) ([]domain.Agent, error) {
	// Fast-fail if the remote host is completely unreachable or offline.
	// This prevents hanging for several minutes as every agent command check times out.
	if _, err := s.executor.Execute(ctx, "echo 1"); err != nil {
		return nil, fmt.Errorf("remote host is unreachable: %w", err)
	}

	var available []domain.Agent

	for _, agent := range knownAgents {
		found := false
		baseCmd := strings.Split(agent.Command, " ")[0]
		found = s.commandExists(ctx, baseCmd)

		if found {
			found = s.verifyAgent(ctx, agent)
		}

		// Only OpenCode 2 is driven; a v1 binary on PATH is not offered.
		if found && agent.Command == "opencode" {
			found = s.opencodeIsV2(ctx)
		}

		// Special fallbacks for Claude Code
		if !found && agent.Name == "Claude Code" {
			fallbacks := []string{"claude-code", "claude"}
			for _, fb := range fallbacks {
				if fb == agent.Command {
					continue
				}
				if s.commandExists(ctx, fb) {
					agent.Command = fb
					found = true
				}
				if found {
					break
				}
			}
		}

		// Special fallbacks for Grok Build CLI
		if !found && agent.Name == "Grok Build CLI" {
			fallbacks := []string{"grok-build", "grok"}
			for _, fb := range fallbacks {
				if fb == agent.Command {
					continue
				}
				if s.commandExists(ctx, fb) {
					agent.Command = fb
					found = true
				}
				if found {
					break
				}
			}
		}

		// Special fallbacks for Cursor
		if !found && agent.Name == "Cursor" {
			fallbacks := []string{"cursor-agent", "cursor-tui", "cursor"}
			for _, fb := range fallbacks {
				if fb == agent.Command {
					continue
				}
				if s.commandExists(ctx, fb) {
					agent.Command = fb
					found = true
				}
				if found {
					break
				}
			}
		}

		// Support both Kilo CLI binary names.
		if !found && agent.Name == "Kilo Code" {
			fallbacks := []string{"kilo", "kilocode"}
			for _, fb := range fallbacks {
				if fb == agent.Command {
					continue
				}
				if s.commandExists(ctx, fb) {
					agent.Command = fb
					found = true
				}
				if found {
					break
				}
			}
		}

		// Support both standalone Copilot CLI (`copilot`) and the gh extension (`gh copilot`).
		if !found && strings.Contains(strings.ToLower(agent.Name), "copilot") {
			candidates := []domain.Agent{
				{Name: agent.Name, Command: "copilot", Description: agent.Description},
				{Name: agent.Name, Command: "gh copilot", Description: agent.Description},
				{Name: agent.Name, Command: "ghcs", Description: agent.Description},
				{Name: agent.Name, Command: "github-copilot-cli", Description: agent.Description},
			}
			for _, cand := range candidates {
				base := strings.Split(cand.Command, " ")[0]
				if !s.commandExists(ctx, base) {
					continue
				}
				// Keep copilot detection permissive to avoid false negatives due to
				// shell/profile/auth differences on remote hosts.
				if strings.Contains(cand.Command, " ") && !s.verifyAgent(ctx, cand) {
					continue
				}
				agent.Command = cand.Command
				found = true
				break
			}
			// Last resort: if gh exists, expose gh copilot as an option even when
			// strict checks fail (helps when remote gh copilot help exits non-zero).
			if !found && s.commandExists(ctx, "gh") {
				agent.Command = "gh copilot"
				found = true
			}
		}

		if found {
			available = append(available, agent)
		}
	}

	return available, nil
}

// opencodeIsV2 runs `opencode --version` the way commandExists probes a
// command (any of its shells) and accepts major 2 or more.
func (s *Scanner) opencodeIsV2(ctx context.Context) bool {
	for _, c := range s.shellProbes("opencode --version 2>&1") {
		if out, err := s.executor.Execute(ctx, c); err == nil && OpenCodeMajor(out) >= 2 {
			return true
		}
	}
	return false
}

// Installed reports whether command resolves on the scanned host, looking in
// the login shells and the usual per-user bin directories.
func (s *Scanner) Installed(ctx context.Context, command string) bool {
	return s.commandExists(ctx, command)
}

const scanPathSuffix = "$HOME/.local/bin:$HOME/.kilo/bin:$HOME/.npm-global/bin:$HOME/bin:$HOME/.bun/bin:$HOME/.local/share/pnpm:$HOME/.pnpm:$HOME/.yarn/bin:$HOME/.cargo/bin:$HOME/go/bin:/usr/local/go/bin:/usr/local/bin:/opt/homebrew/bin"

// shellProbes wraps one shell command in each environment commandExists tries.
// The command must hold no single quote.
func (s *Scanner) shellProbes(body string) []string {
	return []string{
		body,
		fmt.Sprintf("bash -lc '%s'", body),
		fmt.Sprintf("zsh -lc '%s'", body),
		fmt.Sprintf("PATH=\"$PATH:%s\" %s", scanPathSuffix, body),
		fmt.Sprintf("bash -lc 'export PATH=\"$PATH:%s\"; %s'", scanPathSuffix, body),
	}
}

func (s *Scanner) commandExists(ctx context.Context, cmd string) bool {
	checks := s.shellProbes(fmt.Sprintf("command -v %s >/dev/null 2>&1", cmd))
	for _, c := range checks {
		if _, err := s.executor.Execute(ctx, c); err == nil {
			return true
		}
	}
	return false
}

func (s *Scanner) verifyAgent(ctx context.Context, agent domain.Agent) bool {
	// For simple binaries, existence is enough.
	if !strings.Contains(agent.Command, " ") {
		return true
	}

	// gh copilot needs extension verification, and --version is not reliable.
	if agent.Command == "gh copilot" {
		checks := []string{
			"gh help copilot >/dev/null 2>&1",
			"gh copilot -h >/dev/null 2>&1",
			"gh copilot --help >/dev/null 2>&1",
			"bash -lc 'gh help copilot >/dev/null 2>&1'",
			"bash -lc 'gh copilot -h >/dev/null 2>&1'",
			"bash -lc 'gh copilot --help >/dev/null 2>&1'",
			"gh extension list 2>/dev/null | grep -Eq 'github/gh-copilot|\\bcopilot\\b'",
			"bash -lc 'gh extension list 2>/dev/null | grep -Eq \"github/gh-copilot|\\\\bcopilot\\\\b\"'",
		}
		for _, c := range checks {
			if _, err := s.executor.Execute(ctx, c); err == nil {
				return true
			}
		}
		return false
	}

	// Generic multi-word fallback.
	checks := []string{
		fmt.Sprintf("%s --help >/dev/null 2>&1", agent.Command),
		fmt.Sprintf("bash -lc '%s --help >/dev/null 2>&1'", agent.Command),
	}
	for _, c := range checks {
		if _, err := s.executor.Execute(ctx, c); err == nil {
			return true
		}
	}
	return false
}

// ScanAgentsMsg is a bubbletea message containing the scan results.
type ScanAgentsMsg struct {
	Agents []domain.Agent
	Err    error
}

// ScanCmd returns a bubbletea command that performs the agent scan.
func ScanCmd(scanner domain.AgentScanner) func() tea.Msg {
	return func() tea.Msg {
		ctx := context.Background()
		agents, err := scanner.ScanAgents(ctx)
		return ScanAgentsMsg{
			Agents: agents,
			Err:    err,
		}
	}
}
