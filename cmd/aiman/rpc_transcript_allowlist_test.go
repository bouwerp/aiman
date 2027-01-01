//go:build tuitranscript

package main

import "testing"

// TestRPCMethodsTranscript pins the transcript methods the TUI calls through
// the RPC stream (design TUI-TRANSCRIPT, P1): the stream refuses a method off
// rpcMethods before it dials serve.
func TestRPCMethodsTranscript(t *testing.T) {
	cases := []struct{ method, params string }{
		{"session.transcript", `{"session":"s1","limit":80}`},
		{"session.transcript", `{"session":"s1","subagent":"a1","after":"eyJmIjoiZjEifQ"}`},
		{"session.transcript_item", `{"session":"s1","id":"i1"}`},
		{"session.process_output", `{"session":"s1","id":"p1","since":10}`},
	}
	for _, tc := range cases {
		if _, err := rpcParams(tc.method, []byte(tc.params)); err != nil {
			t.Errorf("rpcParams(%s) = %v, want allowed", tc.method, err)
		}
	}
}
