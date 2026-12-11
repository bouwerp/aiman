package jira

import (
	"net/http"
	"testing"
	"time"
)

func TestRetryAfterHeader(t *testing.T) {
	cases := map[string]time.Duration{"": 5 * time.Second, "x": 5 * time.Second, "0": 0, "3": 3 * time.Second, "999": 60 * time.Second}
	for v, want := range cases {
		h := http.Header{}
		if v != "" {
			h.Set("Retry-After", v)
		}
		if got := retryAfter(h); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestNormalizeSiteLoopbackAndScheme(t *testing.T) {
	for _, ok := range []string{"http://localhost:1", "http://[::1]:8080", "HTTPS://E.atlassian.net"} {
		if _, err := NormalizeSite(ok); err != nil {
			t.Errorf("NormalizeSite(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"ftp://e.atlassian.net", "https://e.atlassian.net#x", "https://u:p@e.atlassian.net"} {
		if _, err := NormalizeSite(bad); err == nil {
			t.Errorf("NormalizeSite(%q) accepted", bad)
		}
	}
}
