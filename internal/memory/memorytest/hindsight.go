// Package memorytest is a fake Hindsight 1.3.2 HTTP API for the shared-memory
// acceptance tests (piece M2). Do not edit.
//
// It serves only the paths docs/specs/shared-memory.md section 4.8 names, with
// the request fields of Hindsight's OpenAPI document (hindsight-docs
// static/openapi.json, version 1.3.2). A request it does not expect, a field
// outside the schema, a missing bearer key or a bank id holding a '/' is a
// protocol violation: the fake answers 4xx and records it, and Check fails
// the test.
package memorytest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Prefix is the tenant prefix of every bank path.
const Prefix = "/v1/default/banks"

// Retained is one item of one POST .../memories call.
type Retained struct {
	Bank              string
	Content           string
	DocumentID        string
	UpdateMode        string
	Strategy          string
	Tags              []string
	Entities          []string
	ObservationScopes any
	OperationID       string
	Async             bool
}

// RecallCall is one POST .../memories/recall body.
type RecallCall struct {
	Bank      string
	Query     string
	Types     []string
	Tags      []string
	TagsMatch string
	MaxTokens int
}

// Result is one recall result the fake answers with.
type Result struct {
	ID    string
	Text  string
	Type  string // world, experience or observation
	Tags  []string
	Score float64
	At    time.Time
}

// Page is one page in a bank's page tree.
type Page struct {
	ID, Name, Body string
	At             time.Time
}

// Bucket is one hour of LLM spend in llm-requests/stats.
type Bucket struct {
	Time   time.Time
	Tokens int
}

// Hindsight is the fake engine. Lock-free fields are set before use; the
// rest go through the methods.
type Hindsight struct {
	Key string

	t   testing.TB
	srv *httptest.Server

	mu          sync.Mutex
	healthy     bool
	version     string
	retainCode  int                       // HTTP status for POST memories; 0 is 200
	opStatus    string                    // status answered for every operation; "" is completed
	banks       map[string]map[string]any // PUT bodies by bank
	configs     map[string][]map[string]any
	pagesMade   map[string][]map[string]any
	retains     []Retained
	recalls     []RecallCall
	reflects    []map[string]any
	results     map[string][]Result
	pages       map[string][]Page
	memories    map[string]map[string]bool
	invalidated []string
	llm         map[string][]Bucket
	reflectText string
	reflectIDs  []string
	violations  []string
	requests    []string
}

// New starts a healthy fake with a random-looking key.
func New(t testing.TB) *Hindsight {
	t.Helper()
	h := &Hindsight{
		Key:       "test-key-" + fmt.Sprint(time.Now().UnixNano()),
		t:         t,
		healthy:   true,
		version:   "1.3.2",
		banks:     map[string]map[string]any{},
		configs:   map[string][]map[string]any{},
		pagesMade: map[string][]map[string]any{},
		results:   map[string][]Result{},
		pages:     map[string][]Page{},
		memories:  map[string]map[string]bool{},
		llm:       map[string][]Bucket{},
	}
	h.srv = httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.srv.Close)
	return h
}

// URL is the base URL, http://127.0.0.1:<port>.
func (h *Hindsight) URL() string { return h.srv.URL }

// Check fails the test for every protocol violation seen so far.
func (h *Hindsight) Check(t testing.TB) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, v := range h.violations {
		t.Errorf("hindsight protocol: %s", v)
	}
}

func (h *Hindsight) SetHealthy(ok bool)       { h.mu.Lock(); h.healthy = ok; h.mu.Unlock() }
func (h *Hindsight) SetRetainStatus(code int) { h.mu.Lock(); h.retainCode = code; h.mu.Unlock() }

// SetOperationStatus sets the status every GET operations/{id} answers:
// pending, processing, completed or failed.
func (h *Hindsight) SetOperationStatus(s string) { h.mu.Lock(); h.opStatus = s; h.mu.Unlock() }

