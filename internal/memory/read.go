package memory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/domain"
)

const (
	issueBoost   = 1.2
	sessionBoost = 1.1
	textHeader   = "[aiman] memory:"
	overviewName = "overview"
)

// recallTypes maps memory.recall's types to Hindsight's.
var recallTypes = map[string][]string{
	"fact":        {"world", "experience"},
	"observation": {"observation"},
}

// Recall answers the scoped banks' memories for a query, ranked, with the
// repo banks' overview pages first when asked for.
func (b *Broker) Recall(ctx context.Context, c Caller, r RecallRequest) (RecallResult, error) {
	sc, err := scopeOf(c)
	if err != nil {
		return RecallResult{}, err
	}
	if strings.TrimSpace(r.Query) == "" {
		return RecallResult{}, fmt.Errorf("%w: query is required", ErrInvalid)
	}
	repo, err := operatorRepo(sc, r.Repo)
	if err != nil {
		return RecallResult{}, err
	}
	types, pages, err := mapTypes(r.Types)
	if err != nil {
		return RecallResult{}, err
	}
	budget := r.BudgetTokens
	if budget <= 0 {
		budget = b.cfg.RecallBudget
	}
	banks := []string{HostBank}
	repoBanks := []string{}
	if repo != nil {
		repoBanks = append(repoBanks, repo.bank)
	} else if !sc.operator {
		for _, t := range sc.repos {
			repoBanks = append(repoBanks, t.bank)
		}
	}
	banks = append(banks, repoBanks...)

	start := b.now()
	if !b.healthyNow(ctx) {
		b.recallFailed(ctx, sc, banks, "down", start)
		return RecallResult{}, ErrDown
	}
	rctx, cancel := context.WithTimeout(ctx, recallLimit)
	defer cancel()
	res := RecallResult{Banks: banks, Items: []RecallItem{}}
	if pages && b.c.Capabilities().Overview {
		res.Items = append(res.Items, b.overviews(rctx, repoBanks)...)
	}
	type bankResult struct {
		hits []RecallItem
		err  error
		skip bool
	}
	results := make([]bankResult, len(banks))
	var wg sync.WaitGroup
	for i, bank := range banks {
		if len(types) == 0 {
			break // only pages were asked for
		}
		wg.Add(1)
		go func(i int, bank string) {
			defer wg.Done()
			body := RecallQuery{Query: r.Query, Types: types, MaxTokens: budget}
			if bank != HostBank {
				if tags := sc.filter(); len(tags) > 0 {
					body.Tags, body.TagsMatch = tags, "all"
				}
			}
			got, err := b.c.Recall(rctx, bank, body)
			if errors.Is(err, ErrNotFound) {
				results[i].skip = true
				return
			}
			if err != nil {
				results[i].err = err
				return
			}
			for _, h := range got {
				results[i].hits = append(results[i].hits, RecallItem{ID: h.ID, Bank: bank, Type: itemType(h.Type), Text: h.Text,
					Score: sc.rank(h), At: h.MentionedAt})
			}
		}(i, bank)
	}
	wg.Wait()
	// Results merge in bank order, so the stable sort below keeps the order
	// the sequential loop gave.
	var hits []RecallItem
	for i, bank := range banks {
		if results[i].err != nil {
			err := results[i].err
			reason := "error"
			if errors.Is(err, context.DeadlineExceeded) {
				reason = "timeout"
			}
			b.recallFailed(ctx, sc, []string{bank}, reason, start)
			return RecallResult{}, fmt.Errorf("%w: recall of %s: %w", ErrDown, bank, err)
		}
		hits = append(hits, results[i].hits...)
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	res.Items = append(res.Items, hits...)
	res.Text, res.Truncated = recallText(res.Items, budget*4)
	return res, nil
}

// mapTypes is Hindsight's types for memory.recall's, and whether pages were
// asked for. No types is all three.
func mapTypes(in []string) ([]string, bool, error) {
	if len(in) == 0 {
		return []string{"world", "experience", "observation"}, false, nil
	}
	var out []string
	pages := false
	for _, t := range in {
		if t == "page" {
			pages = true
			continue
		}
		m, ok := recallTypes[t]
		if !ok {
			return nil, false, fmt.Errorf("%w: unknown type %q (fact, observation or page)", ErrInvalid, t)
		}
		for _, h := range m {
			if !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return out, pages, nil
}

func itemType(h string) string {
	if h == "observation" {
		return "observation"
	}
	return "fact"
}

// rank is the result's final score with the issue and session hints.
func (sc scope) rank(h Hit) float64 {
	s := h.Score
	if sc.operator {
		return s
	}
	if sc.issue != "" && slices.Contains(h.Tags, "issue:"+sc.issue) {
		s *= issueBoost
	}
	if sc.session != "" && slices.Contains(h.Tags, "session:"+sc.session) {
		s *= sessionBoost
	}
	return s
}

// overviews reads each repo bank's overview page. A bank with none is skipped.
func (b *Broker) overviews(ctx context.Context, banks []string) []RecallItem {
	var out []RecallItem
	for _, bank := range banks {
		tree, err := b.c.PageTree(ctx, bank)
		if err != nil {
			continue
		}
		for _, p := range tree {
			if p.Name != overviewName {
				continue
			}
			full, err := b.c.ReadPage(ctx, bank, p.ID)
			if err == nil && strings.TrimSpace(full.Text) != "" {
				out = append(out, RecallItem{ID: full.ID, Bank: bank, Type: "page", Text: full.Text, Score: 1, At: full.UpdatedAt})
			}
			break
		}
	}
	return out
}

// recallText renders items under the header, cut to at most limit runes.
func recallText(items []RecallItem, limit int) (string, bool) {
	var sb strings.Builder
	sb.WriteString(textHeader)
	used := utf8.RuneCountInString(textHeader)
	for _, it := range items {
		line := "\n- " + oneLine(it.Text)
		if it.Type == "page" {
			line = "\n" + strings.TrimSpace(it.Text)
		}
		n := utf8.RuneCountInString(line)
		if used+n <= limit {
			sb.WriteString(line)
			used += n
			continue
		}
		if rest := limit - used; rest > 8 {
			sb.WriteString(string([]rune(line)[:rest]))
		}
		return sb.String(), true
	}
	return sb.String(), false
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func (b *Broker) recallFailed(ctx context.Context, sc scope, banks []string, reason string, start time.Time) {
	b.noteRecallFailure()
	payload := map[string]any{"reason": reason, "ms": b.now().Sub(start).Milliseconds()}
	if len(banks) == 1 {
		payload["bank"] = banks[0]
	} else {
		payload["banks"] = banks
	}
	b.record(ctx, sc.ledger, domain.EventMemoryRecallFailed, payload)
}

// Reflect asks the caller's first repo bank (else host) a question.
func (b *Broker) Reflect(ctx context.Context, c Caller, question, repo string) (ReflectResult, error) {
	sc, err := scopeOf(c)
	if err != nil {
		return ReflectResult{}, err
	}
	if strings.TrimSpace(question) == "" {
		return ReflectResult{}, fmt.Errorf("%w: question is required", ErrInvalid)
	}
	rt, err := operatorRepo(sc, repo)
	if err != nil {
		return ReflectResult{}, err
	}
	if !b.c.Capabilities().Reflect {
		return ReflectResult{}, ErrUnsupported
	}
	if !b.healthyNow(ctx) {
		return ReflectResult{}, ErrDown
	}
	if b.overBudget(ctx) {
		return ReflectResult{}, ErrBudget
	}
	bank, tags := sc.firstBank(rt)
	res, err := b.c.Reflect(ctx, bank, question, tags)
	if err != nil {
		return ReflectResult{}, fmt.Errorf("%w: reflect: %w", ErrDown, err)
	}
	return res, nil
}

// Pages lists the caller's first repo bank's pages (else host's), or reads
// one by id or name.
func (b *Broker) Pages(ctx context.Context, c Caller, repo, page string) (PagesResult, error) {
	sc, err := scopeOf(c)
	if err != nil {
		return PagesResult{}, err
	}
	rt, err := operatorRepo(sc, repo)
	if err != nil {
		return PagesResult{}, err
	}
	if !b.c.Capabilities().Pages {
		return PagesResult{}, ErrUnsupported
	}
	if !b.healthyNow(ctx) {
		return PagesResult{}, ErrDown
	}
	bank, _ := sc.firstBank(rt)
	tree, err := b.c.PageTree(ctx, bank)
	if errors.Is(err, ErrNotFound) {
		tree, err = nil, nil
	}
	if err != nil {
		return PagesResult{}, fmt.Errorf("%w: pages: %w", ErrDown, err)
	}
	if page == "" {
		if tree == nil {
			tree = []Page{}
		}
		return PagesResult{Pages: tree}, nil
	}
	for _, p := range tree {
		if p.ID != page && p.Name != page {
			continue
		}
		full, err := b.c.ReadPage(ctx, bank, p.ID)
		if errors.Is(err, ErrNotFound) {
			break
		}
		if err != nil {
			return PagesResult{}, fmt.Errorf("%w: page: %w", ErrDown, err)
		}
		return PagesResult{Page: &full}, nil
	}
	return PagesResult{}, fmt.Errorf("%w: page %q", ErrNotFound, page)
}

// Forget invalidates one memory. Operator only.
func (b *Broker) Forget(ctx context.Context, c Caller, bank, id string) error {
	if !c.Operator {
		return fmt.Errorf("%w: only the operator may forget a memory", ErrNeedsOperator)
	}
	if !validBank(bank) {
		return fmt.Errorf("%w: bank %q is not host or repo:<owner>__<name>", ErrInvalid, bank)
	}
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("%w: id is required", ErrInvalid)
	}
	if !b.healthyNow(ctx) {
		return ErrDown
	}
	err := b.c.Forget(ctx, bank, id)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: memory %q in %s", ErrNotFound, id, bank)
	}
	if err != nil {
		return fmt.Errorf("%w: forget: %w", ErrDown, err)
	}
	b.record(ctx, domain.MemoryLedger, domain.EventMemoryForgotten, map[string]string{"id": id, "bank": bank})
	return nil
}
