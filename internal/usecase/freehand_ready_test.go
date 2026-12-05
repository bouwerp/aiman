package usecase

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// The fixture is built from the composer placeholder in microsoft/FreeHand
// v0.1.1, src/freehand/tui.py.
func TestFreehandReadyScreen(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "bootdialogs", "freehand_ready.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(composerReadyRe).Match(b) {
		t.Fatal("composerReadyRe must match the FreeHand ready screen")
	}
	if !regexp.MustCompile(`/ commands · @ files`).Match(b) {
		t.Fatal("fixture lost the placeholder text")
	}
}