// SetRecall sets what a recall of bank answers.
func (h *Hindsight) SetRecall(bank string, rs ...Result) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.results[bank] = rs
	if h.memories[bank] == nil {
		h.memories[bank] = map[string]bool{}
	}
	for _, r := range rs {
		h.memories[bank][r.ID] = true
	}
}

// SetPages sets a bank's page tree.
func (h *Hindsight) SetPages(bank string, ps ...Page) {
	h.mu.Lock()
	h.pages[bank] = ps
	h.mu.Unlock()
}

// SetLLM sets a bank's llm-requests/stats buckets.
func (h *Hindsight) SetLLM(bank string, bs ...Bucket) {
	h.mu.Lock()
	h.llm[bank] = bs
	h.mu.Unlock()
}

// SetReflect sets the reflect answer and the cited memory ids.
func (h *Hindsight) SetReflect(text string, ids ...string) {
	h.mu.Lock()
	h.reflectText, h.reflectIDs = text, ids
	h.mu.Unlock()
}

// AddBank marks bank as existing, as if a PUT had made it.
func (h *Hindsight) AddBank(bank string) {
	h.mu.Lock()
	h.banks[bank] = map[string]any{}
	h.mu.Unlock()
}

func (h *Hindsight) Retains() []Retained {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.retains)
}

func (h *Hindsight) Recalls() []RecallCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.recalls)
}

func (h *Hindsight) Reflects() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.reflects)
}

// BankPuts is how many times each bank was created (PUT).
func (h *Hindsight) BankPuts() map[string]map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[string]map[string]any{}
	for k, v := range h.banks {
		if len(v) > 0 {
			out[k] = v
		}
	}
	return out
}

// Configs are the PATCH .../config "updates" bodies per bank.
func (h *Hindsight) Configs(bank string) []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.configs[bank])
}

// PagesMade are the POST .../pages bodies per bank.
func (h *Hindsight) PagesMade(bank string) []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.pagesMade[bank])
}

func (h *Hindsight) Invalidated() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.invalidated)
}

// Requests are "METHOD /path" lines in order, with the raw escaped path.
func (h *Hindsight) Requests() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.requests)
}

// Count is how many requests matched method and a suffix of the unescaped
// path.
func (h *Hindsight) Count(method, suffix string) int {
	n := 0
	for _, r := range h.Requests() {
		m, p, _ := strings.Cut(r, " ")
		if u, err := url.PathUnescape(p); err == nil {
			p = u
		}
		if m == method && strings.HasSuffix(p, suffix) {
			n++
		}
	}
	return n
}

func (h *Hindsight) bad(w http.ResponseWriter, code int, format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	h.violations = append(h.violations, msg)
	http.Error(w, msg, code)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// decode reads a JSON object and reports keys outside allowed.
func (h *Hindsight) decode(w http.ResponseWriter, r *http.Request, what string, allowed ...string) (map[string]any, bool) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		h.bad(w, 422, "%s: body is not a JSON object: %v", what, err)
		return nil, false
	}
	for k := range body {
		if !slices.Contains(allowed, k) {
			h.bad(w, 422, "%s: unknown field %q", what, k)
			return nil, false
		}
	}
	return body, true
}

