package agenthook

import "testing"

func TestFreehandCommand(t *testing.T) {
	cases := map[string]string{
		"freehand":                         FreehandLauncher,
		"freehand --model claude-opus-5-5": FreehandLauncher + " --model claude-opus-5-5",
		"FOO=1 freehand --effort high":     "FOO=1 " + FreehandLauncher + " --effort high",
		FreehandLauncher + " --resume abc": FreehandLauncher + " --resume abc",
		"claude --model x":                 "claude --model x",
	}
	for in, want := range cases {
		if got := FreehandCommand(in); got != want {
			t.Errorf("FreehandCommand(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFreehandResumeIsDefault(t *testing.T) {
	got := WithResume(FreehandLauncher+" --model m", "abc")
	if want := FreehandLauncher + " --resume abc --model m"; got != want {
		t.Fatalf("WithResume = %q, want %q", got, want)
	}
}
