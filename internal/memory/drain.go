package memory

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"time"

	"github.com/google/uuid"

	"github.com/bouwerp/aiman/internal/domain"
)

// sendLimit bounds one retain POST or operation poll.
const sendLimit = 30 * time.Second

// Drain is one pass of the retain queue (spec 4.6): poll sent rows, requeue
// failed rows whose backoff passed, move rows between queued and held by
// their gate, then send each bank's oldest queued row while the bank has no
// sent row. serve runs it every 10s.
func (b *Broker) Drain(ctx context.Context) error {
	b.drainMu.Lock()
	defer b.drainMu.Unlock()
	if err := b.pollSent(ctx); err != nil {
		return err
	}
	if err := b.requeueFailed(ctx); err != nil {
		return err
	}
	if err := b.gate(ctx); err != nil {
		return err
	}
	if err := b.sendQueued(ctx); err != nil {
		return err
	}
	return b.q.prune(ctx, b.now())
}

func (b *Broker) pollSent(ctx context.Context) error {
	rows, err := b.q.rowsIn(ctx, stateSent)
	if err != nil {
		return err
	}
	for _, r := range rows {
		pctx, cancel := context.WithTimeout(ctx, sendLimit)
		st, err := b.c.Operation(pctx, r.bank, r.op)
		cancel()
		if err != nil {
			// Engine unreachable: the row stays sent and is polled again.
			continue
		}
		switch st {
		case "completed":
			if err := b.end(ctx, r, stateDone, ""); err != nil {
				return err
			}
		case "failed", "cancelled", "not_found":
			if err := b.fail(ctx, r, "operation "+st); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *Broker) requeueFailed(ctx context.Context) error {
	_, err := b.q.db.ExecContext(ctx, `UPDATE memory_retain_queue SET state = ?, updated_at = ?
		WHERE state = ? AND next_at <= ?`, stateQueued, ms(b.now()), stateFailed, ms(b.now()))
	return err
}

// gate moves each queued or held row to the state its gate says. Notes need
// only a healthy engine; other rows spend LLM tokens and also need the key
// and room under the daily cap.
func (b *Broker) gate(ctx context.Context) error {
	rows, err := b.q.rowsIn(ctx, stateQueued, stateHeld)
	if err != nil || len(rows) == 0 {
		return err
	}
	healthy := b.healthyNow(ctx)
	llmOpen := -1 // unknown until a row that spends tokens asks
	for _, r := range rows {
		open := healthy
		if open && r.strategy != strategyNotes {
			if llmOpen < 0 {
				llmOpen = 0
				if b.llm() == "ok" && !b.overBudget(ctx) {
					llmOpen = 1
				}
			}
			open = llmOpen == 1
		}
		want := stateHeld
		if open {
			want = stateQueued
		}
		if want != r.state {
			if err := b.q.setState(ctx, b.now(), r.id, want); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *Broker) sendQueued(ctx context.Context) error {
	sent, err := b.q.rowsIn(ctx, stateSent)
	if err != nil {
		return err
	}
	busy := map[string]bool{}
	for _, r := range sent {
		busy[r.bank] = true
	}
	queued, err := b.q.rowsIn(ctx, stateQueued)
	if err != nil {
		return err
	}
	for _, r := range queued {
		if busy[r.bank] {
			continue
		}
		busy[r.bank] = true
		if err := b.send(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

// send creates the row's bank when needed and posts the row. A failure of
// either counts against the row.
func (b *Broker) send(ctx context.Context, r row) error {
	text, err := os.ReadFile(b.q.textPath(r.id))
	if err != nil {
		log.Printf("memory: queue row %d has no text: %v", r.id, err)
		return b.drop(ctx, r, "queue text missing")
	}
	var item RetainItem
	if err := json.Unmarshal([]byte(r.item), &item); err != nil {
		return b.drop(ctx, r, "queue item unreadable")
	}
	item.Content = string(text)
	sctx, cancel := context.WithTimeout(ctx, sendLimit)
	defer cancel()
	if err := b.ensureBank(sctx, r.bank); err != nil {
		return b.fail(ctx, r, "creating bank: "+err.Error())
	}
	op := uuid.NewString()
	if _, err := b.q.db.ExecContext(ctx, `UPDATE memory_retain_queue SET state = ?, op = ?, updated_at = ?
		WHERE id = ?`, stateSent, op, ms(b.now()), r.id); err != nil {
		return err
	}
	if err := b.c.Retain(sctx, r.bank, op, item); err != nil {
		return b.fail(ctx, r, err.Error())
	}
	return nil
}

func (b *Broker) ensureBank(ctx context.Context, bank string) error {
	made, err := b.q.bankMade(ctx, bank)
	if err != nil || made {
		return err
	}
	if err := b.c.CreateBank(ctx, bank); err != nil {
		return err
	}
	return b.q.markBank(ctx, b.now(), bank)
}

// fail counts one failure: the third drops the row, else it waits 1m after
// the first and 5m after the second.
func (b *Broker) fail(ctx context.Context, r row, why string) error {
	attempts := r.attempts + 1
	if attempts >= maxAttempts {
		r.attempts = attempts
		return b.end(ctx, r, stateDropped, why)
	}
	wait := time.Minute
	if attempts > 1 {
		wait = 5 * time.Minute
	}
	now := b.now()
	_, err := b.q.db.ExecContext(ctx, `UPDATE memory_retain_queue SET state = ?, attempts = ?, next_at = ?,
		error = ?, updated_at = ? WHERE id = ?`, stateFailed, attempts, ms(now.Add(wait)), clip(why, 300), ms(now), r.id)
	return err
}

// drop ends a row that can never be sent.
func (b *Broker) drop(ctx context.Context, r row, why string) error {
	return b.end(ctx, r, stateDropped, why)
}

// end moves r to done or dropped, removes its text and records the outcome.
func (b *Broker) end(ctx context.Context, r row, state, why string) error {
	if _, err := b.q.db.ExecContext(ctx, `UPDATE memory_retain_queue SET state = ?, attempts = ?, error = ?,
		updated_at = ? WHERE id = ?`, state, r.attempts, clip(why, 300), ms(b.now()), r.id); err != nil {
		return err
	}
	if err := os.Remove(b.q.textPath(r.id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("memory: removing queue text %d: %v", r.id, err)
	}
	ledger := r.sessID
	if ledger == "" {
		ledger = domain.MemoryLedger
	}
	b.record(ctx, ledger, domain.EventMemoryRetained, map[string]any{
		"op": r.id, "bank": r.bank, "kind": r.kind, "bytes": r.bytes, "sha256": r.sum, "state": state,
	})
	if state == stateDropped {
		log.Printf("memory: dropped queue row %d for %s: %s", r.id, r.bank, clip(why, 200))
	}
	return nil
}
