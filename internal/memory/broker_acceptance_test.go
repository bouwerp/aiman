package memory

// Acceptance tests for the shared-memory design (piece M2). Do not edit.
//
// Contract assumed (docs/specs/shared-memory.md 4 and 4.9):
//
//	const HostBank = "host"
//	const Mission = "Keep decisions and their reasons, ..." // 4.5, verbatim
//	func RepoBank(slug string) (string, error) // "repo:<owner>__<name>", lower case
//	func RepoOfBank(bank string) (slug string, ok bool)
//
//	func NewClient(baseURL, key string, hc *http.Client) *Client // nil hc is a default client
//
//	type Caller struct {
//		Operator bool
//		Session  domain.Session  // the caller's row; zero for the operator
//		Parent   *domain.Session // a hidden helper's parent row; nil when none
//	}
//	type Config struct {
//		RetainEvery       time.Duration // 0 is 10m
//		DailyRetainTokens int           // 0 is no cap
//		RecallBudget      int           // 0 is 1500
//	}
//	type Cursor struct { Path string; Offset int64 }
//	type TurnReader interface {
//		Turns(ctx context.Context, s domain.Session, after Cursor) ([]transcript.Item, Cursor, error)
//	}
//	var ErrNoReader error // a TurnReader's answer for an agent with no reader
//	type Options struct {
//		Client *Client
//		DB     *sql.DB  // sqlite: memory_retain_queue, memory_cursors, memory_banks
//		Dir    string   // queue text in Dir/queue/<id>.txt
//		Config Config
//		Now    func() time.Time
//		LLM    func() string // "ok", "missing_key" or "none"
//		Turns  TurnReader
//	}
//	type LedgerFunc func(ctx context.Context, ledger string, kind domain.EventKind, payload any)
//	func NewBroker(o Options) (*Broker, error)
//	func (b *Broker) SetRedactions(fn func() []string)
//	func (b *Broker) SetLedger(fn LedgerFunc)
//
//	func (b *Broker) Recall(ctx, Caller, RecallRequest) (RecallResult, error)
//	func (b *Broker) Retain(ctx, Caller, RetainRequest) (RetainResult, error)
//	func (b *Broker) RetainTurns(ctx, Caller, event string) (RetainResult, error)
//	func (b *Broker) Reflect(ctx, Caller, question, repo string) (ReflectResult, error)
//	func (b *Broker) Pages(ctx, Caller, repo, page string) (PagesResult, error)
//	func (b *Broker) Forget(ctx, Caller, bank, id string) error
//	func (b *Broker) Status(ctx) (Status, error)
//	func (b *Broker) Drain(ctx) error
//	func (b *Broker) QueueRows(ctx) ([]QueueRow, error)
//	func NormaliseTurns(items []transcript.Item, redactions []string) Delta
//
//	type RecallRequest struct { Query string; BudgetTokens int; Types []string; Repo string }
//	type RecallResult  struct { Banks []string; Items []RecallItem; Text string; Truncated bool }
//	type RecallItem    struct { ID, Bank, Type, Text string; Score float64; At time.Time }
//	type RetainRequest struct { Text, Type, Repo string; Host bool }
//	type RetainResult  struct { Queued bool; Op int64; Ops []int64; Banks []string; Skipped string }
//	type ReflectResult struct { Answer string; Cited []string }
//	type PagesResult   struct { Pages []Page; Page *Page }
//	type Page          struct { ID, Bank, Name, Text string; UpdatedAt time.Time }
//	type QueueRow      struct { ID int64; Bank, Document, Kind, SessionID, State string; Attempts int; Error string }
//	type Delta         struct { Text string; Paths []string; Cut bool }
//	type Status        struct { Enabled bool; Engine EngineStatus; LLM string; Queue QueueCounts;
//	                            Today Today; Banks []BankStatus; RecallFailed24h int }
//	type EngineStatus  struct { Healthy bool; Version, ImageDigest string; DigestOK bool }
//	type QueueCounts   struct { Queued, Held, Sent, Failed int }
//	type Today         struct { Tokens, Cap int }
//	type BankStatus    struct { ID string; Documents, Facts int }
//
//	var ErrOff, ErrDown, ErrNeedsOperator, ErrScope, ErrInvalid, ErrBudget, ErrNotFound error
//
// Run: go test ./internal/memory -run TestBroker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/memory/memorytest"
	"github.com/bouwerp/aiman/internal/transcript"

	_ "modernc.org/sqlite"
)

const (
	accBankApp = "repo:owner__app"
	accSecret  = "hunter2-secret-value"
)

// --- rig ---

type accClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *accClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *accClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type accLedgerRow struct {
	Ledger  string
	Kind    domain.EventKind
	Payload string
}

type accLedger struct {
	mu   sync.Mutex
	rows []accLedgerRow
}

func (l *accLedger) record(_ context.Context, ledger string, kind domain.EventKind, payload any) {
	b, _ := json.Marshal(payload)
	l.mu.Lock()
	l.rows = append(l.rows, accLedgerRow{ledger, kind, string(b)})
	l.mu.Unlock()
}

func (l *accLedger) of(kind domain.EventKind) []accLedgerRow {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []accLedgerRow
	for _, r := range l.rows {
		if r.Kind == kind {
			out = append(out, r)
		}
	}
	return out
}

type accTurns struct {
	mu    sync.Mutex
	items []transcript.Item
	next  Cursor
	err   error
	got   []Cursor
}

func (f *accTurns) Turns(_ context.Context, _ domain.Session, after Cursor) ([]transcript.Item, Cursor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, after)
	if f.err != nil {
		return nil, after, f.err
	}
	return f.items, f.next, nil
}

func (f *accTurns) set(next Cursor, items ...transcript.Item) {
	f.mu.Lock()
	f.items, f.next = items, next
	f.mu.Unlock()
}

func (f *accTurns) calls() []Cursor {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got)
}

type accRigT struct {
	b      *Broker
	h      *memorytest.Hindsight
	clock  *accClock
	turns  *accTurns
	ledger *accLedger
	dir    string
	llm    *string
}

func accRig(t *testing.T, cfg Config) *accRigT {
	t.Helper()
	h := memorytest.New(t)
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "aiman.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	clock := &accClock{t: time.Date(2026, 12, 11, 15, 0, 0, 0, time.Local)}
	turns := &accTurns{}
	llm := "ok"
	dir := t.TempDir()
	b, err := NewBroker(Options{
		Client: NewClient(h.URL(), h.Key, nil),
		DB:     db,
		Dir:    dir,
		Config: cfg,
		Now:    clock.Now,
		LLM:    func() string { return llm },
		Turns:  turns,
	})
	if err != nil {
		t.Fatal(err)
	}
	led := &accLedger{}
	b.SetLedger(led.record)
	t.Cleanup(func() { h.Check(t) })
	return &accRigT{b: b, h: h, clock: clock, turns: turns, ledger: led, dir: dir, llm: &llm}
}

