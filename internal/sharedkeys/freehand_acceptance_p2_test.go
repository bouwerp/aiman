// Acceptance tests for the FreeHand design (piece P2). Do not edit.

package sharedkeys

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func freehandLedgerPath(home string) string {
	return filepath.Join(home, ".aiman", "shared-keys.json")
}

func freehandReadLedger(t *testing.T, home string) map[string]map[string]map[string]any {
	t.Helper()
	raw, err := os.ReadFile(freehandLedgerPath(home))
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	var led map[string]map[string]map[string]any
	if err := json.Unmarshal(raw, &led); err != nil {
		t.Fatalf("ledger is not JSON: %v", err)
	}
	return led
}

func freehandHash(key string) string {
	d := sha256.Sum256([]byte(key))
	return hex.EncodeToString(d[:])
}

func freehandPiKey(t *testing.T, home, key string) {
	t.Helper()
	p3Pi(t, home, `{"anthropic":{"type":"api_key","key":"`+key+`"}}`)
}

func TestFreehandSyncLogsInOnce(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	home := t.TempDir()
	freehandPiKey(t, home, p3Key)
	r := &fakeRunner{}
	sum, err := SyncFreehand(context.Background(), home, r)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Imported != 1 || len(r.calls) != 1 {
		t.Fatalf("summary %+v calls %+v", sum, r.calls)
	}
	c := r.calls[0]
	if !reflect.DeepEqual(c.argv, []string{"freehand", "login", "anthropic"}) {
		t.Fatalf("argv = %v, want [freehand login anthropic]", c.argv)
	}
	if strings.TrimSpace(c.stdin) != p3Key {
		t.Fatal("stdin must be the key")
	}
	noKeyIn(t, p3Key, strings.Join(c.argv, " "), fmt.Sprintf("%+v", sum))

	raw, _ := os.ReadFile(freehandLedgerPath(home))
	noKeyIn(t, p3Key, string(raw))
	led := freehandReadLedger(t, home)
	if got := led["freehand"]["anthropic"]["sha256"]; got != freehandHash(p3Key) {
		t.Fatalf("freehand ledger sha256 = %v", got)
	}

	r2 := &fakeRunner{}
	sum, err = SyncFreehand(context.Background(), home, r2)
	if err != nil {
		t.Fatal(err)
	}
	if len(r2.calls) != 0 || sum.Unchanged != 1 {
		t.Fatalf("an unchanged key must do nothing: %+v %+v", sum, r2.calls)
	}

	newKey := p3Key + "-rotated"
	freehandPiKey(t, home, newKey)
	r3 := &fakeRunner{}
	sum, err = SyncFreehand(context.Background(), home, r3)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Imported != 1 || len(r3.calls) != 1 {
		t.Fatalf("rotation: %+v %+v", sum, r3.calls)
	}
	if !reflect.DeepEqual(r3.calls[0].argv, []string{"freehand", "login", "anthropic"}) || strings.TrimSpace(r3.calls[0].stdin) != newKey {
		t.Fatalf("rotation call = %v", r3.calls[0].argv)
	}
	if got := freehandReadLedger(t, home)["freehand"]["anthropic"]["sha256"]; got != freehandHash(newKey) {
		t.Fatalf("ledger after rotation = %v", got)
	}
}

func TestFreehandSyncKeepsOpenCodeLedger(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	home := t.TempDir()
	freehandPiKey(t, home, p3Key)
	if _, err := Sync(context.Background(), home, &fakeRunner{}); err != nil {
		t.Fatal(err)
	}
	before := freehandReadLedger(t, home)["opencode"]
	if before == nil {
		t.Fatal("opencode Sync wrote no opencode entry")
	}
	if _, err := SyncFreehand(context.Background(), home, &fakeRunner{}); err != nil {
		t.Fatal(err)
	}
	led := freehandReadLedger(t, home)
	if !reflect.DeepEqual(led["opencode"], before) {
		t.Fatalf("opencode entry changed: %v -> %v", before, led["opencode"])
	}
	if led["freehand"]["anthropic"]["sha256"] != freehandHash(p3Key) {
		t.Fatalf("freehand entry missing: %v", led)
	}

	// A later opencode Sync (here a rotation, so it writes) keeps freehand.
	freehandPiKey(t, home, p3Key+"-2")
	if _, err := Sync(context.Background(), home, &fakeRunner{}); err != nil {
		t.Fatal(err)
	}
	led = freehandReadLedger(t, home)
	if led["freehand"]["anthropic"]["sha256"] != freehandHash(p3Key) {
		t.Fatalf("opencode Sync dropped the freehand entry: %v", led)
	}
}

func TestFreehandSyncSkipsWhenEnvKeySet(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "x")
	home := t.TempDir()
	freehandPiKey(t, home, p3Key)
	r := &fakeRunner{}
	sum, err := SyncFreehand(context.Background(), home, r)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 0 || sum.Skipped != 1 {
		t.Fatalf("ANTHROPIC_API_KEY set must skip: %+v %+v", sum, r.calls)
	}
	if _, err := os.Stat(freehandLedgerPath(home)); err == nil {
		t.Fatal("a skipped sync must not write the ledger")
	}
}

func TestFreehandSyncNothingToDo(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	r := &fakeRunner{}
	sum, err := SyncFreehand(context.Background(), t.TempDir(), r)
	if err != nil {
		t.Fatalf("no Pi auth file is not an error: %v", err)
	}
	if len(r.calls) != 0 || sum != (Summary{}) {
		t.Fatalf("no Pi auth: %+v %+v", sum, r.calls)
	}

	home := t.TempDir()
	p3Pi(t, home, `{"anthropic":{"type":"oauth","access":"a","refresh":"b"}}`)
	r = &fakeRunner{}
	sum, err = SyncFreehand(context.Background(), home, r)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 0 || sum.Skipped != 1 {
		t.Fatalf("oauth must be skipped: %+v %+v", sum, r.calls)
	}
}

// freehandFailRunner fails and echoes stdin, as a CLI error might.
type freehandFailRunner struct{}

const freehandRunnerOutput = "login failed: unexpected answer from provider"

func (freehandFailRunner) Run(_ context.Context, stdin string, argv ...string) (string, error) {
	return freehandRunnerOutput + " " + stdin, fmt.Errorf("exit 1: %s", stdin)
}

func TestFreehandSyncErrorNeverHoldsKey(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	home := t.TempDir()
	freehandPiKey(t, home, p3Key)
	_, err := SyncFreehand(context.Background(), home, freehandFailRunner{})
	if err == nil {
		t.Fatal("a failed login must be an error")
	}
	noKeyIn(t, p3Key, err.Error())
	if strings.Contains(err.Error(), freehandRunnerOutput) {
		t.Fatalf("error holds the runner output: %v", err)
	}
	if _, statErr := os.Stat(freehandLedgerPath(home)); statErr == nil {
		t.Fatal("a failed login must not write the ledger")
	}
}