func strs(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, e := range list {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func (h *Hindsight) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw := r.URL.EscapedPath()
	h.requests = append(h.requests, r.Method+" "+raw)

	if r.Header.Get("Authorization") != "Bearer "+h.Key {
		h.bad(w, 401, "%s %s: missing or wrong bearer key", r.Method, raw)
		return
	}
	if raw == "/health" && r.Method == http.MethodGet {
		if !h.healthy {
			http.Error(w, `{"status":"unhealthy"}`, 503)
			return
		}
		writeJSON(w, map[string]any{"status": "healthy"})
		return
	}
	if !h.healthy {
		http.Error(w, "engine down", 503)
		return
	}
	if raw == "/version" && r.Method == http.MethodGet {
		writeJSON(w, map[string]any{"api_version": h.version, "features": map[string]any{"llm_trace": true}})
		return
	}
	if raw == Prefix && r.Method == http.MethodGet {
		var list []map[string]any
		for b := range h.banks {
			list = append(list, map[string]any{"bank_id": b, "disposition": map[string]any{"skepticism": 3, "literalism": 3, "empathy": 3}})
		}
		writeJSON(w, map[string]any{"banks": list, "total": len(list), "limit": 100, "offset": 0})
		return
	}
	rest, ok := strings.CutPrefix(raw, Prefix+"/")
	if !ok {
		h.bad(w, 404, "unexpected path %s %s", r.Method, raw)
		return
	}
	segs := strings.Split(rest, "/")
	bank, err := url.PathUnescape(segs[0])
	if err != nil || bank == "" || strings.Contains(bank, "/") || len(bank) > 192 {
		h.bad(w, 422, "bad bank id %q", segs[0])
		return
	}
	tail := strings.Join(segs[1:], "/")
	switch {
	case r.Method == http.MethodPut && tail == "":
		body, ok := h.decode(w, r, "PUT bank", "name", "reflect_mission", "retain_mission",
			"retain_extraction_mode", "retain_custom_instructions", "retain_chunk_size",
			"enable_observations", "observations_mission")
		if !ok {
			return
		}
		if len(body) == 0 {
			body = map[string]any{"_": true}
		}
		h.banks[bank] = body
		writeJSON(w, map[string]any{"bank_id": bank, "name": bank, "mission": "",
			"disposition": map[string]any{"skepticism": 3, "literalism": 3, "empathy": 3}})
	case r.Method == http.MethodPatch && tail == "config":
		body, ok := h.decode(w, r, "PATCH config", "updates")
		if !ok {
			return
		}
		up, _ := body["updates"].(map[string]any)
		if up == nil {
			h.bad(w, 422, "PATCH config: updates is required")
			return
		}
		h.configs[bank] = append(h.configs[bank], up)
		writeJSON(w, map[string]any{"bank_id": bank, "config": up, "overrides": up})
	case r.Method == http.MethodPost && tail == "pages":
		body, ok := h.decode(w, r, "POST pages", "name", "source_query", "parent_id", "tags", "max_tokens", "trigger")
		if !ok {
			return
		}
		if body["name"] == nil || body["source_query"] == nil {
			h.bad(w, 422, "POST pages: name and source_query are required")
			return
		}
		h.pagesMade[bank] = append(h.pagesMade[bank], body)
		writeJSON(w, map[string]any{})
	case r.Method == http.MethodPost && tail == "memories":
		h.retain(w, r, bank)
	case r.Method == http.MethodPost && tail == "memories/recall":
		h.recall(w, r, bank)
	case r.Method == http.MethodPost && tail == "reflect":
		body, ok := h.decode(w, r, "reflect", "query", "budget", "max_tokens", "include", "tags",
			"tags_match", "tag_groups", "fact_types", "response_schema")
		if !ok {
			return
		}
		if s, _ := body["query"].(string); s == "" {
			h.bad(w, 422, "reflect: query is required")
			return
		}
		body["_bank"] = bank
		h.reflects = append(h.reflects, body)
		var mems []map[string]any
		for _, id := range h.reflectIDs {
			mems = append(mems, map[string]any{"id": id, "text": "fact " + id})
		}
		writeJSON(w, map[string]any{"text": h.reflectText,
			"based_on": map[string]any{"memories": mems, "mental_models": []any{}, "directives": []any{}}})
	case r.Method == http.MethodGet && strings.HasPrefix(tail, "operations/"):
		st := h.opStatus
		if st == "" {
			st = "completed"
		}
		writeJSON(w, map[string]any{"operation_id": strings.TrimPrefix(tail, "operations/"), "status": st})
	case r.Method == http.MethodGet && tail == "llm-requests/stats":
		if r.URL.Query().Get("call_type") != "llm" {
			h.bad(w, 422, "llm-requests/stats: call_type must be llm")
			return
		}
		// The shape of Hindsight 1.3.2's period=1d answer: times truncated
		// to the hour in Python isoformat, thoughts apart from total.
		bs := []map[string]any{}
		for _, b := range h.llm[bank] {
			bs = append(bs, map[string]any{"time": b.Time.UTC().Truncate(time.Hour).Format("2006-01-02T15:04:05+00:00"),
				"statuses": map[string]any{"success": 1}, "total": 1, "duration_ms": 0, "series": nil,
				"tokens": map[string]any{"input": b.Tokens, "output": 0, "cached": 0, "thoughts": 0, "total": b.Tokens}})
		}
		writeJSON(w, map[string]any{"bank_id": bank, "period": "1d", "trunc": "hour",
			"start":   time.Now().UTC().Truncate(time.Hour).Add(-23 * time.Hour).Format("2006-01-02T15:04:05+00:00"),
			"buckets": bs, "retention_days": 1})
	case r.Method == http.MethodGet && tail == "stats":
		writeJSON(w, map[string]any{"bank_id": bank, "total_nodes": len(h.memories[bank]), "total_links": 0,
			"total_documents": 1, "nodes_by_fact_type": map[string]any{}, "links_by_link_type": map[string]any{},
			"links_by_fact_type": map[string]any{}, "links_breakdown": map[string]any{}, "pending_operations": 0,
			"failed_operations": 0})
	case r.Method == http.MethodPatch && strings.HasPrefix(tail, "memories/"):
		id, _ := url.PathUnescape(strings.TrimPrefix(tail, "memories/"))
		body, ok := h.decode(w, r, "PATCH memory", "text", "context", "state", "reason", "fact_type", "entities")
		if !ok {
			return
		}
		if !h.memories[bank][id] {
			http.Error(w, `{"detail":"Memory not found"}`, 404)
			return
		}
		if body["state"] != "invalidated" {
			h.bad(w, 422, "forget must set state invalidated, got %v", body["state"])
			return
		}
		h.invalidated = append(h.invalidated, bank+"|"+id)
		writeJSON(w, map[string]any{"id": id, "state": map[string]any{}})
	case r.Method == http.MethodGet && tail == "pages/tree":
		var roots []map[string]any
		for _, p := range h.pages[bank] {
			roots = append(roots, map[string]any{"id": p.ID, "kind": "page", "name": p.Name, "managed": true,
				"tags": []any{}, "timestamp": p.At.UTC().Format(time.RFC3339), "children": []any{}})
		}
		writeJSON(w, map[string]any{"roots": roots})
	case r.Method == http.MethodGet && strings.HasPrefix(tail, "pages/"):
		id, _ := url.PathUnescape(strings.TrimPrefix(tail, "pages/"))
		for _, p := range h.pages[bank] {
			if p.ID == id {
				writeJSON(w, map[string]any{"id": p.ID, "name": p.Name, "type": "page", "body": p.Body,
					"markdown": "---\nname: " + p.Name + "\n---\n" + p.Body, "tags": []any{},
					"timestamp": p.At.UTC().Format(time.RFC3339)})
				return
			}
		}
		http.Error(w, `{"detail":"not found"}`, 404)
	default:
		h.bad(w, 404, "unexpected path %s %s", r.Method, raw)
	}
}

var itemFields = []string{"content", "timestamp", "context", "metadata", "document_id", "entities",
	"resolve_entities", "tags", "observation_scopes", "strategy", "update_mode"}

func (h *Hindsight) retain(w http.ResponseWriter, r *http.Request, bank string) {
	if _, ok := h.banks[bank]; !ok {
		h.bad(w, 404, "retain into bank %q before it was created", bank)
		return
	}
	body, ok := h.decode(w, r, "retain", "items", "async", "operation_id")
	if !ok {
		return
	}
	items, _ := body["items"].([]any)
	if len(items) == 0 {
		h.bad(w, 422, "retain: items is required")
		return
	}
	async, _ := body["async"].(bool)
	op, _ := body["operation_id"].(string)
	if !async || op == "" {
		h.bad(w, 422, "retain: the broker sends async true with its own operation_id")
		return
	}
	for _, it := range items {
		m, _ := it.(map[string]any)
		for k := range m {
			if !slices.Contains(itemFields, k) {
				h.bad(w, 422, "retain item: unknown field %q", k)
				return
			}
		}
		content, _ := m["content"].(string)
		mode, _ := m["update_mode"].(string)
		doc, _ := m["document_id"].(string)
		if content == "" {
			h.bad(w, 422, "retain item: content is required")
			return
		}
		if mode != "" && mode != "append" && mode != "replace" {
			h.bad(w, 422, "retain item: update_mode %q", mode)
			return
		}
		if mode == "append" && doc == "" {
			h.bad(w, 422, "retain item: append needs document_id")
			return
		}
		var ents []string
		if list, ok := m["entities"].([]any); ok {
			for _, e := range list {
				em, _ := e.(map[string]any)
				txt, _ := em["text"].(string)
				if txt == "" {
					h.bad(w, 422, "retain item: entity without text")
					return
				}
				ents = append(ents, txt)
			}
		}
		strategy, _ := m["strategy"].(string)
		h.retains = append(h.retains, Retained{Bank: bank, Content: content, DocumentID: doc, UpdateMode: mode,
			Strategy: strategy, Tags: strs(m["tags"]), Entities: ents, ObservationScopes: m["observation_scopes"],
			OperationID: op, Async: async})
	}
	if h.retainCode != 0 && h.retainCode != 200 {
		http.Error(w, "retain failed", h.retainCode)
		return
	}
	writeJSON(w, map[string]any{"success": true, "bank_id": bank, "items_count": len(items), "async": true, "operation_id": op})
}

func (h *Hindsight) recall(w http.ResponseWriter, r *http.Request, bank string) {
	body, ok := h.decode(w, r, "recall", "query", "types", "prefer_observations", "rerank", "budget",
		"max_tokens", "trace", "query_timestamp", "include", "tags", "tags_match", "tag_groups", "min_scores")
	if !ok {
		return
	}
	q, _ := body["query"].(string)
	if q == "" {
		h.bad(w, 422, "recall: query is required")
		return
	}
	types := strs(body["types"])
	for _, ty := range types {
		if !slices.Contains([]string{"world", "experience", "observation"}, ty) {
			h.bad(w, 422, "recall: type %q", ty)
			return
		}
	}
	match, _ := body["tags_match"].(string)
	if match != "" && !slices.Contains([]string{"any", "all", "any_strict", "all_strict", "exact"}, match) {
		h.bad(w, 422, "recall: tags_match %q", match)
		return
	}
	if b, ok := body["budget"].(string); ok && !slices.Contains([]string{"low", "mid", "high"}, b) {
		h.bad(w, 422, "recall: budget %q", b)
		return
	}
	mt, _ := body["max_tokens"].(float64)
	h.recalls = append(h.recalls, RecallCall{Bank: bank, Query: q, Types: types, Tags: strs(body["tags"]),
		TagsMatch: match, MaxTokens: int(mt)})
	var out []map[string]any
	for _, res := range h.results[bank] {
		ty := res.Type
		if ty == "" {
			ty = "world"
		}
		if len(types) > 0 && !slices.Contains(types, ty) {
			continue
		}
		tags := res.Tags
		if tags == nil {
			tags = []string{}
		}
		out = append(out, map[string]any{"id": res.ID, "text": res.Text, "type": ty, "tags": tags,
			"mentioned_at": res.At.UTC().Format(time.RFC3339), "scores": map[string]any{"final": res.Score}})
	}
	if out == nil {
		out = []map[string]any{}
	}
	writeJSON(w, map[string]any{"results": out})
}