func accSessA() domain.Session {
	return domain.Session{ID: "sess-a", Name: "a", Group: "g1", IssueKey: "ABC-1", RepoName: "Owner/App",
		WorktreePath: "/w/a", WorkingDirectory: "/w/a"}
}

func accSessUngrouped() domain.Session {
	return domain.Session{ID: "sess-b", Name: "b", Group: "ungrouped", RepoName: "owner/app",
		WorktreePath: "/w/b", WorkingDirectory: "/w/b"}
}

func accSessWorkspace() domain.Session {
	return domain.Session{ID: "sess-w", Name: "w", Group: "g1", WorktreePath: "/w/ws", WorkingDirectory: "/w/ws",
		Members: []domain.SessionRepo{
			{Repo: "o/one", WorktreePath: "/w/ws/one", Ord: 0},
			{Repo: "o/two", WorktreePath: "/w/ws/two", Ord: 1},
		}}
}

func accAs(s domain.Session) Caller { return Caller{Session: s} }

var accOperator = Caller{Operator: true}

func accProse(n int) string {
	var sb strings.Builder
	for sb.Len() < n {
		sb.WriteString("decided to keep the retry loop because the API drops requests ")
	}
	return sb.String()[:n]
}

func accUser(text string) transcript.Item {
	return transcript.Item{ID: "u" + fmt.Sprint(len(text)), Kind: transcript.KindUser, Text: text}
}

func accAgent(text string) transcript.Item {
	return transcript.Item{ID: "a" + fmt.Sprint(len(text)), Kind: transcript.KindAssistant, Text: text}
}

func accTool(name, input, result string) transcript.Item {
	return transcript.Item{ID: "t" + name, Kind: transcript.KindToolCall,
		ToolCall: &transcript.ToolCall{Name: name, Input: input, Result: result, Status: "ok"}}
}

