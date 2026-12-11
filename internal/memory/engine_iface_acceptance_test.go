// Acceptance tests for B1. Do not edit.
//
// Spec: docs/specs/shared-memory.md 13.1. The broker calls only memory.Engine;
// *Client is the Hindsight adapter; Options.Engine is used when set, else
// Options.Client. A false capability makes the broker answer ErrUnsupported
// (reflect, pages), skip pages in recall (overview) or treat spend as 0.
//
// Contract assumed:
//
//	type Engine interface {
//		Capabilities() Caps
//		Health(ctx) error
//		Version(ctx) (string, error)
//		Banks(ctx) ([]string, error)
//		CreateBank(ctx, bank string) error
//		Retain(ctx, bank, op string, item RetainItem) error
//		Operation(ctx, bank, op string) (string, error)
//		Recall(ctx, bank string, q RecallQuery) ([]Hit, error)
//		Reflect(ctx, bank, query string, tags []string) (ReflectResult, error)
//		PageTree(ctx, bank string) ([]Page, error)
//		ReadPage(ctx, bank, id string) (Page, error)
//		Forget(ctx, bank, id string) error
//		BankStats(ctx, bank string) (BankStatus, error)
//		LLMTokensSince(ctx, bank string, since time.Time) (int, error)
//	}
//	type Caps struct{ Reflect, Overview, Pages, Spend bool }
//	type RetainItem struct{ Content, DocumentID, UpdateMode, Strategy string; Tags []string;
//		Entities []Entity; ObservationScopes [][]string; Metadata map[string]string }
//	type Entity struct{ Text string }
//	type RecallQuery struct{ Query string; Types []string; MaxTokens int; Tags []string; TagsMatch string }
//	type Hit struct{ ID, Text, Type string; Tags []string; MentionedAt time.Time; Score float64 }
//	var ErrUnsupported error
//	Options.Engine Engine
//
// Run: go test ./internal/memory -run TestEngineInterface

package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// Compile-time: *Client is an Engine.
var _ Engine = (*Client)(nil)

type eiCall struct {
	Method string
	Bank   string
	Arg    string
}

type eiEngine struct {
	mu      sync.Mutex
	caps    Caps
	calls   []eiCall
	items   []RetainItem
	queries []RecallQuery
	hits    map[string][]Hit
	banks   []string
	forget  error
}

func (e *eiEngine) note(method, bank, arg string) {
	e.mu.Lock()
	e.calls = append(e.calls, eiCall{method, bank, arg})
	e.mu.Unlock()
}

func (e *eiEngine) called(method string) []eiCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []eiCall
	for _, c := range e.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func (e *eiEngine) Capabilities() Caps { return e.caps }
func (e *eiEngine) Health(context.Context) error {
	e.note("Health", "", "")
	return nil
}
func (e *eiEngine) Version(context.Context) (string, error) {
	e.note("Version", "", "")
	return "fake-1", nil
}
func (e *eiEngine) Banks(context.Context) ([]string, error) {
	e.note("Banks", "", "")
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.banks), nil
}
func (e *eiEngine) CreateBank(_ context.Context, bank string) error {
	e.note("CreateBank", bank, "")
	e.mu.Lock()
	if !slices.Contains(e.banks, bank) {
		e.banks = append(e.banks, bank)
	}
	e.mu.Unlock()
	return nil
}
func (e *eiEngine) Retain(_ context.Context, bank, op string, item RetainItem) error {
	e.note("Retain", bank, op)
	e.mu.Lock()
	e.items = append(e.items, item)
	e.mu.Unlock()
	return nil
}
func (e *eiEngine) Operation(_ context.Context, bank, op string) (string, error) {
	e.note("Operation", bank, op)
	return "completed", nil
}
func (e *eiEngine) Recall(_ context.Context, bank string, q RecallQuery) ([]Hit, error) {
	e.note("Recall", bank, q.Query)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.queries = append(e.queries, q)
	return slices.Clone(e.hits[bank]), nil
}
func (e *eiEngine) Reflect(_ context.Context, bank, query string, _ []string) (ReflectResult, error) {
	e.note("Reflect", bank, query)
	return ReflectResult{Answer: "fake answer", Cited: []string{"m1"}}, nil
}
func (e *eiEngine) PageTree(_ context.Context, bank string) ([]Page, error) {
	e.note("PageTree", bank, "")
	return []Page{{ID: "p1", Bank: bank, Name: "overview"}}, nil
}
func (e *eiEngine) ReadPage(_ context.Context, bank, id string) (Page, error) {
	e.note("ReadPage", bank, id)
	return Page{ID: id, Bank: bank, Name: "overview", Text: "the overview text"}, nil
}
func (e *eiEngine) Forget(_ context.Context, bank, id string) error {
	e.note("Forget", bank, id)
	return e.forget
}
func (e *eiEngine) BankStats(_ context.Context, bank string) (BankStatus, error) {
	e.note("BankStats", bank, "")
	return BankStatus{ID: bank, Documents: 1, Facts: 2}, nil
}
func (e *eiEngine) LLMTokensSince(_ context.Context, bank string, _ time.Time) (int, error) {
	e.note("LLMTokensSince", bank, "")
	return 999999, nil
}

