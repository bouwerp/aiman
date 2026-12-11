package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const (
	maxRetainBytes = 16 << 10
	kindNote       = "note"
	kindImport     = "import"
	kindHandover   = "handover"
	kindTurns      = "turns"
	strategyNotes  = "notes"
)

// errHiddenRetain refuses a retain from a hidden helper or a fixer.
var errHiddenRetain = fmt.Errorf("%w: hidden sessions do not retain", ErrScope)

// Retain queues text for the caller's repo bank(s), or for the operator's
// named repo or host bank (spec 4.6, 5 and 8.2).
func (b *Broker) Retain(ctx context.Context, c Caller, r RetainRequest) (RetainResult, error) {
	sc, err := scopeOf(c)
	if err != nil {
		return RetainResult{}, err
	}
	if sc.hidden {
		return RetainResult{}, errHiddenRetain
	}
	if !sc.operator && (r.Host || r.Repo != "") {
		return RetainResult{}, fmt.Errorf("%w: only the operator may write host or another repository", ErrNeedsOperator)
	}
	targets, err := retainTargets(sc, r)
	if err != nil {
		return RetainResult{}, err
	}
	text, rows, err := b.retainRows(sc, r, targets)
	if err != nil {
		return RetainResult{}, err
	}
	return b.enqueue(ctx, text, rows)
}

// retainRows checks r and builds its cleaned text and one queue row per
// target. An operator's Group tags every row; a session's group comes from
// its scope.
func (b *Broker) retainRows(sc scope, r RetainRequest, targets []target) (string, []newRow, error) {
	strategy := strategyNotes
	switch r.Type {
	case "", "note":
	case "fact":
		strategy = ""
	default:
		return "", nil, fmt.Errorf("%w: type must be note or fact", ErrInvalid)
	}
	kind := r.Kind
	switch kind {
	case "":
		kind = kindNote
	case kindNote, kindImport, kindHandover:
	default:
		return "", nil, fmt.Errorf("%w: kind must be note, import or handover", ErrInvalid)
	}
	if r.Text == "" || len(r.Text) > maxRetainBytes {
		return "", nil, fmt.Errorf("%w: text must be 1 byte to 16 KiB", ErrInvalid)
	}
	text := cleanText(r.Text, b.exact())
	if text == "" {
		return "", nil, fmt.Errorf("%w: text is empty once injected blocks are removed", ErrInvalid)
	}
	if sc.operator {
		sc.group = strings.TrimSpace(r.Group)
	}
	sum := sha256.Sum256([]byte(text))
	doc := "note:" + hex.EncodeToString(sum[:])[:16]
	rows := make([]newRow, 0, len(targets))
	for _, t := range targets {
		rows = append(rows, newRow{bank: t.bank, document: doc, kind: kind, strategy: strategy,
			session: sc.session, item: sc.item(t, doc, kind, strategy, "", false)})
	}
	return text, rows, nil
}

func retainTargets(sc scope, r RetainRequest) ([]target, error) {
	if !sc.operator {
		if len(sc.repos) == 0 {
			return nil, fmt.Errorf("%w: this session has no repository to retain into", ErrInvalid)
		}
		return sc.repos, nil
	}
	var out []target
	if r.Host {
		out = append(out, target{bank: HostBank})
	}
	if r.Repo != "" {
		t, err := targetOf(r.Repo, "")
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: name a repo or host", ErrInvalid)
	}
	return out, nil
}

// item is the retain item of one bank, without its content (spec 4.2).
func (sc scope) item(t target, doc, kind, strategy, mode string, cut bool) retainItem {
	it := retainItem{DocumentID: doc, UpdateMode: mode, Strategy: strategy, Tags: sc.tags(kind)}
	if t.slug != "" {
		it.Entities = append(it.Entities, entity{Text: t.slug})
	}
	if !sc.operator && sc.issue != "" {
		it.Entities = append(it.Entities, entity{Text: sc.issue})
		it.ObservationScopes = [][]string{{"issue:" + sc.issue}}
	}
	if cut {
		it.Metadata = map[string]string{"cut": "true"}
	}
	return it
}

func (b *Broker) enqueue(ctx context.Context, text string, rows []newRow) (RetainResult, error) {
	ids, err := b.q.add(ctx, b.now(), text, rows)
	if err != nil {
		return RetainResult{}, err
	}
	res := RetainResult{Queued: true, Op: ids[0], Ops: ids}
	for _, r := range rows {
		res.Banks = append(res.Banks, r.bank)
	}
	return res, nil
}

// forcingEvents skip the retain interval.
var forcingEvents = map[string]bool{"pre_compact": true, "handover": true, "session_end": true}

// RetainTurns queues the caller's transcript delta since its cursor (spec 4.4).
func (b *Broker) RetainTurns(ctx context.Context, c Caller, event string) (RetainResult, error) {
	if c.Operator {
		return RetainResult{}, fmt.Errorf("%w: only the session itself retains its turns", ErrScope)
	}
	sc, err := scopeOf(c)
	if err != nil {
		return RetainResult{}, err
	}
	if sc.hidden {
		return RetainResult{}, errHiddenRetain
	}
	if event != "" && event != "stop" && !forcingEvents[event] {
		return RetainResult{}, fmt.Errorf("%w: event must be stop, pre_compact, handover or session_end", ErrInvalid)
	}
	if len(sc.repos) == 0 {
		return RetainResult{Skipped: "no_bank"}, nil
	}
	b.turnsMu.Lock()
	defer b.turnsMu.Unlock()
	now := b.now()
	cur, last, err := b.q.cursor(ctx, sc.session)
	if err != nil {
		return RetainResult{}, err
	}
	if !forcingEvents[event] && !last.IsZero() && now.Sub(last) < b.cfg.RetainEvery {
		return RetainResult{Skipped: "interval"}, nil
	}
	if b.turns == nil {
		return RetainResult{Skipped: "no_reader"}, nil
	}
	items, next, err := b.turns.Turns(ctx, c.Session, cur)
	if errors.Is(err, ErrNoReader) {
		return RetainResult{Skipped: "no_reader"}, nil
	}
	if err != nil {
		return RetainResult{}, fmt.Errorf("memory: reading the transcript: %w", err)
	}
	d := NormaliseTurns(items, b.exact())
	if d.Text == "" {
		return RetainResult{Skipped: "empty"}, nil
	}
	doc := "session:" + sc.session
	targets := touched(sc.repos, d.Paths)
	rows := make([]newRow, 0, len(targets))
	for _, t := range targets {
		rows = append(rows, newRow{bank: t.bank, document: doc, kind: kindTurns, session: sc.session,
			item: sc.item(t, doc, kindTurns, "", "append", d.Cut)})
	}
	res, err := b.enqueue(ctx, d.Text, rows)
	if err != nil {
		return RetainResult{}, err
	}
	if err := b.q.setCursor(ctx, now, sc.session, next); err != nil {
		return res, fmt.Errorf("memory: storing the transcript cursor: %w", err)
	}
	return res, nil
}

// clip is s cut to n bytes for an error column; it never holds memory text.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
