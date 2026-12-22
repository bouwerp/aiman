package awsdelegation

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestKeyAWSCLIKeyOnlyInEnv(t *testing.T) {
	argsFile := fakeAWSOnPath(t, `env | grep '^AWS_' | sort > "$(dirname "$0")/env"; echo '{}'`)
	t.Setenv("AWS_PROFILE", "should-be-dropped")
	cli := KeyAWSCLI{Env: []string{"AWS_ACCESS_KEY_ID=AKIDEXAMPLE", "AWS_SECRET_ACCESS_KEY=topsecretvalue"}}
	if _, err := cli.Run(context.Background(), "iam", "get-policy"); err != nil {
		t.Fatal(err)
	}
	argv, _ := os.ReadFile(argsFile)
	if strings.Contains(string(argv), "topsecretvalue") || strings.Contains(string(argv), "--profile") {
		t.Errorf("argv = %q", argv)
	}
	env, _ := os.ReadFile(strings.TrimSuffix(argsFile, "args") + "env")
	if string(env) != "AWS_ACCESS_KEY_ID=AKIDEXAMPLE\nAWS_SECRET_ACCESS_KEY=topsecretvalue\n" {
		t.Errorf("child AWS env = %q", env)
	}
}