// drainUntil runs Drain until every row is in one of the states or n passes.
func (r *accRigT) drainUntil(t *testing.T, n int, states ...string) []QueueRow {
	t.Helper()
	var rows []QueueRow
	for i := 0; i < n; i++ {
		if err := r.b.Drain(context.Background()); err != nil {
			t.Fatalf("Drain: %v", err)
		}
		var err error
		rows, err = r.b.QueueRows(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		done := true
		for _, row := range rows {
			if !slices.Contains(states, row.State) {
				done = false
			}
		}
		if done {
			return rows
		}
	}
	return rows
}

func accStateOf(t *testing.T, r *accRigT, id int64) QueueRow {
	t.Helper()
	rows, err := r.b.QueueRows(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("queue row %d not found in %+v", id, rows)
	return QueueRow{}
}

func accRecallBanks(calls []memorytest.RecallCall) []string {
	var out []string
	for _, c := range calls {
		out = append(out, c.Bank)
	}
	slices.Sort(out)
	return out
}

func accSorted(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return s
}

// --- banks ---

func TestBrokerBankIDs(t *testing.T) {
	cases := map[string]string{
		"Owner/App":          "repo:owner__app",
		"bouwerp/aiman":      "repo:bouwerp__aiman",
		"o/name_with.dots-1": "repo:o__name_with.dots-1",
	}
	for slug, want := range cases {
		got, err := RepoBank(slug)
		if err != nil || got != want {
			t.Errorf("RepoBank(%q) = %q, %v; want %q", slug, got, err, want)
		}
		back, ok := RepoOfBank(got)
		if !ok || back != strings.ToLower(slug) {
			t.Errorf("RepoOfBank(%q) = %q, %v", got, back, ok)
		}
		if strings.Contains(got, "/") || len(got) > 192 {
			t.Errorf("bank id %q is not a valid Hindsight bank id", got)
		}
	}
	for _, bad := range []string{"", "noslash", "a/b/c", "/app", "owner/", "own er/app", "o/a\x00"} {
		if _, err := RepoBank(bad); err == nil {
			t.Errorf("RepoBank(%q) accepted", bad)
		}
	}
	if HostBank != "host" {
		t.Fatalf("HostBank = %q", HostBank)
	}
	if _, ok := RepoOfBank(HostBank); ok {
		t.Fatal("host is not a repo bank")
	}
}

func TestBrokerCreatesBankOnceWithDefenseMissionAndOverview(t *testing.T) {
	r := accRig(t, Config{})
	ctx := context.Background()
	for _, text := range []string{"first note about the build", "second note about the build"} {
		if _, err := r.b.Retain(ctx, accAs(accSessA()), RetainRequest{Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	r.drainUntil(t, 8, "done")

	if n := r.h.Count("PUT", "/banks/"+accBankApp); n != 1 {
		t.Fatalf("bank created %d times, want once", n)
	}
	put := r.h.BankPuts()[accBankApp]
	if put["retain_extraction_mode"] != "concise" || put["retain_mission"] != Mission || put["reflect_mission"] != Mission {
		t.Fatalf("PUT bank body: %+v", put)
	}
	if !strings.HasPrefix(Mission, "Keep decisions and their reasons") {
		t.Fatalf("Mission: %q", Mission)
	}
	cfgs := r.h.Configs(accBankApp)
	if len(cfgs) != 1 {
		t.Fatalf("config patches: %+v", cfgs)
	}
	raw, _ := json.Marshal(cfgs[0])
	var cfg struct {
		MemoryDefense struct {
			Enabled bool `json:"enabled"`
			Rules   []struct {
				On     string `json:"on"`
				Action string `json:"action"`
			} `json:"rules"`
		} `json:"memory_defense"`
		RetainStrategies map[string]map[string]any `json:"retain_strategies"`
	}
	_ = json.Unmarshal(raw, &cfg)
	if !cfg.MemoryDefense.Enabled || len(cfg.MemoryDefense.Rules) != 1 ||
		cfg.MemoryDefense.Rules[0].On != "sensitive_data" || cfg.MemoryDefense.Rules[0].Action != "redact" {
		t.Fatalf("memory_defense: %s", raw)
	}
	if cfg.RetainStrategies["notes"]["retain_extraction_mode"] != "chunks" {
		t.Fatalf("notes strategy: %s", raw)
	}
	pages := r.h.PagesMade(accBankApp)
	if len(pages) != 1 || pages[0]["name"] != "overview" {
		t.Fatalf("overview page: %+v", pages)
	}

	if _, err := r.b.Retain(ctx, accOperator, RetainRequest{Text: "operator prefers short replies", Host: true}); err != nil {
		t.Fatal(err)
	}
	r.drainUntil(t, 8, "done")
	if len(r.h.PagesMade(HostBank)) != 0 {
		t.Fatal("the host bank gets no overview page")
	}
	if len(r.h.Configs(HostBank)) != 1 {
		t.Fatal("the host bank gets memory_defense too")
	}
}

// --- scope ---

func TestBrokerRecallForcesGroupFilterAndReadsHost(t *testing.T) {
	r := accRig(t, Config{})
	r.h.SetRecall(accBankApp, memorytest.Result{ID: "m1", Text: "use make ci", Score: 0.9})
	r.h.SetRecall(HostBank, memorytest.Result{ID: "h1", Text: "operator likes terse", Score: 0.8})
	res, err := r.b.Recall(context.Background(), accAs(accSessA()), RecallRequest{Query: "how do I build"})
	if err != nil {
		t.Fatal(err)
	}
	if got := accSorted(res.Banks); !slices.Equal(got, []string{HostBank, accBankApp}) {
		t.Fatalf("banks %v", got)
	}
	calls := r.h.Recalls()
	if got := accRecallBanks(calls); !slices.Equal(got, []string{HostBank, accBankApp}) {
		t.Fatalf("recalled banks %v", got)
	}
	for _, c := range calls {
		switch c.Bank {
		case accBankApp:
			if !slices.Equal(c.Tags, []string{"group:g1"}) || c.TagsMatch != "all" {
				t.Errorf("repo bank filter: tags %v match %q", c.Tags, c.TagsMatch)
			}
		case HostBank:
			if len(c.Tags) != 0 {
				t.Errorf("host bank has a filter: %v", c.Tags)
			}
		}
		for _, tag := range c.Tags {
			if strings.HasPrefix(tag, "issue:") || strings.HasPrefix(tag, "session:") {
				t.Errorf("rank hint %q used as a filter", tag)
			}
		}
		if c.MaxTokens != 1500 {
			t.Errorf("max_tokens %d, want the default recall budget 1500", c.MaxTokens)
		}
		if !slices.Equal(accSorted(c.Types), []string{"experience", "observation", "world"}) {
			t.Errorf("default types %v", c.Types)
		}
	}
	if !strings.HasPrefix(res.Text, "[aiman] memory:") || !strings.Contains(res.Text, "use make ci") {
		t.Fatalf("text %q", res.Text)
	}
}

func TestBrokerRecallUngroupedHasNoGroupFilter(t *testing.T) {
	for _, group := range []string{"", "ungrouped"} {
		r := accRig(t, Config{})
		s := accSessUngrouped()
		s.Group = group
		if _, err := r.b.Recall(context.Background(), accAs(s), RecallRequest{Query: "q"}); err != nil {
			t.Fatal(err)
		}
		for _, c := range r.h.Recalls() {
			if len(c.Tags) != 0 {
				t.Errorf("group %q: %s has tags %v", group, c.Bank, c.Tags)
			}
		}
	}
}

func TestBrokerRecallTypesMapToHindsight(t *testing.T) {
	cases := map[string][]string{
		"fact":        {"experience", "world"},
		"observation": {"observation"},
	}
	for typ, want := range cases {
		r := accRig(t, Config{})
		if _, err := r.b.Recall(context.Background(), accAs(accSessA()), RecallRequest{Query: "q", Types: []string{typ}}); err != nil {
			t.Fatal(err)
		}
		for _, c := range r.h.Recalls() {
			if !slices.Equal(accSorted(c.Types), want) {
				t.Errorf("type %s: sent %v", typ, c.Types)
			}
		}
	}
	r := accRig(t, Config{})
	if _, err := r.b.Recall(context.Background(), accAs(accSessA()), RecallRequest{Query: "q", Types: []string{"bogus"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown type: %v", err)
	}
}

func TestBrokerRecallRanksIssueAndSessionHintsWithoutFiltering(t *testing.T) {
	r := accRig(t, Config{})
	r.h.SetRecall(accBankApp,
		memorytest.Result{ID: "plain", Text: "plain fact", Score: 0.5},
		memorytest.Result{ID: "sess", Text: "session fact", Score: 0.5, Tags: []string{"session:sess-a"}},
		memorytest.Result{ID: "issue", Text: "issue fact", Score: 0.5, Tags: []string{"issue:ABC-1"}},
		memorytest.Result{ID: "top", Text: "top fact", Score: 0.9},
	)
	res, err := r.b.Recall(context.Background(), accAs(accSessA()), RecallRequest{Query: "q", Types: []string{"fact"}})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, it := range res.Items {
		if it.Bank == accBankApp {
			ids = append(ids, it.ID)
		}
	}
	if !slices.Equal(ids, []string{"top", "issue", "sess", "plain"}) {
		t.Fatalf("order %v, want top, issue (x1.2), session (x1.1), plain", ids)
	}
}

func TestBrokerRecallCutsTextAtBudget(t *testing.T) {
	r := accRig(t, Config{})
	var rs []memorytest.Result
	for i := 0; i < 20; i++ {
		rs = append(rs, memorytest.Result{ID: fmt.Sprint(i), Text: accProse(200), Score: 1 - float64(i)/100})
	}
	r.h.SetRecall(accBankApp, rs...)
	res, err := r.b.Recall(context.Background(), accAs(accSessA()), RecallRequest{Query: "q", BudgetTokens: 100})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || utf8.RuneCountInString(res.Text) > 400 {
		t.Fatalf("truncated=%v runes=%d, want at most budget_tokens*4", res.Truncated, utf8.RuneCountInString(res.Text))
	}
	for _, c := range r.h.Recalls() {
		if c.MaxTokens != 100 {
			t.Errorf("max_tokens %d", c.MaxTokens)
		}
	}
}

func TestBrokerRecallPageTypePutsOverviewFirst(t *testing.T) {
	r := accRig(t, Config{})
	r.h.SetPages(accBankApp, memorytest.Page{ID: "p-1", Name: "overview", Body: "Overview: Go TUI, make ci gates."})
	r.h.SetRecall(accBankApp, memorytest.Result{ID: "m1", Text: "use make ci", Score: 0.9})
	res, err := r.b.Recall(context.Background(), accAs(accSessA()), RecallRequest{Query: "q", Types: []string{"page", "fact"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) == 0 || res.Items[0].Type != "page" || !strings.Contains(res.Items[0].Text, "make ci gates") {
		t.Fatalf("items %+v", res.Items)
	}
	if strings.Index(res.Text, "make ci gates") > strings.Index(res.Text, "use make ci") {
		t.Fatalf("overview not first in text: %q", res.Text)
	}
}

func TestBrokerWorkspaceReadsAndWritesEveryMember(t *testing.T) {
	r := accRig(t, Config{})
	ctx := context.Background()
	if _, err := r.b.Recall(ctx, accAs(accSessWorkspace()), RecallRequest{Query: "q"}); err != nil {
		t.Fatal(err)
	}
	if got := accRecallBanks(r.h.Recalls()); !slices.Equal(got, []string{HostBank, "repo:o__one", "repo:o__two"}) {
		t.Fatalf("workspace recall banks %v", got)
	}
	res, err := r.b.Retain(ctx, accAs(accSessWorkspace()), RetainRequest{Text: "both repos share the proto package"})
	if err != nil {
		t.Fatal(err)
	}
	if got := accSorted(res.Banks); !slices.Equal(got, []string{"repo:o__one", "repo:o__two"}) || len(res.Ops) != 2 {
		t.Fatalf("workspace retain: %+v", res)
	}
}

func TestBrokerWorkspaceTurnsGoToTouchedMember(t *testing.T) {
	r := accRig(t, Config{})
	ctx := context.Background()
	r.turns.set(Cursor{Path: "t.jsonl", Offset: 2},
		accAgent(accProse(300)),
		accTool("Edit", `{"file_path":"/w/ws/two/api/x.go","old_string":"a","new_string":"b"}`, "ok"))
	res, err := r.b.RetainTurns(ctx, accAs(accSessWorkspace()), "")
	if err != nil || !res.Queued {
		t.Fatalf("retain_turns: %+v %v", res, err)
	}
	if !slices.Equal(res.Banks, []string{"repo:o__two"}) {
		t.Fatalf("banks %v, want only the touched member", res.Banks)
	}

	r.clock.Add(11 * time.Minute)
	r.turns.set(Cursor{Path: "t.jsonl", Offset: 3}, accAgent(accProse(300)))
	res, err = r.b.RetainTurns(ctx, accAs(accSessWorkspace()), "")
	if err != nil || !slices.Equal(accSorted(res.Banks), []string{"repo:o__one", "repo:o__two"}) {
		t.Fatalf("a turn with no tool path goes to every member: %+v %v", res, err)
	}
}

func TestBrokerHiddenHelpersNeverRetainAndReadParentScope(t *testing.T) {
	parent := accSessA()
	for _, role := range []domain.SessionRole{domain.SessionRoleConsult, domain.SessionRoleHandover,
		domain.SessionRoleReviewer, domain.SessionRoleOverview, domain.SessionRoleFixer} {
		t.Run(string(role), func(t *testing.T) {
			r := accRig(t, Config{})
			ctx := context.Background()
			helper := domain.Session{ID: "sess-a-" + string(role), Role: role, ParentID: parent.ID,
				RepoName: "other/repo", Group: "g9", WorkingDirectory: "/tmp/x"}
			c := Caller{Session: helper, Parent: &parent}
			_, err := r.b.Retain(ctx, c, RetainRequest{Text: "a fact from a helper"})
			if !errors.Is(err, ErrScope) || !strings.Contains(err.Error(), "hidden sessions do not retain") {
				t.Fatalf("retain: %v", err)
			}
			r.turns.set(Cursor{Offset: 1}, accAgent(accProse(400)))
			if _, err := r.b.RetainTurns(ctx, c, "session_end"); !errors.Is(err, ErrScope) {
				t.Fatalf("retain_turns: %v", err)
			}
			if len(r.turns.calls()) != 0 {
				t.Fatal("a hidden helper's transcript was read")
			}
			if _, err := r.b.Recall(ctx, c, RecallRequest{Query: "q"}); err != nil {
				t.Fatal(err)
			}
			for _, call := range r.h.Recalls() {
				if call.Bank == accBankApp && !slices.Equal(call.Tags, []string{"group:g1"}) {
					t.Errorf("parent's group filter not used: %v", call.Tags)
				}
			}
			if got := accRecallBanks(r.h.Recalls()); !slices.Equal(got, []string{HostBank, accBankApp}) {
				t.Fatalf("helper recall banks %v, want the parent's", got)
			}
			if rows, _ := r.b.QueueRows(ctx); len(rows) != 0 {
				t.Fatalf("queued for a helper: %+v", rows)
			}
		})
	}

	r := accRig(t, Config{})
	orphan := Caller{Session: domain.Session{ID: "c1", Role: domain.SessionRoleConsult, RepoName: "Owner/App"}}
	if _, err := r.b.Recall(context.Background(), orphan, RecallRequest{Query: "q"}); err != nil {
		t.Fatal(err)
	}
	if got := accRecallBanks(r.h.Recalls()); !slices.Equal(got, []string{HostBank}) {
		t.Fatalf("helper with no parent reads %v, want host only", got)
	}
}

func TestBrokerHostAndOtherRepoAreOperatorOnly(t *testing.T) {
	r := accRig(t, Config{})
	ctx := context.Background()
	s := accAs(accSessA())
	if _, err := r.b.Retain(ctx, s, RetainRequest{Text: "x fact", Host: true}); !errors.Is(err, ErrNeedsOperator) {
		t.Errorf("session host write: %v", err)
	}
	if _, err := r.b.Retain(ctx, s, RetainRequest{Text: "x fact", Repo: "owner/other"}); !errors.Is(err, ErrNeedsOperator) {
		t.Errorf("session repo write: %v", err)
	}
	if _, err := r.b.Recall(ctx, s, RecallRequest{Query: "q", Repo: "owner/other"}); !errors.Is(err, ErrNeedsOperator) {
		t.Errorf("session repo recall: %v", err)
	}
	if _, err := r.b.Pages(ctx, s, "owner/other", ""); !errors.Is(err, ErrNeedsOperator) {
		t.Errorf("session repo pages: %v", err)
	}
	if _, err := r.b.Reflect(ctx, s, "why?", "owner/other"); !errors.Is(err, ErrNeedsOperator) {
		t.Errorf("session repo reflect: %v", err)
	}
	if err := r.b.Forget(ctx, s, accBankApp, "m1"); !errors.Is(err, ErrNeedsOperator) {
		t.Errorf("session forget: %v", err)
	}
	if rows, _ := r.b.QueueRows(ctx); len(rows) != 0 {
		t.Fatalf("a refused write queued: %+v", rows)
	}

	res, err := r.b.Retain(ctx, accOperator, RetainRequest{Text: "operator prefers short replies", Host: true})
	if err != nil || !slices.Equal(res.Banks, []string{HostBank}) {
		t.Fatalf("operator host write: %+v %v", res, err)
	}
	res, err = r.b.Retain(ctx, accOperator, RetainRequest{Text: "other repo uses bazel", Repo: "Owner/Other"})
	if err != nil || !slices.Equal(res.Banks, []string{"repo:owner__other"}) {
		t.Fatalf("operator repo write: %+v %v", res, err)
	}
	if _, err := r.b.Retain(ctx, accOperator, RetainRequest{Text: "nowhere"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("operator write with no bank: %v", err)
	}
	if _, err := r.b.Recall(ctx, accOperator, RecallRequest{Query: "q", Repo: "Owner/Other"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range r.h.Recalls() {
		if len(c.Tags) != 0 {
			t.Errorf("operator recall has a filter: %+v", c)
		}
	}
	if got := accRecallBanks(r.h.Recalls()); !slices.Equal(got, []string{HostBank, "repo:owner__other"}) {
		t.Fatalf("operator recall banks %v", got)
	}
}

func TestBrokerSessionWithNoRepoReadsHostAndRetainsNothing(t *testing.T) {
	r := accRig(t, Config{})
	ctx := context.Background()
	s := accAs(domain.Session{ID: "sess-n", Group: "g1", WorkingDirectory: "/w/n"})
	if _, err := r.b.Recall(ctx, s, RecallRequest{Query: "q"}); err != nil {
		t.Fatal(err)
	}
	if got := accRecallBanks(r.h.Recalls()); !slices.Equal(got, []string{HostBank}) {
		t.Fatalf("banks %v", got)
	}
	if _, err := r.b.Retain(ctx, s, RetainRequest{Text: "x fact"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("retain with no repo: %v", err)
	}
	r.turns.set(Cursor{Offset: 1}, accAgent(accProse(400)))
	res, err := r.b.RetainTurns(ctx, s, "session_end")
	if err != nil || res.Queued || res.Skipped != "no_bank" {
		t.Fatalf("retain_turns with no repo: %+v %v", res, err)
	}
}

// --- retain ---

func TestBrokerRetainSetsTagsEntitiesAndObservationScope(t *testing.T) {
	r := accRig(t, Config{})
	ctx := context.Background()
	if _, err := r.b.Retain(ctx, accAs(accSessA()), RetainRequest{Text: "flaky test fixed by raising the timeout"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.b.Retain(ctx, accAs(accSessUngrouped()), RetainRequest{Text: "no issue here, plain repo fact", Type: "fact"}); err != nil {
		t.Fatal(err)
	}
	r.drainUntil(t, 8, "done")
	got := r.h.Retains()
	if len(got) != 2 {
		t.Fatalf("retains %+v", got)
	}
	var withIssue, plain memorytest.Retained
	for _, g := range got {
		if strings.HasPrefix(g.Content, "flaky") {
			withIssue = g
		} else {
			plain = g
		}
	}
	for _, tag := range []string{"session:sess-a", "group:g1", "issue:ABC-1", "kind:note"} {
		if !slices.Contains(withIssue.Tags, tag) {
			t.Errorf("tag %s missing: %v", tag, withIssue.Tags)
		}
	}
	if !slices.Contains(withIssue.Entities, "owner/app") || !slices.Contains(withIssue.Entities, "ABC-1") {
		t.Errorf("entities %v", withIssue.Entities)
	}
	if scopes, _ := json.Marshal(withIssue.ObservationScopes); string(scopes) != `[["issue:ABC-1"]]` {
		t.Errorf("observation_scopes %s", scopes)
	}
	if withIssue.Strategy != "notes" || withIssue.Bank != accBankApp {
		t.Errorf("a note: %+v", withIssue)
	}
	if !strings.HasPrefix(withIssue.DocumentID, "note:") {
		t.Errorf("note document %q", withIssue.DocumentID)
	}
	for _, tag := range plain.Tags {
		if strings.HasPrefix(tag, "group:") || strings.HasPrefix(tag, "issue:") {
			t.Errorf("ungrouped session without issue got %s", tag)
		}
	}
	if plain.ObservationScopes != nil || plain.Strategy != "" {
		t.Errorf("a fact with no issue: %+v", plain)
	}
}

func TestBrokerRetainTextBoundsAndRedaction(t *testing.T) {
	r := accRig(t, Config{})
	r.b.SetRedactions(func() []string { return []string{accSecret} })
	ctx := context.Background()
	if _, err := r.b.Retain(ctx, accAs(accSessA()), RetainRequest{Text: ""}); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty text: %v", err)
	}
	if _, err := r.b.Retain(ctx, accAs(accSessA()), RetainRequest{Text: strings.Repeat("x", 16<<10+1)}); !errors.Is(err, ErrInvalid) {
		t.Errorf("text over 16 KiB: %v", err)
	}
	if _, err := r.b.Retain(ctx, accAs(accSessA()), RetainRequest{Text: "x", Type: "page"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad type: %v", err)
	}
	res, err := r.b.Retain(ctx, accAs(accSessA()), RetainRequest{Text: "deploy used " + accSecret + " and ghp_abcdefghijklmnopqrstuvwxyz0123"})
	if err != nil || !res.Queued || res.Op == 0 {
		t.Fatalf("retain: %+v %v", res, err)
	}
	file := filepath.Join(r.dir, "queue", fmt.Sprintf("%d.txt", res.Op))
	st, err := os.Stat(file)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("queue text %s: %v %v", file, st, err)
	}
	if b, _ := os.ReadFile(file); strings.Contains(string(b), accSecret) {
		t.Fatal("the queue file holds the secret")
	}
	r.drainUntil(t, 8, "done")
	got := r.h.Retains()
	if len(got) != 1 || strings.Contains(got[0].Content, accSecret) || strings.Contains(got[0].Content, "ghp_") ||
		!strings.Contains(got[0].Content, "[redacted]") {
		t.Fatalf("content sent: %+v", got)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("queue text not removed after done: %v", err)
	}
	rows := r.ledger.of(domain.EventMemoryRetained)
	if len(rows) != 1 || rows[0].Ledger != "sess-a" {
		t.Fatalf("ledger %+v", rows)
	}
	var p struct {
		Op     int64  `json:"op"`
		Bank   string `json:"bank"`
		Kind   string `json:"kind"`
		Bytes  int    `json:"bytes"`
		SHA256 string `json:"sha256"`
		State  string `json:"state"`
	}
	_ = json.Unmarshal([]byte(rows[0].Payload), &p)
	sum := sha256.Sum256([]byte(got[0].Content))
	if p.Op != res.Op || p.Bank != accBankApp || p.Kind != "note" || p.Bytes != len(got[0].Content) ||
		p.SHA256 != hex.EncodeToString(sum[:]) || p.State != "done" {
		t.Fatalf("memory.retained payload %s", rows[0].Payload)
	}
	if strings.Contains(rows[0].Payload, "deploy used") {
		t.Fatal("ledger holds the text")
	}
}

// --- normalisation ---

func TestBrokerNormaliseTurnsGolden(t *testing.T) {
	filler := accProse(250)
	head := "Agent: " + filler + "\n\n"
	long := strings.Repeat("x", 2500)
	cases := []struct {
		name  string
		items []transcript.Item
		want  string
		paths []string
	}{
		{
			name: "tool lines and cut",
			items: []transcript.Item{
				accAgent(filler),
				accTool("Bash", `{"command":"go test ./..."}`, long),
				accTool("Edit", `{"file_path":"/w/a/main.go","old_string":"a","new_string":"b"}`, "ok"),
				accTool("Read", `{"path":"/w/a/README.md"}`, ""),
			},
			want:  head + "Tool Bash\n" + strings.Repeat("x", 2000) + "\n[cut 500 chars]\n\nTool Edit /w/a/main.go\nok\n\nTool Read /w/a/README.md",
			paths: []string{"/w/a/main.go", "/w/a/README.md"},
		},
		{
			name: "strip memory, notes and hook wrappers",
			items: []transcript.Item{
				accAgent(filler),
				accUser("[aiman] memory:\n- old fact one\n- old fact two\n\nPlease fix the build."),
				accAgent("<system-reminder>\nhook stuff\n</system-reminder>\nDone."),
				accUser("[aiman] notes queued for you while you worked:\nnote one\n\nThanks."),
				accAgent(`{"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":"x"}}` + "\nShipped."),
				accUser("[aiman] memory:\n- only injected text"),
			},
			want: head + "User: Please fix the build.\n\nAgent: Done.\n\nUser: Thanks.\n\nAgent: Shipped.",
		},
		{
			name: "secrets masked",
			items: []transcript.Item{
				accAgent(filler),
				accAgent("deployed with " + accSecret + " and ghp_abcdefghijklmnopqrstuvwxyz0123"),
			},
			want: head + "Agent: deployed with [redacted] and [redacted]",
		},
		{
			name: "thinking, system and subagent dropped",
			items: []transcript.Item{
				accAgent(filler),
				{ID: "th", Kind: transcript.KindThinking, Text: "secret plan"},
				{ID: "sy", Kind: transcript.KindSystem, Text: "compacted"},
				{ID: "sa", Kind: transcript.KindSubagent, Text: "child"},
				accUser("ok"),
			},
			want: head + "User: ok",
		},
		{
			name:  "under 200 characters is dropped",
			items: []transcript.Item{accUser("hi"), accAgent("hello, what next?")},
			want:  "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := NormaliseTurns(c.items, []string{accSecret})
			if d.Text != c.want {
				t.Fatalf("text:\n%q\nwant:\n%q", d.Text, c.want)
			}
			if c.paths != nil && !slices.Equal(d.Paths, c.paths) {
				t.Fatalf("paths %v, want %v", d.Paths, c.paths)
			}
			if d.Cut {
				t.Fatal("cut set for a small delta")
			}
		})
	}
}

func TestBrokerNormaliseCutsOldestAt64KiB(t *testing.T) {
	var items []transcript.Item
	for i := 0; i < 100; i++ {
		items = append(items, transcript.Item{ID: fmt.Sprint(i), Kind: transcript.KindAssistant,
			Text: fmt.Sprintf("item-%03d ", i) + accProse(1000)})
	}
	d := NormaliseTurns(items, nil)
	if !d.Cut || len(d.Text) > 64<<10 {
		t.Fatalf("cut=%v len=%d", d.Cut, len(d.Text))
	}
	if !strings.Contains(d.Text, "item-099 ") || strings.Contains(d.Text, "item-000 ") {
		t.Fatal("the oldest items must go first")
	}
}

// --- retain_turns ---

func TestBrokerRetainTurnsAppendsOneDocumentPerSession(t *testing.T) {
	r := accRig(t, Config{})
	ctx := context.Background()
	r.turns.set(Cursor{Path: "/t/a.jsonl", Offset: 3}, accUser("fix the flaky test"), accAgent(accProse(300)))
	res, err := r.b.RetainTurns(ctx, accAs(accSessA()), "stop")
	if err != nil || !res.Queued || !slices.Equal(res.Banks, []string{accBankApp}) {
		t.Fatalf("first: %+v %v", res, err)
	}
	r.drainUntil(t, 8, "done")

	r.clock.Add(11 * time.Minute)
	r.turns.set(Cursor{Path: "/t/a.jsonl", Offset: 5}, accAgent(accProse(400)))
	if res, err := r.b.RetainTurns(ctx, accAs(accSessA()), "stop"); err != nil || !res.Queued {
		t.Fatalf("second: %+v %v", res, err)
	}
	r.drainUntil(t, 8, "done")

	calls := r.turns.calls()
	if len(calls) != 2 || calls[0] != (Cursor{}) || calls[1] != (Cursor{Path: "/t/a.jsonl", Offset: 3}) {
		t.Fatalf("cursors passed %+v", calls)
	}
	got := r.h.Retains()
	if len(got) != 2 {
		t.Fatalf("retains %+v", got)
	}
	for _, g := range got {
		if g.DocumentID != "session:sess-a" || g.UpdateMode != "append" || !slices.Contains(g.Tags, "kind:turns") || g.Strategy != "" {
			t.Errorf("turn retain %+v", g)
		}
	}
	rows, _ := r.b.QueueRows(ctx)
	for _, row := range rows {
		if row.Document != "session:sess-a" || row.Kind != "turns" || row.SessionID != "sess-a" {
			t.Errorf("row %+v", row)
		}
	}
}

func TestBrokerRetainTurnsIntervalAndForcingEvents(t *testing.T) {
	r := accRig(t, Config{RetainEvery: 10 * time.Minute})
	ctx := context.Background()
	r.turns.set(Cursor{Offset: 1}, accAgent(accProse(300)))
	if res, err := r.b.RetainTurns(ctx, accAs(accSessA()), "stop"); err != nil || !res.Queued {
		t.Fatalf("first: %+v %v", res, err)
	}
	r.clock.Add(time.Minute)
	reads := len(r.turns.calls())
	res, err := r.b.RetainTurns(ctx, accAs(accSessA()), "stop")
	if err != nil || res.Queued || res.Skipped != "interval" {
		t.Fatalf("inside the interval: %+v %v", res, err)
	}
	if len(r.turns.calls()) != reads {
		t.Fatal("an interval skip read the transcript")
	}
	for i, ev := range []string{"pre_compact", "handover", "session_end"} {
		r.turns.set(Cursor{Offset: int64(2 + i)}, accAgent(accProse(300)))
		if res, err := r.b.RetainTurns(ctx, accAs(accSessA()), ev); err != nil || !res.Queued {
			t.Fatalf("%s must skip the interval: %+v %v", ev, res, err)
		}
	}
	if _, err := r.b.RetainTurns(ctx, accAs(accSessA()), "bogus"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown event: %v", err)
	}
	r.clock.Add(10 * time.Minute)
	r.turns.set(Cursor{Offset: 9}, accAgent(accProse(300)))
	if res, err := r.b.RetainTurns(ctx, accAs(accSessA()), "stop"); err != nil || !res.Queued {
		t.Fatalf("after the interval: %+v %v", res, err)
	}
}

func TestBrokerRetainTurnsSkips(t *testing.T) {
	r := accRig(t, Config{})
	ctx := context.Background()
	r.turns.set(Cursor{Offset: 2}, accUser("hi"), accAgent("short"))
	res, err := r.b.RetainTurns(ctx, accAs(accSessA()), "session_end")
	if err != nil || res.Queued || res.Skipped != "empty" {
		t.Fatalf("short delta: %+v %v", res, err)
	}
	r.turns.set(Cursor{Offset: 4}, accAgent(accProse(300)))
	if res, err := r.b.RetainTurns(ctx, accAs(accSessA()), "session_end"); err != nil || !res.Queued {
		t.Fatalf("after a short delta: %+v %v", res, err)
	}
	if calls := r.turns.calls(); calls[1] != calls[0] {
		t.Fatalf("an empty delta moved the cursor: %+v", calls)
	}

	r.turns.err = ErrNoReader
	res, err = r.b.RetainTurns(ctx, accAs(accSessUngrouped()), "session_end")
	if err != nil || res.Queued || res.Skipped != "no_reader" {
		t.Fatalf("no reader: %+v %v", res, err)
	}
}

// --- queue ---

func TestBrokerQueueHeldWhileEngineDownThenDrains(t *testing.T) {
	r := accRig(t, Config{})
	ctx := context.Background()
	r.h.SetHealthy(false)
	res, err := r.b.Retain(ctx, accAs(accSessA()), RetainRequest{Text: "kept while the engine is down", Type: "fact"})
	if err != nil || !res.Queued {
		t.Fatalf("retain while down must queue: %+v %v", res, err)
	}
	if err := r.b.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if row := accStateOf(t, r, res.Op); row.State != "held" {
		t.Fatalf("state %q, want held", row.State)
	}
	if n := r.h.Count("POST", "/memories"); n != 0 {
		t.Fatalf("%d retains sent while down", n)
	}
	r.h.SetHealthy(true)
	r.clock.Add(10 * time.Second)
	r.drainUntil(t, 8, "done")
	if row := accStateOf(t, r, res.Op); row.State != "done" {
		t.Fatalf("state %q, want done", row.State)
	}
	if len(r.h.Retains()) != 1 {
		t.Fatalf("retains %+v", r.h.Retains())
	}
	if rows := r.ledger.of(domain.EventMemoryRetained); len(rows) != 1 || !strings.Contains(rows[0].Payload, `"state":"done"`) {
		t.Fatalf("ledger %+v", rows)
	}
}

func TestBrokerQueueDropsAfterThirdFailure(t *testing.T) {
	for _, mode := range []string{"operation failed", "http 500"} {
		t.Run(mode, func(t *testing.T) {
			r := accRig(t, Config{})
			ctx := context.Background()
			if mode == "http 500" {
				r.h.SetRetainStatus(500)
			} else {
				r.h.SetOperationStatus("failed")
			}
			res, err := r.b.Retain(ctx, accAs(accSessA()), RetainRequest{Text: "doomed fact", Type: "fact"})
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 15; i++ {
				if err := r.b.Drain(ctx); err != nil {
					t.Fatal(err)
				}
				if accStateOf(t, r, res.Op).State == "dropped" {
					break
				}
				r.clock.Add(31 * time.Minute)
			}
			row := accStateOf(t, r, res.Op)
			if row.State != "dropped" || row.Attempts != 3 {
				t.Fatalf("row %+v, want dropped after 3 attempts", row)
			}
			if n := len(r.h.Retains()); n != 3 {
				t.Fatalf("%d sends, want 3", n)
			}
			if _, err := os.Stat(filepath.Join(r.dir, "queue", fmt.Sprintf("%d.txt", res.Op))); !os.IsNotExist(err) {
				t.Fatal("queue text kept after drop")
			}
			if rows := r.ledger.of(domain.EventMemoryRetained); len(rows) != 1 || !strings.Contains(rows[0].Payload, `"state":"dropped"`) {
				t.Fatalf("ledger %+v", rows)
			}
		})
	}
}

func TestBrokerQueueBackoffBetweenFailures(t *testing.T) {
	r := accRig(t, Config{})
	ctx := context.Background()
	r.h.SetRetainStatus(500)
	res, _ := r.b.Retain(ctx, accAs(accSessA()), RetainRequest{Text: "retry me", Type: "fact"})
	for i := 0; i < 3; i++ {
		_ = r.b.Drain(ctx)
	}
	if n := len(r.h.Retains()); n != 1 {
		t.Fatalf("%d sends before the 1m backoff, want 1", n)
	}
	if row := accStateOf(t, r, res.Op); row.State != "failed" || row.Attempts != 1 {
		t.Fatalf("row %+v", row)
	}
	r.clock.Add(61 * time.Second)
	_ = r.b.Drain(ctx)
	if n := len(r.h.Retains()); n != 2 {
		t.Fatalf("%d sends after 1m, want 2", n)
	}
}

func TestBrokerQueueDailyCapHoldsFactsAndNotes(t *testing.T) {
	r := accRig(t, Config{DailyRetainTokens: 1000})
	ctx := context.Background()
	r.h.AddBank(accBankApp)
	r.h.SetLLM(accBankApp, memorytest.Bucket{Time: r.clock.Now().Add(-time.Hour), Tokens: 1500})
	fact, err := r.b.Retain(ctx, accAs(accSessA()), RetainRequest{Text: "a fact that needs extraction", Type: "fact"})
	if err != nil {
		t.Fatal(err)
	}
	note, err := r.b.Retain(ctx, accAs(accSessA()), RetainRequest{Text: "a verbatim note, no LLM"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		_ = r.b.Drain(ctx)
	}
	if row := accStateOf(t, r, fact.Op); row.State != "held" {
		t.Fatalf("fact %+v, want held by the cap", row)
	}
	if row := accStateOf(t, r, note.Op); row.State != "held" {
		t.Fatalf("note %+v, want held by the cap: a note still spends consolidation tokens", row)
	}
	st, err := r.b.Status(ctx)
	if err != nil || st.Today.Tokens != 1500 || st.Today.Cap != 1000 || st.Queue.Held != 2 {
		t.Fatalf("status %+v %v", st, err)
	}
	if _, err := r.b.Reflect(ctx, accAs(accSessA()), "why?", ""); !errors.Is(err, ErrBudget) {
		t.Fatalf("reflect over the cap: %v", err)
	}
	if len(r.h.Reflects()) != 0 {
		t.Fatal("reflect reached the engine over the cap")
	}

	// Local midnight resets the count; the bucket is yesterday's now.
	now := r.clock.Now()
	r.clock.Add(time.Date(now.Year(), now.Month(), now.Day()+1, 0, 30, 0, 0, time.Local).Sub(now))
	r.drainUntil(t, 10, "done")
	if row := accStateOf(t, r, fact.Op); row.State != "done" {
		t.Fatalf("fact after midnight %+v", row)
	}
}

func TestBrokerQueueHeldWithoutLLMKey(t *testing.T) {
	r := accRig(t, Config{})
	ctx := context.Background()
	*r.llm = "missing_key"
	fact, _ := r.b.Retain(ctx, accAs(accSessA()), RetainRequest{Text: "needs the LLM", Type: "fact"})
	note, _ := r.b.Retain(ctx, accAs(accSessA()), RetainRequest{Text: "a verbatim note"})
	for i := 0; i < 6; i++ {
		_ = r.b.Drain(ctx)
	}
	if accStateOf(t, r, fact.Op).State != "held" || accStateOf(t, r, note.Op).State != "held" {
		t.Fatalf("fact %+v note %+v", accStateOf(t, r, fact.Op), accStateOf(t, r, note.Op))
	}
	if st, _ := r.b.Status(ctx); st.LLM != "missing_key" {
		t.Fatalf("status llm %q", st.LLM)
	}
	*r.llm = "ok"
	r.drainUntil(t, 10, "done")
	if accStateOf(t, r, fact.Op).State != "done" || accStateOf(t, r, note.Op).State != "done" {
		t.Fatal("rows not drained once the key exists")
	}
}

func TestBrokerQueueOneSentRowPerBank(t *testing.T) {
	r := accRig(t, Config{})
	ctx := context.Background()
	r.h.SetOperationStatus("processing")
	for i := 0; i < 3; i++ {
		if _, err := r.b.Retain(ctx, accAs(accSessA()), RetainRequest{Text: fmt.Sprintf("fact %d", i), Type: "fact"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.b.Retain(ctx, accOperator, RetainRequest{Text: "host fact", Host: true, Type: "fact"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		_ = r.b.Drain(ctx)
	}
	rows, _ := r.b.QueueRows(ctx)
	sent := map[string]int{}
	for _, row := range rows {
		if row.State == "sent" {
			sent[row.Bank]++
		}
	}
	if sent[accBankApp] != 1 || sent[HostBank] != 1 {
		t.Fatalf("sent per bank %v, want one each", sent)
	}
}

// --- reflect, pages, forget, status ---

func TestBrokerReflectScopedAndCites(t *testing.T) {
	r := accRig(t, Config{})
	r.h.SetReflect("Because the API drops requests.", "m1", "m2")
	res, err := r.b.Reflect(context.Background(), accAs(accSessA()), "why the retry loop?", "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Answer != "Because the API drops requests." || !slices.Equal(res.Cited, []string{"m1", "m2"}) {
		t.Fatalf("reflect %+v", res)
	}
	calls := r.h.Reflects()
	if len(calls) != 1 || calls[0]["_bank"] != accBankApp || calls[0]["tags_match"] != "all" {
		t.Fatalf("reflect call %+v", calls)
	}
	if tags := accStrs(calls[0]["tags"]); !slices.Equal(tags, []string{"group:g1"}) {
		t.Fatalf("reflect tags %v", tags)
	}
}

func accStrs(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, e := range list {
		s, _ := e.(string)
		out = append(out, s)
	}
	return out
}

func TestBrokerPagesListAndRead(t *testing.T) {
	r := accRig(t, Config{})
	ctx := context.Background()
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	r.h.SetPages(accBankApp,
		memorytest.Page{ID: "p-1", Name: "overview", Body: "Overview body", At: at},
		memorytest.Page{ID: "p-2", Name: "pitfalls", Body: "Pitfalls body", At: at})
	res, err := r.b.Pages(ctx, accAs(accSessA()), "", "")
	if err != nil || len(res.Pages) != 2 || res.Page != nil {
		t.Fatalf("list %+v %v", res, err)
	}
	for _, key := range []string{"overview", "p-1"} {
		res, err = r.b.Pages(ctx, accAs(accSessA()), "", key)
		if err != nil || res.Page == nil || res.Page.Text != "Overview body" || res.Page.ID != "p-1" || !res.Page.UpdatedAt.Equal(at) {
			t.Fatalf("read %q: %+v %v", key, res, err)
		}
	}
	if _, err := r.b.Pages(ctx, accAs(accSessA()), "", "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown page: %v", err)
	}
}

func TestBrokerForgetInvalidates(t *testing.T) {
	r := accRig(t, Config{})
	ctx := context.Background()
	r.h.SetRecall(accBankApp, memorytest.Result{ID: "m1", Text: "stale fact"})
	if err := r.b.Forget(ctx, accOperator, accBankApp, "m1"); err != nil {
		t.Fatal(err)
	}
	if got := r.h.Invalidated(); !slices.Equal(got, []string{accBankApp + "|m1"}) {
		t.Fatalf("invalidated %v", got)
	}
	if err := r.b.Forget(ctx, accOperator, accBankApp, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	if err := r.b.Forget(ctx, accOperator, "not-a-bank", "m1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad bank: %v", err)
	}
	rows := r.ledger.of(domain.EventMemoryForgotten)
	if len(rows) != 1 || rows[0].Ledger != domain.MemoryLedger ||
		!strings.Contains(rows[0].Payload, `"id":"m1"`) || !strings.Contains(rows[0].Payload, accBankApp) {
		t.Fatalf("ledger %+v", rows)
	}
}

func TestBrokerRecallFailureIsDownAndLedgered(t *testing.T) {
	r := accRig(t, Config{})
	r.h.SetHealthy(false)
	_, err := r.b.Recall(context.Background(), accAs(accSessA()), RecallRequest{Query: "very-distinct-query-text"})
	if !errors.Is(err, ErrDown) {
		t.Fatalf("recall while down: %v", err)
	}
	rows := r.ledger.of(domain.EventMemoryRecallFailed)
	if len(rows) != 1 || rows[0].Ledger != "sess-a" || !strings.Contains(rows[0].Payload, `"reason":"down"`) ||
		strings.Contains(rows[0].Payload, "very-distinct") {
		t.Fatalf("ledger %+v", rows)
	}
	st, err := r.b.Status(context.Background())
	if err != nil || st.Engine.Healthy || st.RecallFailed24h != 1 {
		t.Fatalf("status %+v %v", st, err)
	}
	for _, call := range []func() error{
		func() error { _, err := r.b.Reflect(context.Background(), accAs(accSessA()), "q", ""); return err },
		func() error { _, err := r.b.Pages(context.Background(), accAs(accSessA()), "", ""); return err },
		func() error { return r.b.Forget(context.Background(), accOperator, accBankApp, "m1") },
	} {
		if err := call(); !errors.Is(err, ErrDown) {
			t.Errorf("read while down: %v", err)
		}
	}
}

func TestBrokerStatus(t *testing.T) {
	r := accRig(t, Config{DailyRetainTokens: 5000})
	ctx := context.Background()
	if _, err := r.b.Retain(ctx, accAs(accSessA()), RetainRequest{Text: "a note"}); err != nil {
		t.Fatal(err)
	}
	st, err := r.b.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || !st.Engine.Healthy || st.Engine.Version != "1.3.2" || st.LLM != "ok" ||
		st.Queue.Queued != 1 || st.Today.Cap != 5000 {
		t.Fatalf("status %+v", st)
	}
}
