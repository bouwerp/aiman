package localmodels

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"

	"github.com/bouwerp/aiman/internal/infra/config"
)

// Options configures Apply.
type Options struct {
	Home     string
	Discover func(ctx context.Context, m config.LocalModel) ([]config.LocalModelEntry, error) // nil = HTTP discovery
	Log      func(format string, args ...any)
}

// Result is what Apply wrote and what it could not.
type Result struct {
	Pi, OpenCode []string    // provider keys written
	Qwen         []QwenEntry // entries to place in ~/.qwen/settings.json (P2 writes them)
	Conflicts    []string    // human lines, also logged
	Unavailable  []string    // block names whose discovery failed with no last good list
	// Changed is true when Apply rewrote the Pi or OpenCode file.
	Changed bool
}

// block is one usable config block with its resolved models.
type block struct {
	cfg    config.LocalModel
	models []config.LocalModelEntry
}

// Apply writes blocks into Pi's models.json and OpenCode's providers.json,
// and returns the Qwen entries. Only aiman-<name> keys are written or
// removed. A block whose discovery fails uses the ledger's last good list;
// with none it is Unavailable and nothing of it is written or removed.
func Apply(ctx context.Context, blocks []config.LocalModel, opts Options) (Result, error) {
	logf := opts.Log
	if logf == nil {
		logf = log.Printf
	}
	discover := opts.Discover
	if discover == nil {
		discover = Discover
	}
	var res Result
	ledger, err := LoadLedger(opts.Home)
	if err != nil {
		return res, err
	}
	kept, verrs := config.ValidateLocalModels(blocks)
	for _, e := range verrs {
		res.Conflicts = append(res.Conflicts, e.Error())
	}

	var usable []block
	held := map[string]bool{}
	configured := map[string]bool{}
	for _, m := range kept {
		configured[m.Name] = true
		models := m.Models
		if len(models) == 0 {
			found, derr := discover(ctx, m)
			switch {
			case derr == nil && len(found) > 0:
				ledger.setDiscovered(m.Name, found)
				models = found
			case len(ledger.Discovered[m.Name]) > 0:
				models = ledger.Discovered[m.Name]
				logf("local models: %s: discovery failed (%s); using the last good list", m.Name, reason(derr))
			default:
				logf("local models: %s: discovery failed (%s); nothing written for it", m.Name, reason(derr))
				res.Unavailable = append(res.Unavailable, m.Name)
				held[m.ProviderKey()] = true
				continue
			}
		}
		usable = append(usable, block{cfg: m, models: withDefaults(models)})
	}
	for name := range ledger.Discovered {
		if !configured[name] {
			ledger.setDiscovered(name, nil)
		}
	}
	ledger.setUnavailable(res.Unavailable)

	pi := map[string]map[string]any{}
	oc := map[string]map[string]any{}
	lean := map[string]bool{}
	for _, b := range usable {
		k := b.cfg.ProviderKey()
		pi[k] = piProvider(b)
		oc[k] = openCodeProvider(b)
		lean[k] = b.cfg.LeanOn()
	}

	var errs []error
	piChanged, err := writePi(opts.Home, pi, held)
	if err != nil {
		errs = append(errs, fmt.Errorf("pi: %w", err))
	} else if piExists(opts.Home) {
		res.Pi = sortedKeys(pi)
	}
	ocChanged, err := writeOpenCode(opts.Home, oc, lean, held)
	if err != nil {
		errs = append(errs, fmt.Errorf("opencode: %w", err))
	} else {
		res.OpenCode = sortedKeys(oc)
	}
	res.Changed = piChanged || ocChanged

	q, conflicts := qwenEntries(usable)
	res.Qwen = q
	res.Conflicts = append(res.Conflicts, conflicts...)

	if ledger.dirty() {
		if err := ledger.Save(opts.Home); err != nil {
			errs = append(errs, fmt.Errorf("ledger: %w", err))
		}
	}
	for _, c := range res.Conflicts {
		logf("local models: %s", c)
	}
	return res, errors.Join(errs...)
}

func reason(err error) string {
	if err == nil {
		return "no models listed"
	}
	return err.Error()
}

func withDefaults(in []config.LocalModelEntry) []config.LocalModelEntry {
	out := make([]config.LocalModelEntry, 0, len(in))
	seen := map[string]bool{}
	for _, m := range in {
		if m.ID == "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		if m.Name == "" {
			m.Name = m.ID
		}
		if m.Context <= 0 {
			m.Context = DefaultContext
		}
		if m.Output <= 0 {
			m.Output = DefaultOutput
		}
		out = append(out, m)
	}
	return out
}

// qwenEntries is one entry per model; an id two blocks share is dropped from
// both and reported.
func qwenEntries(blocks []block) ([]QwenEntry, []string) {
	owners := map[string][]string{}
	for _, b := range blocks {
		for _, m := range b.models {
			owners[m.ID] = append(owners[m.ID], b.cfg.Name)
		}
	}
	var out []QwenEntry
	var conflicts []string
	reported := map[string]bool{}
	for _, b := range blocks {
		env := b.cfg.APIKeyEnv
		if env == "" {
			env = DefaultQwenEnvKey
		}
		for _, m := range b.models {
			if len(owners[m.ID]) > 1 {
				if !reported[m.ID] {
					reported[m.ID] = true
					conflicts = append(conflicts, fmt.Sprintf("qwen: model %s is in blocks %v; left out of Qwen Code", m.ID, owners[m.ID]))
				}
				continue
			}
			out = append(out, QwenEntry{
				ID:            m.ID,
				Name:          m.Name,
				BaseURL:       b.cfg.BaseURL,
				EnvKey:        env,
				Description:   qwenDescPrefix + b.cfg.Name,
				ContextWindow: m.Context,
			})
		}
	}
	return out, conflicts
}

func sortedKeys(m map[string]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
