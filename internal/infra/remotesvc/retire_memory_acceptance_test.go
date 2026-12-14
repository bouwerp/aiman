// Acceptance tests for memory-notes piece P5. Do not edit.
//
// Contract: docs/specs/memory-notes.md section 19.
//
// Run: go test ./internal/infra/remotesvc -run 'TestRetireMemoryEngine|TestRetireMemoryNothingToDo|TestRetireMemoryKeepsVolumes'

package remotesvc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type mnRetire struct {
	calls  []string
	answer map[string]string
	fail   map[string]error
	logs   []string
}

func (f *mnRetire) run(_ context.Context, name string, args ...string) (string, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, line)
	if err := f.fail[line]; err != nil {
		return "", err
	}
	return f.answer[line], nil
}

func (f *mnRetire) log(format string, args ...any) {
	f.logs = append(f.logs, fmt.Sprintf(format, args...))
}

const (
	mnComposeLs = "docker compose ls -a --filter name=aiman-memory --format json"
	mnImages    = "docker compose -p aiman-memory images -q"
	mnDown      = "docker compose -p aiman-memory down"
	mnVolumes   = "docker volume ls -q --filter label=com.docker.compose.project=aiman-memory"
	mnStop      = "systemctl --user stop aiman-memory.service"
	mnDisable   = "systemctl --user disable aiman-memory.service"
	mnReload    = "systemctl --user daemon-reload"
)

func mnUnitFile(t *testing.T, home string) string {
	t.Helper()
	p := filepath.Join(home, ".config", "systemd", "user", "aiman-memory.service")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("[Unit]\nDescription=aiman memory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func mnNoDelete(t *testing.T, calls []string) {
	t.Helper()
	for _, c := range calls {
		f := strings.Fields(c)
		for i, w := range f {
			if w == "--volumes" || w == "-v" || (w == "rm" && i > 0 && (f[i-1] == "volume" || f[i-1] == "image")) || w == "rmi" || w == "prune" {
				t.Errorf("command deletes data: %q", c)
			}
		}
	}
}

func TestRetireMemoryEngine(t *testing.T) {
	home := t.TempDir()
	unit := mnUnitFile(t, home)
	f := &mnRetire{answer: map[string]string{
		mnComposeLs: `[{"Name":"aiman-memory-eval","Status":"exited(0)"},{"Name":"aiman-memory","Status":"running(3)","ConfigFiles":"/x/compose.yaml"}]`,
		mnImages:    "sha256:aaa\nsha256:bbb\nsha256:aaa\n",
		mnVolumes:   "aiman-memory_db\naiman-memory_data\n",
	}}
	res, err := RetireMemoryEngine(context.Background(), RetireOptions{Home: home, Run: f.run, Log: f.log})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{mnComposeLs, mnStop, mnDisable, mnReload, mnImages, mnDown, mnVolumes}
	if !reflect.DeepEqual(f.calls, want) {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(f.calls, "\n"), strings.Join(want, "\n"))
	}
	if _, err := os.Stat(unit); !os.IsNotExist(err) {
		t.Errorf("unit file still there: %v", err)
	}
	wantRes := RetireResult{Found: true, UnitRemoved: true, ProjectDown: true,
		Volumes: []string{"aiman-memory_db", "aiman-memory_data"}, Images: []string{"sha256:aaa", "sha256:bbb"}}
	if !reflect.DeepEqual(res, wantRes) {
		t.Errorf("result = %+v\nwant %+v", res, wantRes)
	}
	keyDir := filepath.Join(home, ".aiman", "memory")
	wantLog := "memory: retired the aiman-memory engine; kept volumes aiman-memory_db aiman-memory_data and images sha256:aaa sha256:bbb and " +
		keyDir + "; delete them with: docker volume rm aiman-memory_db aiman-memory_data && docker image rm sha256:aaa sha256:bbb"
	if len(f.logs) != 1 || f.logs[0] != wantLog {
		t.Errorf("logs = %q\nwant [%q]", f.logs, wantLog)
	}
	mnNoDelete(t, f.calls)

	// stop and disable errors are ignored.
	home2 := t.TempDir()
	mnUnitFile(t, home2)
	g := &mnRetire{answer: map[string]string{mnComposeLs: "[]"}, fail: map[string]error{mnStop: errors.New("inactive"), mnDisable: errors.New("not enabled")}}
	res, err = RetireMemoryEngine(context.Background(), RetireOptions{Home: home2, Run: g.run, Log: g.log})
	if err != nil || !res.Found || !res.UnitRemoved || res.ProjectDown {
		t.Errorf("unit only: %+v %v", res, err)
	}
	if !reflect.DeepEqual(g.calls, []string{mnComposeLs, mnStop, mnDisable, mnReload, mnVolumes}) {
		t.Errorf("unit-only calls = %q", g.calls)
	}
}

func TestRetireMemoryNothingToDo(t *testing.T) {
	cases := map[string]*mnRetire{
		"empty list":   {answer: map[string]string{mnComposeLs: "[]"}},
		"eval only":    {answer: map[string]string{mnComposeLs: `[{"Name":"aiman-memory-eval","Status":"exited(0)"}]`}},
		"docker fails": {fail: map[string]error{mnComposeLs: errors.New("docker: not found")}},
	}
	for name, f := range cases {
		res, err := RetireMemoryEngine(context.Background(), RetireOptions{Home: t.TempDir(), Run: f.run, Log: f.log})
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if res.Found || res.UnitRemoved || res.ProjectDown || len(res.Volumes) != 0 || len(res.Images) != 0 {
			t.Errorf("%s: result %+v", name, res)
		}
		if !reflect.DeepEqual(f.calls, []string{mnComposeLs}) {
			t.Errorf("%s: calls %q, want only compose ls", name, f.calls)
		}
		if len(f.logs) != 0 {
			t.Errorf("%s: logged %q", name, f.logs)
		}
	}
}

func TestRetireMemoryKeepsVolumes(t *testing.T) {
	home := t.TempDir()
	keyDir := filepath.Join(home, ".aiman", "memory")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(keyDir, "api-key")
	if err := os.WriteFile(keyFile, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &mnRetire{answer: map[string]string{
		mnComposeLs: `[{"Name":"aiman-memory","Status":"exited(3)"}]`,
		mnImages:    "sha256:ccc\n",
		mnVolumes:   "aiman-memory_db\n",
	}}
	res, err := RetireMemoryEngine(context.Background(), RetireOptions{Home: home, Run: f.run, Log: f.log})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.calls, []string{mnComposeLs, mnImages, mnDown, mnVolumes}) {
		t.Errorf("calls = %q (no unit file, so no systemctl)", f.calls)
	}
	if !res.Found || res.UnitRemoved || !res.ProjectDown || !reflect.DeepEqual(res.Volumes, []string{"aiman-memory_db"}) {
		t.Errorf("result = %+v", res)
	}
	mnNoDelete(t, f.calls)
	if _, err := os.Stat(keyFile); err != nil {
		t.Errorf("key directory touched: %v", err)
	}
	if len(f.logs) != 1 || !strings.Contains(f.logs[0], "docker volume rm aiman-memory_db") {
		t.Errorf("log = %q", f.logs)
	}
}
