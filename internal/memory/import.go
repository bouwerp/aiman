package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/bouwerp/aiman/internal/domain"
)

const importedSchema = `CREATE TABLE IF NOT EXISTS memory_imported (
	source TEXT PRIMARY KEY,
	banks TEXT,
	ops TEXT,
	imported_at INTEGER
);`

// OverviewQuery is the source query of a repo bank's overview page.
const OverviewQuery = overviewQuery

// RecallBudget is the default recall budget in tokens (memory.recall_budget).
func (b *Broker) RecallBudget() int { return b.cfg.RecallBudget }

// ImportNote is one note `memory.import` moves into memory: its source id
// (a context note id), its text, and the banks it goes to.
type ImportNote struct {
	Source, Text, Group string
	Repos               []string
	Host                bool
}

// ImportResult counts an import: notes queued now (or that a dry run would
// queue), notes an earlier run recorded, and retains per bank.
type ImportResult struct {
	Imported int
	Already  int
	// Skipped counts notes whose text or banks cannot be retained; they are
	// not recorded, so a later run tries them again.
	Skipped int
	Banks   map[string]int
	// Sources are the imported notes' sources, in the order given.
	Sources []string
}

// Import queues one operator retain (notes strategy, kind import) per bank of
// each note not yet recorded in memory_imported, then records it. A dry run
// reads the table and writes nothing.
func (b *Broker) Import(ctx context.Context, notes []ImportNote, dryRun bool) (ImportResult, error) {
	res := ImportResult{Banks: map[string]int{}, Sources: []string{}}
	op := scope{operator: true, ledger: domain.MemoryLedger}
	for _, n := range notes {
		if strings.TrimSpace(n.Source) == "" {
			return res, fmt.Errorf("%w: import note has no source", ErrInvalid)
		}
		done, err := b.imported(ctx, n.Source)
		if err != nil {
			return res, err
		}
		if done {
			res.Already++
			continue
		}
		targets, err := importTargets(n)
		if errors.Is(err, ErrInvalid) {
			res.Skipped++
			continue
		}
		if err != nil {
			return res, err
		}
		text, rows, err := b.retainRows(op, RetainRequest{Text: n.Text, Type: "note", Group: n.Group, Kind: kindImport}, targets)
		if errors.Is(err, ErrInvalid) {
			res.Skipped++
			continue
		}
		if err != nil {
			return res, err
		}
		if !dryRun {
			ids, err := b.q.add(ctx, b.now(), text, rows)
			if err != nil {
				return res, err
			}
			if err := b.markImported(ctx, n.Source, rows, ids); err != nil {
				return res, err
			}
		}
		res.Imported++
		res.Sources = append(res.Sources, n.Source)
		for _, r := range rows {
			res.Banks[r.bank]++
		}
	}
	return res, nil
}

func importTargets(n ImportNote) ([]target, error) {
	var out []target
	seen := map[string]bool{}
	for _, repo := range n.Repos {
		t, err := targetOf(repo, "")
		if err != nil {
			return nil, err
		}
		if !seen[t.bank] {
			seen[t.bank] = true
			out = append(out, t)
		}
	}
	if n.Host {
		out = append(out, target{bank: HostBank})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: import note %s names no bank", ErrInvalid, n.Source)
	}
	return out, nil
}

func (b *Broker) imported(ctx context.Context, source string) (bool, error) {
	var one int
	err := b.q.db.QueryRowContext(ctx, `SELECT 1 FROM memory_imported WHERE source = ?`, source).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (b *Broker) markImported(ctx context.Context, source string, rows []newRow, ids []int64) error {
	banks := make([]string, 0, len(rows))
	for _, r := range rows {
		banks = append(banks, r.bank)
	}
	ops := make([]string, 0, len(ids))
	for _, id := range ids {
		ops = append(ops, fmt.Sprint(id))
	}
	_, err := b.q.db.ExecContext(ctx, `INSERT OR IGNORE INTO memory_imported (source, banks, ops, imported_at)
		VALUES (?, ?, ?, ?)`, source, strings.Join(banks, ","), strings.Join(ops, ","), ms(b.now()))
	return err
}
