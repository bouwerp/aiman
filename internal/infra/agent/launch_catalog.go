package agent

import "strings"

// LaunchCatalog is the model and reasoning-effort values one agent CLI (or
// its API) documents. Empty Efforts means the CLI has no effort control.
type LaunchCatalog struct {
	Models       []string
	Efforts      []string
	EffortFlag   string // e.g. --effort, --reasoning-effort, --thinking
	EffortConfig string // Codex: model_reasoning_effort via -c
	// ModelEnv and EffortEnv are shell assignments for CLIs that reject
	// unknown flags. Deep Code reads DEEPCODE_MODEL and DEEPCODE_REASONING_EFFORT.
	ModelEnv  string
	EffortEnv string
	// Cheap is the low-cost model for helper sessions such as the handover
	// child. Empty means the CLI's default model.
	Cheap string
}

// SupportsEffort reports whether the CLI exposes a reasoning-effort control.
func (c LaunchCatalog) SupportsEffort() bool {
	return len(c.Efforts) > 0
}

// CommandBase is the first token of an agent command, lowercased.
func CommandBase(command string) string {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(command)))
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// LaunchCatalogFor returns the CLI-provided model and effort lists for a
// binary name (claude, grok, agy, …). Unknown binaries have no lists.
func LaunchCatalogFor(base string) LaunchCatalog {
	switch strings.ToLower(strings.TrimSpace(base)) {
	case "claude", "claude-code":
		return claudeCatalog
	case "grok", "grok-build":
		return grokCatalog
	case "agy":
		return agyCatalog
	case "codex":
		return codexCatalog
	case "kilo", "kilocode":
		return kiloCatalog
	case "copilot":
		return copilotCatalog
	case "cursor-agent":
		return cursorCatalog
	case "pi":
		return piCatalog
	case "muse":
		return museCatalog
	case "deepcode":
		return deepcodeCatalog
	case "qwen":
		return qwenCatalog
	case "opencode":
		return opencodeCatalog
	case "freehand":
		return freehandCatalog
	default:
		return LaunchCatalog{}
	}
}

// claude --help / code.claude.com model-config aliases and --effort values,
// then versioned ids Claude Code has used. Claude has no listing command:
// serve adds the ids a host's transcripts used (agents.models).
var claudeCatalog = LaunchCatalog{
	Models: []string{
		"sonnet", "opus", "haiku", "fable", "best", "opusplan",
		"sonnet[1m]", "opus[1m]",
		"claude-fable-5-2", "claude-opus-5-5", "claude-sonnet-5-5", "claude-mythos-5-2",
	},
	Efforts:    []string{"low", "medium", "high", "xhigh", "max"},
	EffortFlag: "--effort",
	Cheap:      "haiku",
}

// `grok models` and grok --help --reasoning-effort (alias --effort). A host
// lists its own (modelListers); this is the fallback.
var grokCatalog = LaunchCatalog{
	Models:     []string{"grok-4.7", "grok-4.7-build-fast", "grok-4.6", "grok-4.5"},
	Efforts:    []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"},
	EffortFlag: "--reasoning-effort",
}

// `agy models` and agy --help --effort. A host lists its own
// (modelListers); this is the fallback.
var agyCatalog = LaunchCatalog{
	Models: []string{
		"gemini-3.8-flash-high", "gemini-3.8-flash-medium", "gemini-3.8-flash-low",
		"claude-sonnet-4-6", "claude-opus-4-6-thinking", "gpt-oss-120b-medium",
	},
	Efforts:    []string{"low", "medium", "high"},
	EffortFlag: "--effort",
	Cheap:      "gemini-3.8-flash-low",
}

// Codex --model (the listed models of `codex debug models`; a host lists its
// own, see modelListers) plus -c model_reasoning_effort.
var codexCatalog = LaunchCatalog{
	Models: []string{
		"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-terra", "gpt-6.1-sol",
		"gpt-6-astra", "gpt-6-sol", "gpt-6-luna",
		"gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna",
	},
	Efforts:      []string{"minimal", "low", "medium", "high", "xhigh", "max", "ultra"},
	EffortConfig: "model_reasoning_effort",
	// Must be an id `codex debug models` lists. Launching a retired id draws a
	// blocking "no longer available" notice (UpdateDialogs).
	Cheap: "gpt-6-luna",
}

