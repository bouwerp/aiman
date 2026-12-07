package main

// Acceptance tests for docs/specs/SHARE.md piece S (CLI). Do not edit.

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
)

const cliSecret = "ghp_0123456789abcdefSECRET"

func TestRunSecretCommandSetsEnvAndMasks(t *testing.T) {
	var out, errb bytes.Buffer
	code, err := runSecretCommand(context.Background(),
		map[string][]byte{"GH_TOKEN": []byte(cliSecret)}, nil,
		[]string{"sh", "-c", `echo "out=$GH_TOKEN"; echo "err=$GH_TOKEN" >&2; test -n "$GH_TOKEN"`},
		[]string{"PATH=" + os.Getenv("PATH")}, &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v", code, err)
	}
	if strings.Contains(out.String()+errb.String(), cliSecret) {
		t.Fatalf("value printed: %q %q", out.String(), errb.String())
	}
	if strings.TrimSpace(out.String()) != "out=[secret:GH_TOKEN]" || strings.TrimSpace(errb.String()) != "err=[secret:GH_TOKEN]" {
		t.Fatalf("masked output %q %q", out.String(), errb.String())
	}
}

func TestRunSecretCommandExitCode(t *testing.T) {
	var out bytes.Buffer
	code, err := runSecretCommand(context.Background(), map[string][]byte{"K_ONE": []byte("value-one-1")}, nil,
		[]string{"sh", "-c", "exit 3"}, []string{"PATH=" + os.Getenv("PATH")}, &out, &out)
	if err != nil || code != 3 {
		t.Fatalf("code %d err %v, want 3", code, err)
	}
}

func TestRunSecretCommandFile(t *testing.T) {
	var out bytes.Buffer
	code, err := runSecretCommand(context.Background(),
		map[string][]byte{"KUBE": []byte("apiVersion: v1 kubeconfig-body")},
		map[string]string{"KUBE": "KUBECONFIG"},
		[]string{"sh", "-c", `stat -c %a "$KUBECONFIG"; grep -c kubeconfig-body "$KUBECONFIG"; echo "$KUBECONFIG"`},
		[]string{"PATH=" + os.Getenv("PATH")}, &out, &out)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v: %s", code, err, out.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || lines[0] != "600" || lines[1] != "1" {
		t.Fatalf("output %q", out.String())
	}
	if _, err := os.Stat(lines[2]); !os.IsNotExist(err) {
		t.Fatalf("temp file %s still exists after the command: %v", lines[2], err)
	}
}

func TestMaskWriterAcrossWrites(t *testing.T) {
	var buf bytes.Buffer
	w := newMaskWriter(&buf, map[string][]byte{"GH_TOKEN": []byte(cliSecret), "SHORT": []byte("abc")})
	half := len(cliSecret) / 2
	w.Write([]byte("a " + cliSecret[:half]))
	w.Write([]byte(cliSecret[half:] + " b abc\n"))
	w.Close()
	if got := buf.String(); got != "a [secret:GH_TOKEN] b abc\n" {
		t.Fatalf("masked %q", got)
	}
}

func TestSecretMethodsOnRPCAllowlist(t *testing.T) {
	for _, m := range []string{"secret.set", "secret.list", "secret.delete"} {
		if !rpcMethods[m] {
			t.Errorf("%s is not on aiman rpc's allowlist", m)
		}
	}
	if rpcMethods["secret.get"] {
		t.Error("secret.get must not be on aiman rpc's allowlist")
	}
}