var eiAllCaps = Caps{Reflect: true, Overview: true, Pages: true, Spend: true}

func eiBroker(t *testing.T, e Engine, client *Client, cfg Config) *Broker {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "aiman.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.Local)
	b, err := NewBroker(Options{Engine: e, Client: client, DB: db, Dir: t.TempDir(), Config: cfg,
		Now: func() time.Time { return now }, LLM: func() string { return "ok" }})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEngineInterfaceClientCapabilitiesAllTrue(t *testing.T) {
	c := NewClient("http://127.0.0.1:1", "k", nil)
	if got := c.Capabilities(); got != eiAllCaps {
		t.Fatalf("Client caps = %+v, want all true", got)
	}
}

func TestEngineInterfaceClientNotFoundIsErrNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	c := NewClient(srv.URL, "k", nil)
	ctx := context.Background()
	if err := c.Forget(ctx, HostBank, "m1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Forget on 404 = %v, want ErrNotFound", err)
	}
	if _, err := c.ReadPage(ctx, HostBank, "p1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ReadPage on 404 = %v, want ErrNotFound", err)
	}
	st, err := c.Operation(ctx, HostBank, "op")
	if err != nil || st != "not_found" {
		t.Fatalf("Operation on 404 = %q, %v, want not_found, nil", st, err)
	}
}

func TestEngineInterfaceNeedsEngineOrClient(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "aiman.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := NewBroker(Options{DB: db, Dir: t.TempDir()}); err == nil {
		t.Fatal("NewBroker with neither Engine nor Client: want an error")
	}
	if _, err := NewBroker(Options{Engine: &eiEngine{}, DB: db, Dir: t.TempDir()}); err != nil {
		t.Fatalf("NewBroker with only Engine: %v", err)
	}
}

func TestEngineInterfaceEngineWinsOverClient(t *testing.T) {
	e := &eiEngine{caps: eiAllCaps}
	// A client whose server must never be called.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("client was called: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	b := eiBroker(t, e, NewClient(srv.URL, "k", nil), Config{})
	if _, err := b.Recall(context.Background(), Caller{Operator: true}, RecallRequest{Query: "deploy"}); err != nil {
		t.Fatal(err)
	}
	if len(e.called("Recall")) == 0 {
		t.Fatal("the engine saw no Recall")
	}
}

func TestEngineInterfaceRetainAndDrainGoThroughEngine(t *testing.T) {
	e := &eiEngine{caps: eiAllCaps}
	b := eiBroker(t, e, nil, Config{})
	ctx := context.Background()
	text := strings.Repeat("decided to keep the retry loop because the API drops requests ", 4)
	res, err := b.Retain(ctx, Caller{Operator: true}, RetainRequest{Text: text, Host: true})
	if err != nil || !res.Queued {
		t.Fatalf("Retain = %+v, %v", res, err)
	}
	if err := b.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	cb := e.called("CreateBank")
	if len(cb) != 1 || cb[0].Bank != HostBank {
		t.Fatalf("CreateBank calls = %+v, want one for host", cb)
	}
	rc := e.called("Retain")
	if len(rc) != 1 || rc[0].Bank != HostBank || rc[0].Arg == "" {
		t.Fatalf("Retain calls = %+v, want one for host with an op id", rc)
	}
	e.mu.Lock()
	item := e.items[0]
	e.mu.Unlock()
	if strings.TrimSpace(item.Content) != strings.TrimSpace(text) {
		t.Fatalf("retained content = %q", item.Content)
	}
	if item.Strategy != "notes" || !slices.Contains(item.Tags, "kind:note") {
		t.Fatalf("retained item = %+v, want strategy notes and tag kind:note", item)
	}
	if err := b.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	oc := e.called("Operation")
	if len(oc) == 0 || oc[0].Arg != rc[0].Arg || oc[0].Bank != HostBank {
		t.Fatalf("Operation calls = %+v, want the retain's op %q", oc, rc[0].Arg)
	}
	rows, err := b.QueueRows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].State != "done" {
		t.Fatalf("queue rows = %+v, want one done", rows)
	}
}