// kilo models: provider/model IDs from `kilo models`. --variant is reasoning effort.
var kiloCatalog = LaunchCatalog{
	Models: []string{
		"kilo/auto",
		"kilo/minimax-m2.1",
		"anthropic/claude-sonnet-4-6",
		"anthropic/claude-opus-4-6",
		"google/gemini-3.1-pro",
		"openai/gpt-5.2",
		"xai/grok-4.5",
	},
	Efforts:    []string{"minimal", "low", "medium", "high", "max"},
	EffortFlag: "--variant",
}

// copilot --model examples / GitHub Copilot CLI model IDs and --effort choices.
var copilotCatalog = LaunchCatalog{
	Models: []string{
		"auto",
		"gpt-5-mini", "gpt-5.3-codex", "gpt-5.4", "gpt-5.4-mini", "gpt-5.5",
		"gpt-5.6-luna", "gpt-5.6-sol", "gpt-5.6-terra",
		"claude-fable-5", "claude-haiku-4.5", "claude-opus-4.5", "claude-opus-4.6",
		"claude-opus-4.7", "claude-opus-4.8", "claude-opus-5",
		"claude-sonnet-4.5", "claude-sonnet-4.6", "claude-sonnet-5",
		"gemini-3.1-pro", "gemini-3.5-flash", "gemini-3.6-flash", "gemini-3.7-flash",
		"grok-4.5", "grok-4.6", "kimi-k2.7-code", "kimi-k3",
	},
	Efforts:    []string{"none", "low", "medium", "high", "xhigh", "max"},
	EffortFlag: "--effort",
	Cheap:      "gpt-5-mini",
}

// cursor-agent --list-models. Effort is encoded in the model id, not a flag.
var cursorCatalog = LaunchCatalog{
	Models: cursorModels,
}

// muse --model and --reasoning-effort (Meta Muse Code). ultra maps to the
// provider's highest tier; the Meta provider rejects none.
var museCatalog = LaunchCatalog{
	Models: []string{
		"muse-spark-1.2",
		"muse-spark-1.3",
		"muse-spark-1.3-contributor",
	},
	Efforts:    []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"},
	EffortFlag: "--reasoning-effort",
}

// qwen --model and opencode --model take a model id and have no effort
// control. The ids come from the host's own configuration, so no list is
// built in.
var qwenCatalog = LaunchCatalog{}

var opencodeCatalog = LaunchCatalog{}

// Deep Code documents these model ids. deepseek-flash is the CLI default.
// Reasoning effort is DEEPCODE_REASONING_EFFORT (low, high, max). The binary
// accepts no --model or --reasoning-effort flag.
var deepcodeCatalog = LaunchCatalog{
	Models: []string{
		"deepseek-flash",
		"deepseek-v4-pro",
		"deepseek-v4-flash",
		"deepseek-v4-flash-vision-exp",
	},
	Efforts:   []string{"low", "high", "max"},
	ModelEnv:  "DEEPCODE_MODEL",
	EffortEnv: "DEEPCODE_REASONING_EFFORT",
}

// pi 1.4 --model examples from `pi --help` plus google IDs from `pi --list-models`.
// --model also takes "provider/id:<thinking>"; --thinking wins over that suffix.
// Effort is --thinking.
var piCatalog = LaunchCatalog{
	Models: []string{
		"openai/gpt-4o",
		"openai/gpt-4o-mini",
		"sonnet",
		"google/gemini-2.5-pro",
		"google/gemini-2.5-flash",
		"google/gemini-3-flash-preview",
		"google/gemini-3.1-pro-preview",
	},
	Efforts:    []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"},
	EffortFlag: "--thinking",
}

// freehand takes --model and --effort like Claude Code; its default is the
// first model.
var freehandCatalog = LaunchCatalog{
	Models:     []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-fable-5-2"},
	Cheap:      "claude-sonnet-5-5",
	Efforts:    []string{"low", "medium", "high", "xhigh", "max"},
	EffortFlag: "--effort",
}
