package awscli

import (
	"os"
	"testing"
)

func TestRealReleaseVerifies(t *testing.T) {
	dir := os.Getenv("AWSCLI_REAL_DIR")
	if dir == "" {
		t.Skip("set AWSCLI_REAL_DIR to a directory holding the pinned x86_64 zip and .sig")
	}
	z, _ := os.ReadFile(dir + "/awscli-exe-linux-x86_64-" + Version + ".zip")
	s, _ := os.ReadFile(dir + "/awscli-exe-linux-x86_64-" + Version + ".zip.sig")
	if err := (&Installer{}).verify(z, s); err != nil {
		t.Fatal(err)
	}
	s[len(s)/2] ^= 1
	if (&Installer{}).verify(z, s) == nil {
		t.Fatal("corrupted signature accepted")
	}
}
