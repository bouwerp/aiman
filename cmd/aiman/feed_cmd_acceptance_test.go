package main

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bouwerp/aiman/internal/server"
)

// Acceptance tests for event-feed piece P9 (docs/specs/event-feed.md §9).

var feedTestAnswers = map[string]string{
	"feed.status": `{"type":"feed_status","enabled":true,"collector":{"state":"running","health":[]},"high_water":810,"pending":2,"open_actions":4,"high_actions":1,"batches_today":3,"settings":{}}`,
	"feed.events": `{"type":"feed_events","events":[]}`,
}

type feedReq struct {
	Method string
	Params map[string]any
}

// feedServe is a fake serve on a unix socket that records every request.
type feedServe struct {
	mu   sync.Mutex
	reqs []feedReq
}

func startFeedServe(t *testing.T) *feedServe {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "feedcmd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	f := &feedServe{}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	t.Setenv("AIMAN_SOCKET_PATH", sock)
	return f
}

func (f *feedServe) serve(c net.Conn) {
	defer c.Close()
	line, _ := bufio.NewReader(c).ReadBytes('\n')
	var req server.Request
	_ = json.Unmarshal(line, &req)
	var p map[string]any
	_ = json.Unmarshal(req.Params, &p)
	f.mu.Lock()
	f.reqs = append(f.reqs, feedReq{Method: req.Method, Params: p})
	f.mu.Unlock()
	answer, ok := feedTestAnswers[req.Method]
	if !ok {
		_, _ = c.Write([]byte(`{"id":"` + req.ID + `","error":{"code":"invalid_params","message":"unknown method ` + req.Method + `"}}` + "\n"))
		return
	}
	_, _ = c.Write([]byte(`{"id":"` + req.ID + `","result":` + answer + "}\n"))
}

// last returns the newest request for method.
func (f *feedServe) last(t *testing.T, method string) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.reqs) - 1; i >= 0; i-- {
		if f.reqs[i].Method == method {
			return f.reqs[i].Params
		}
	}
	t.Fatalf("no %s request; saw %+v", method, f.reqs)
	return nil
}

func (f *feedServe) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func runFeedArgs(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var err error
	out, _ := captureStdIO(t, func() { err = runWithArgs(t, t.TempDir(), append([]string{"feed"}, args...)...) })
	return out, err
}

func TestFeedCmdReadsMapToRPCs(t *testing.T) {
	cases := []struct {
		args   []string
		method string
		want   map[string]any
	}{
		{[]string{"status"}, "feed.status", map[string]any{}},
		{[]string{"events", "--batch", "37", "--digest"}, "feed.events",
			map[string]any{"batch": float64(37), "digest": true}},
	}
	for _, c := range cases {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			f := startFeedServe(t)
			if _, err := runFeedArgs(t, c.args...); err != nil {
				t.Fatalf("run: %v", err)
			}
			got := f.last(t, c.method)
			if len(got) != len(c.want) {
				t.Fatalf("params %v, want %v", got, c.want)
			}
			for k, v := range c.want {
				gb, _ := json.Marshal(got[k])
				wb, _ := json.Marshal(v)
				if string(gb) != string(wb) {
					t.Errorf("%s = %s, want %s", k, gb, wb)
				}
			}
		})
	}
}

func TestFeedCmdRefusesBadUsageWithoutCalling(t *testing.T) {
	for _, args := range [][]string{
		{"bogus"},
		{"act", "12", "dismiss"},
		{"actions"},
		{"memory"},
	} {
		f := startFeedServe(t)
		if _, err := runFeedArgs(t, args...); err == nil {
			t.Errorf("%v: no error", args)
		}
		if n := f.count(); n != 0 {
			t.Errorf("%v: sent %d requests", args, n)
		}
	}
}