func TestEngineInterfaceRetainItemJSONUnchanged(t *testing.T) {
	// Queue rows store the item as JSON; rows queued before B1 must decode.
	old := `{"document_id":"session:s1","update_mode":"append","strategy":"notes","tags":["kind:turns"],` +
		`"entities":[{"text":"owner/app"}],"observation_scopes":[["issue:ABC-1"]],"metadata":{"cut":"true"}}`
	var it RetainItem
	if err := json.Unmarshal([]byte(old), &it); err != nil {
		t.Fatal(err)
	}
	if it.DocumentID != "session:s1" || it.UpdateMode != "append" || it.Strategy != "notes" ||
		len(it.Entities) != 1 || it.Entities[0].Text != "owner/app" ||
		len(it.ObservationScopes) != 1 || it.Metadata["cut"] != "true" {
		t.Fatalf("decoded %+v", it)
	}
	b, err := json.Marshal(RetainItem{Content: "x", Entities: []Entity{{Text: "o/n"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"content":"x"`) || !strings.Contains(string(b), `"entities":[{"text":"o/n"}]`) {
		t.Fatalf("encoded %s", b)
	}
}

func TestEngineInterfaceRecallGoesThroughEngine(t *testing.T) {
	e := &eiEngine{caps: eiAllCaps, hits: map[string][]Hit{
		HostBank:          {{ID: "h1", Text: "host fact", Type: "world", Score: 0.4}},
		"repo:owner__app": {{ID: "r1", Text: "repo fact", Type: "observation", Score: 0.9}},
	}}
	b := eiBroker(t, e, nil, Config{})
	res, err := b.Recall(context.Background(), Caller{Operator: true},
		RecallRequest{Query: "how to deploy", Repo: "owner/app"})
	if err != nil {
		t.Fatal(err)
	}
	rc := e.called("Recall")
	if len(rc) != 2 {
		t.Fatalf("Recall calls = %+v, want host and repo:owner__app", rc)
	}
	got := []string{rc[0].Bank, rc[1].Bank}
	slices.Sort(got)
	if want := []string{HostBank, "repo:owner__app"}; !slices.Equal(got, want) {
		t.Fatalf("Recall banks = %v, want %v", got, want)
	}
	e.mu.Lock()
	q := e.queries[0]
	e.mu.Unlock()
	if q.Query != "how to deploy" || q.MaxTokens != DefaultRecallBudget {
		t.Fatalf("query = %+v", q)
	}
	if len(res.Items) != 2 || res.Items[0].ID != "r1" || res.Items[0].Type != "observation" || res.Items[1].ID != "h1" {
		t.Fatalf("items = %+v, want r1 then h1", res.Items)
	}
}

func TestEngineInterfaceForgetNotFound(t *testing.T) {
	e := &eiEngine{caps: eiAllCaps, forget: ErrNotFound}
	b := eiBroker(t, e, nil, Config{})
	err := b.Forget(context.Background(), Caller{Operator: true}, HostBank, "m9")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Forget = %v, want ErrNotFound", err)
	}
}

func TestEngineInterfaceNoReflectIsUnsupported(t *testing.T) {
	e := &eiEngine{}
	b := eiBroker(t, e, nil, Config{DailyRetainTokens: 1})
	_, err := b.Reflect(context.Background(), Caller{Operator: true}, "why?", "")
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Reflect = %v, want ErrUnsupported", err)
	}
	if n := len(e.called("Reflect")); n != 0 {
		t.Fatalf("engine Reflect called %d times", n)
	}
	// An empty question is still invalid_params first.
	if _, err := b.Reflect(context.Background(), Caller{Operator: true}, " ", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Reflect empty = %v, want ErrInvalid", err)
	}
}

func TestEngineInterfaceNoPagesIsUnsupported(t *testing.T) {
	e := &eiEngine{}
	b := eiBroker(t, e, nil, Config{})
	_, err := b.Pages(context.Background(), Caller{Operator: true}, "", "")
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Pages = %v, want ErrUnsupported", err)
	}
	if n := len(e.called("PageTree")) + len(e.called("ReadPage")); n != 0 {
		t.Fatalf("page calls = %d, want 0", n)
	}
}

func TestEngineInterfaceNoOverviewSkipsPagesInRecall(t *testing.T) {
	e := &eiEngine{caps: Caps{Pages: true}, hits: map[string][]Hit{
		"repo:owner__app": {{ID: "r1", Text: "repo fact", Type: "world", Score: 0.5}},
	}}
	b := eiBroker(t, e, nil, Config{})
	res, err := b.Recall(context.Background(), Caller{Operator: true},
		RecallRequest{Query: "deploy", Types: []string{"page", "fact"}, Repo: "owner/app"})
	if err != nil {
		t.Fatalf("Recall with type page and no overview = %v, want no error", err)
	}
	for _, it := range res.Items {
		if it.Type == "page" {
			t.Fatalf("got a page item %+v with Overview false", it)
		}
	}
	if n := len(e.called("PageTree")) + len(e.called("ReadPage")); n != 0 {
		t.Fatalf("page calls = %d, want 0", n)
	}
	if len(res.Items) != 1 || res.Items[0].ID != "r1" {
		t.Fatalf("items = %+v", res.Items)
	}
}

func TestEngineInterfaceOverviewReadsPagesInRecall(t *testing.T) {
	e := &eiEngine{caps: eiAllCaps}
	b := eiBroker(t, e, nil, Config{})
	res, err := b.Recall(context.Background(), Caller{Operator: true},
		RecallRequest{Query: "deploy", Types: []string{"page"}, Repo: "owner/app"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Items[0].Type != "page" || res.Items[0].Text != "the overview text" {
		t.Fatalf("items = %+v, want the overview page", res.Items)
	}
}

func TestEngineInterfaceNoSpendNeverReadsTokens(t *testing.T) {
	e := &eiEngine{}
	// A cap of 1 token: with spend the fake's 999999 would hold LLM rows.
	b := eiBroker(t, e, nil, Config{DailyRetainTokens: 1})
	ctx := context.Background()
	text := strings.Repeat("the build needs go 1.26 and make ci before every commit ", 4)
	if _, err := b.Retain(ctx, Caller{Operator: true}, RetainRequest{Text: text, Type: "fact", Host: true}); err != nil {
		t.Fatal(err)
	}
	if err := b.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(e.called("Retain")); n != 1 {
		t.Fatalf("a fact retain with Spend false: %d engine retains, want 1 (spend is 0)", n)
	}
	st, err := b.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Today.Tokens != 0 {
		t.Fatalf("Today.Tokens = %d, want 0", st.Today.Tokens)
	}
	if n := len(e.called("LLMTokensSince")); n != 0 {
		t.Fatalf("LLMTokensSince called %d times with Spend false", n)
	}
	if !st.Engine.Healthy || st.Engine.Version != "fake-1" {
		t.Fatalf("engine status = %+v", st.Engine)
	}
}

func TestEngineInterfaceSpendHoldsFactRetain(t *testing.T) {
	e := &eiEngine{caps: eiAllCaps}
	b := eiBroker(t, e, nil, Config{DailyRetainTokens: 1})
	ctx := context.Background()
	// The bank must exist for the spend read to count it.
	_ = e.CreateBank(ctx, HostBank)
	text := strings.Repeat("the build needs go 1.26 and make ci before every commit ", 4)
	if _, err := b.Retain(ctx, Caller{Operator: true}, RetainRequest{Text: text, Type: "fact", Host: true}); err != nil {
		t.Fatal(err)
	}
	if err := b.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(e.called("Retain")); n != 0 {
		t.Fatalf("with Spend over the cap: %d engine retains, want 0", n)
	}
	if len(e.called("LLMTokensSince")) == 0 {
		t.Fatal("with Spend true the broker never read the spend")
	}
}
