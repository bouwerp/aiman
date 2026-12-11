package engine

// Acceptance tests for the shared-memory design (piece M1). Do not edit.
//
// Runs only with AIMAN_TEST_DOCKER=1. It pulls the pinned images, starts a
// project of its own (never aiman-memory) on a free loopback port with LLM
// provider none, checks health and the key, and removes the project with its
// volume.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestEngineDocker(t *testing.T) {
	if os.Getenv("AIMAN_TEST_DOCKER") != "1" {
		t.Skip("set AIMAN_TEST_DOCKER=1 to run the engine in Docker")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	o := Options{
		Dir:         filepath.Join(t.TempDir(), "memory"),
		Project:     "aiman-memory-test-" + hex.EncodeToString(suffix),
		Port:        port,
		LLMProvider: "none",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	t.Cleanup(func() {
		dctx, dcancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer dcancel()
		if err := Down(dctx, o, true); err != nil {
			t.Logf("Down: %v", err)
		}
	})
	if err := Up(ctx, o, ""); err != nil {
		t.Fatalf("Up: %v", err)
	}
	key, err := EnsureKey(o.Dir)
	if err != nil {
		t.Fatal(err)
	}
	base := BaseURL(port)
	deadline := time.Now().Add(3 * time.Minute)
	for {
		err = Health(ctx, base, key)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("engine not healthy after 3m: %v", err)
		}
		time.Sleep(2 * time.Second)
	}

	// The tenant extension is on: a call without the key is refused, one
	// with it is answered.
	get := func(auth string) int {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/default/banks", nil)
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET banks: %v", err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := get(""); code != http.StatusUnauthorized {
		t.Errorf("banks without a key: %d, want 401", code)
	}
	if code := get("wrong-key"); code != http.StatusUnauthorized {
		t.Errorf("banks with a wrong key: %d, want 401", code)
	}
	if code := get(key); code != http.StatusOK {
		t.Errorf("banks with the key: %d, want 200", code)
	}

	// The API answers on loopback only.
	if addrs, _ := net.InterfaceAddrs(); len(addrs) > 0 {
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.IsLoopback() || ipn.IP.To4() == nil {
				continue
			}
			c, err := net.DialTimeout("tcp", net.JoinHostPort(ipn.IP.String(), strconv.Itoa(port)), time.Second)
			if err == nil {
				_ = c.Close()
				t.Errorf("engine port answers on %s", ipn.IP)
			}
		}
	}
}
