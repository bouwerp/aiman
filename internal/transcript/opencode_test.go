package transcript

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// ocFixtureSession is the session in testdata/opencode/opencode.db, recorded
// from OpenCode 2.4.3 running one shell call against a scripted
// OpenAI-compatible server.
const ocFixtureSession = "ses_dcead7b9effedvFx4dVF5m2jTn"

// copyFixture copies the fixture database into a temp dir and switches it to
// WAL, as OpenCode runs it. It returns the path and a writer connection.
func ocCopyFixture(t *testing.T) (string, *sql.DB) {
	t.Helper()
	dir := t.TempDir()
	dst := filepath.Join(dir, "opencode.db")
	src, err := os.Open("testdata/opencode/opencode.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, src); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	return dst, ocWriter(t, dst)
}

func ocWriter(t *testing.T, path string) *sql.DB {
	t.Helper()
	w, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	w.SetMaxOpenConns(1)
	if _, err := w.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w
}

func ocExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func newOC(t *testing.T, path, session string) *OpenCode {
	t.Helper()
	r, err := NewOpenCode(path, session, IndexOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

var ocClock = int64(1796123830000)

// addMessage inserts a session_message row with the next seq.
func ocAddMessage(t *testing.T, w *sql.DB, session, id, typ, data string) {
	t.Helper()
	ocClock += 10
	ocExec(t, w, `INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data)
		VALUES (?, ?, ?, (SELECT coalesce(max(seq),0)+1 FROM session_message WHERE session_id = ?), ?, ?, ?)`,
		id, session, typ, session, ocClock, ocClock, data)
}

func ocAddPart(t *testing.T, w *sql.DB, session, msg string, ordinal int, typ, data string) {
	t.Helper()
	ocClock += 10
	ocExec(t, w, `INSERT INTO session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data)
		VALUES (?, ?, ?, ?, NULL, ?, ?, ?)`, msg, session, ordinal, typ, ocClock, ocClock, data)
}

func ocAddSession(t *testing.T, w *sql.DB, id string) {
	t.Helper()
	ocExec(t, w, `INSERT INTO session_v2 (id, project_id, slug, directory, version, time_created, time_updated)
		SELECT ?, project_id, slug, directory, version, time_created, time_updated FROM session_v2 WHERE id = ?`, id, ocFixtureSession)
}

func ocKinds(items []Item) string {
	var out []string
	for _, it := range items {
		out = append(out, string(it.Kind))
	}
	return strings.Join(out, ",")
}

func TestOpenCodeFixtureItems(t *testing.T) {
	path, _ := ocCopyFixture(t)
	r := newOC(t, path, ocFixtureSession)
	p, err := r.Page(nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ocKinds(p.Items), "user,thinking,assistant,tool_call,thinking,assistant"; got != want {
		t.Fatalf("kinds = %s, want %s", got, want)
	}
	if p.Source != SourceTranscript || p.Capabilities.Agent != "opencode" || p.Before != nil || p.Reset {
		t.Fatalf("header = %+v", p)
	}
	it := p.Items
	if it[0].Text != "Run echo fixture-ok in the shell, then tell me what it printed." {
		t.Errorf("user text = %q", it[0].Text)
	}
	if !it[1].Hidden || it[1].Text != "I should run the shell command first.\n" {
		t.Errorf("thinking = %+v", it[1])
	}
	if it[2].Text != "Running it now." {
		t.Errorf("assistant = %q", it[2].Text)
	}
	tc := it[3].ToolCall
	if tc == nil || tc.Name != "shell" || tc.ToolID != "call_fixture_1" || tc.Status != ToolOK ||
		!strings.Contains(tc.Input, `"command":"echo fixture-ok"`) || tc.Result != "fixture-ok\n" || tc.Summary != "echo fixture-ok" {
		t.Errorf("tool call = %+v", tc)
	}
	if tc != nil && tc.DurationMS <= 0 {
		t.Errorf("duration = %d", tc.DurationMS)
	}
	if it[5].Text != "The command printed fixture-ok." {
		t.Errorf("final text = %q", it[5].Text)
	}
	for i := 1; i < len(it); i++ {
		if it[i].At.Before(it[i-1].At.Add(-time.Second)) {
			t.Errorf("item %d at %v before %v", i, it[i].At, it[i-1].At)
		}
	}
	if got, ok := r.Item(it[3].ID); !ok || got.ToolCall.Name != "shell" {
		t.Errorf("Item(%s) = %+v %v", it[3].ID, got, ok)
	}
}

func TestOpenCodeInlineAndMixed(t *testing.T) {
	path, w := ocCopyFixture(t)
	ocAddMessage(t, w, ocFixtureSession, "msg_zz_inline", "assistant",
		`{"time":{"created":1796123830000},"content":[{"type":"reasoning","text":"inline think"},{"type":"text","text":"inline text"},`+
			`{"type":"tool","id":"call_inline","name":"read","state":{"status":"error","input":{"filePath":"/x"},"error":{"type":"tool.execution","message":"File not found: /x"}},"time":{"created":1796123830000,"completed":1796123830005}}]}`)
	ocAddMessage(t, w, ocFixtureSession, "msg_zz_mixed", "assistant",
		`{"time":{"created":1796123831000},"content":[{"type":"text","text":"mixed inline"}]}`)
	ocAddPart(t, w, ocFixtureSession, "msg_zz_mixed", 0, "text", `{"type":"text","text":"mixed part"}`)

	r := newOC(t, path, ocFixtureSession)
	p, err := r.Page(nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := p.Items[6:]
	if k := ocKinds(got); k != "thinking,assistant,tool_call,assistant,assistant" {
		t.Fatalf("kinds = %s", k)
	}
	if got[0].Text != "inline think" || got[1].Text != "inline text" {
		t.Errorf("inline = %q %q", got[0].Text, got[1].Text)
	}
	if tc := got[2].ToolCall; tc.Status != ToolError || tc.Result != "File not found: /x" || tc.Name != "read" {
		t.Errorf("inline tool = %+v", tc)
	}
	if got[3].Text != "mixed part" || got[4].Text != "mixed inline" {
		t.Errorf("mixed order = %q, %q (parts first, then inline content)", got[3].Text, got[4].Text)
	}
}

func TestOpenCodeInPlaceUpdate(t *testing.T) {
	path, w := ocCopyFixture(t)
	ocAddMessage(t, w, ocFixtureSession, "msg_zz_live", "assistant", `{"time":{"created":1796123830000},"content":[]}`)
	ocAddPart(t, w, ocFixtureSession, "msg_zz_live", 0, "tool",
		`{"type":"tool","id":"call_live","name":"shell","state":{"status":"pending","input":{"command":"sleep 1"}},"time":{"created":1796123830000}}`)

	r := newOC(t, path, ocFixtureSession)
	p, err := r.Page(nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	last := p.Items[len(p.Items)-1]
	if last.ToolCall == nil || last.ToolCall.Status != ToolRunning {
		t.Fatalf("pending tool = %+v", last)
	}
	cur := p.After

	if a, err := r.After(cur, 0); err != nil || len(a.Items)+len(a.Changed) != 0 {
		t.Fatalf("idle After = %+v, %v", a, err)
	}

	ocClock += 10
	ocExec(t, w, `UPDATE session_part SET time_updated = ?, data = ? WHERE message_id = 'msg_zz_live' AND ordinal = 0`, ocClock,
		`{"type":"tool","id":"call_live","name":"shell","state":{"status":"completed","input":{"command":"sleep 1"},"content":[{"type":"text","text":"slept"}]},"time":{"created":1796123830000,"completed":1796123831000}}`)

	// The event poll asks Stamp first; that must not hide the change from After.
	if _, err := r.Stamp(); err != nil {
		t.Fatal(err)
	}
	a, err := r.After(cur, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Items) != 0 || len(a.Changed) != 1 || a.Reset {
		t.Fatalf("After = items %d changed %d reset %v", len(a.Items), len(a.Changed), a.Reset)
	}
	ch := a.Changed[0]
	if ch.ID != last.ID || ch.ToolCall.Status != ToolOK || ch.ToolCall.Result != "slept" || ch.Rev <= last.Rev {
		t.Fatalf("changed = %+v (rev %d, was %d)", ch, ch.Rev, last.Rev)
	}
	if a.After.Position <= cur.Position {
		t.Fatalf("cursor did not move: %d -> %d", cur.Position, a.After.Position)
	}

	// A commit that leaves this session's rows as they were rereads the recent
	// rows and must report nothing.
	ocAddSession(t, w, "ses_unrelated")
	if again, err := r.After(a.After, 0); err != nil || len(again.Items)+len(again.Changed)+len(again.Removed) != 0 {
		t.Fatalf("After an unrelated commit = %+v, %v", again, err)
	}
}

func TestOpenCodeForeignCursorResets(t *testing.T) {
	path, w := ocCopyFixture(t)
	ocAddSession(t, w, "ses_other")
	ocAddMessage(t, w, "ses_other", "msg_other_1", "user", `{"time":{"created":1796123830000},"text":"other"}`)

	a := newOC(t, path, ocFixtureSession)
	pa, err := a.Page(nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	b := newOC(t, path, "ses_other")
	pb, err := b.After(pa.After, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !pb.Reset || len(pb.Items) != 1 || pb.Items[0].Text != "other" {
		t.Fatalf("other session: reset %v items %+v", pb.Reset, pb.Items)
	}

	path2, _ := ocCopyFixture(t)
	c := newOC(t, path2, ocFixtureSession)
	pc, err := c.After(pa.After, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !pc.Reset || len(pc.Items) != 6 {
		t.Fatalf("other database: reset %v items %d", pc.Reset, len(pc.Items))
	}
	if pp, err := c.Page(&pa.After, 0); err != nil || !pp.Reset {
		t.Fatalf("Page with foreign cursor: reset %v err %v", pp.Reset, err)
	}
}

func TestOpenCodeWriterCheckpointReopen(t *testing.T) {
	path, w := ocCopyFixture(t)
	r := newOC(t, path, ocFixtureSession)
	p, err := r.Page(nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 20; i++ {
			ocClock += 10
			_, err := w.Exec(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data)
				VALUES (?, ?, 'user', ?, ?, ?, ?)`, fmt.Sprintf("msg_zz_w%02d", i), ocFixtureSession, 100+i, ocClock, ocClock,
				fmt.Sprintf(`{"time":{"created":%d},"text":"w%02d"}`, ocClock, i))
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for i := 0; i < 20; i++ {
		if _, err := r.After(p.After, 0); err != nil {
			t.Fatalf("After during writes: %v", err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	ocExec(t, w, `PRAGMA wal_checkpoint(TRUNCATE)`)
	a, err := r.After(p.After, 0)
	if err != nil || len(a.Items) != 20 {
		t.Fatalf("after checkpoint: %d items, %v", len(a.Items), err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	ocAddMessage(t, w, ocFixtureSession, "msg_zz_after", "user", `{"time":{"created":1796123839000},"text":"after reopen"}`)
	a, err = r.After(a.After, 0)
	if err != nil || len(a.Items) != 1 || a.Items[0].Text != "after reopen" {
		t.Fatalf("after reopen: %+v, %v", a.Items, err)
	}
	fresh := newOC(t, path, ocFixtureSession)
	if fp, err := fresh.Page(nil, 0); err != nil || len(fp.Items) != 27 {
		t.Fatalf("fresh reader: %d items, %v", len(fp.Items), err)
	}
}

func TestOpenCodeChangeStamp(t *testing.T) {
	path, w := ocCopyFixture(t)
	ocAddSession(t, w, "ses_other")
	ocExec(t, w, `PRAGMA wal_checkpoint(TRUNCATE)`)
	_ = w.Close()
	if _, err := os.Stat(path + "-wal"); err == nil {
		if fi, _ := os.Stat(path + "-wal"); fi.Size() != 0 {
			t.Fatalf("wal not empty after checkpoint")
		}
	}

	a := newOC(t, path, ocFixtureSession)
	b := newOC(t, path, "ses_other")
	stamp := func(r *OpenCode) int64 {
		t.Helper()
		s, err := r.Stamp()
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	a0, b0 := stamp(a), stamp(b)
	if stamp(a) != a0 {
		t.Fatal("stamp moved with no write")
	}

	w = ocWriter(t, path)
	ocAddMessage(t, w, ocFixtureSession, "msg_zz_s1", "user", `{"text":"first write"}`)
	a1, b1 := stamp(a), stamp(b)
	if a1 == a0 {
		t.Fatal("first write (creating the WAL) not seen")
	}
	if b1 != b0 {
		t.Fatal("other session's reader saw a write to this session")
	}

	ocExec(t, w, `PRAGMA wal_checkpoint(TRUNCATE)`)
	if stamp(a) != a1 {
		t.Fatal("a checkpoint alone moved the stamp")
	}
	ocAddMessage(t, w, "ses_other", "msg_zz_s2", "user", `{"text":"other write"}`)
	if stamp(a) != a1 {
		t.Fatal("write to the other session moved this stamp")
	}
	b2 := stamp(b)
	if b2 == b1 {
		t.Fatal("write after checkpoint (recreated WAL) not seen")
	}
	ocClock += 10
	ocExec(t, w, `UPDATE session_message SET time_updated = ?, data = '{"text":"edited"}' WHERE id = 'msg_zz_s1'`, ocClock)
	if stamp(a) == a1 {
		t.Fatal("in-place update not seen")
	}
}

func TestOpenCodeDBPath(t *testing.T) {
	home := "/home/u"
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	cases := []struct {
		name string
		env  map[string]string
		want string
		err  bool
	}{
		{"default", nil, "/home/u/.local/share/opencode/opencode.db", false},
		{"xdg", map[string]string{"XDG_DATA_HOME": "/data"}, "/data/opencode/opencode.db", false},
		{"absolute", map[string]string{"OPENCODE_DB": "/srv/oc.db"}, "/srv/oc.db", false},
		{"relative", map[string]string{"OPENCODE_DB": "alt/oc.db", "XDG_DATA_HOME": "/data"}, "/data/opencode/alt/oc.db", false},
		{"memory", map[string]string{"OPENCODE_DB": ":memory:"}, "", true},
	}
	for _, c := range cases {
		got, err := OpenCodeDBPath(home, env(c.env))
		if c.err {
			if !errors.Is(err, ErrNoTranscript) {
				t.Errorf("%s: err = %v, want ErrNoTranscript", c.name, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

func TestOpenCodeMissing(t *testing.T) {
	if _, err := NewOpenCode(filepath.Join(t.TempDir(), "none.db"), ocFixtureSession, IndexOptions{}); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("missing database: %v", err)
	}
	path, _ := ocCopyFixture(t)
	if _, err := NewOpenCode(path, "ses_unknown", IndexOptions{}); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("unknown session: %v", err)
	}
}
