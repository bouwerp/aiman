package awscli

// Acceptance test for P0 of docs/specs/aws-console-login.md: serve installs a
// pinned AWS CLI v2 under the user's home, PGP-checked, without sudo.
//
// The implementation needs github.com/ProtonMail/go-crypto (openpgp) in go.mod;
// this test signs its fake release with it.
//
// API this test fixes:
//
//	const Version = "<pinned 2.x.y>"   // >= MinVersion
//	const MinVersion = "2.32.0"
//	const StateOK, StateInstalling, StateFailed, StateMissing = "ok", "installing", "failed", "missing"
//	type Info struct{ Version, Path, State string }
//	type Installer struct {
//		Home      string
//		HTTP      *http.Client
//		BaseURL   string // default https://awscli.amazonaws.com
//		Arch      string // "x86_64" or "aarch64"
//		PublicKey []byte // armored AWS CLI signing key
//		LookPath  func(file string) (string, error) // nil: exec.LookPath
//		Run       func(ctx context.Context, name string, args ...string) ([]byte, error)
//	}
//	func (i *Installer) Ensure(ctx context.Context) (Info, error)
//	func (i *Installer) Probe(ctx context.Context, path string) (version string, err error)
//	func AtLeast(version, min string) bool

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

type pgpKey struct {
	entity *openpgp.Entity
	public []byte // armored
}

func newPGPKey(t *testing.T) pgpKey {
	t.Helper()
	e, err := openpgp.NewEntity("aws cli test", "", "awscli@example.invalid", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
	if err != nil {
		t.Fatalf("NewEntity: %v", err)
	}
	var buf bytes.Buffer
	w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Serialize(w); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return pgpKey{entity: e, public: buf.Bytes()}
}

func (k pgpKey) sign(t *testing.T, data []byte, armored bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	var err error
	if armored {
		err = openpgp.ArmoredDetachSign(&buf, k.entity, bytes.NewReader(data), nil)
	} else {
		err = openpgp.DetachSign(&buf, k.entity, bytes.NewReader(data), nil)
	}
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return buf.Bytes()
}

// releaseZip is a minimal AWS CLI installer archive: aws/install plus a dist.
func releaseZip(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range map[string]string{
		"aws/install":   "#!/bin/sh\necho fake installer\n",
		"aws/dist/aws":  "fake binary",
		"aws/README.md": "readme",
	} {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(0o755)
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// release serves one zip and its signature and records every path asked for.
type release struct {
	mu    sync.Mutex
	paths []string
	srv   *httptest.Server
}

func serveRelease(t *testing.T, arch string, zipBody, sig []byte) *release {
	t.Helper()
	r := &release{}
	base := "/awscli-exe-linux-" + arch + "-" + Version + ".zip"
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.paths = append(r.paths, req.URL.Path)
		r.mu.Unlock()
		switch req.URL.Path {
		case base:
			_, _ = w.Write(zipBody)
		case base + ".sig":
			_, _ = w.Write(sig)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *release) requested() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.paths...)
}

type call struct {
	name string
	args []string
}

// fakeHost answers Run: "--version" on a known path prints that path's
// version; running <dir>/aws/install records the call and creates the
// installed binary, which then reports Version.
type fakeHost struct {
	t        *testing.T
	home     string
	mu       sync.Mutex
	calls    []call
	versions map[string]string // path -> version printed by --version
	// installDir is the directory the installer script was run from.
	installDir string
}

func newFakeHost(t *testing.T, home string) *fakeHost {
	return &fakeHost{t: t, home: home, versions: map[string]string{}}
}

func versionLine(v string) string {
	return "aws-cli/" + v + " Python/3.13.7 Linux/6.12.115 exe/x86_64.debian.13\n"
}

func (f *fakeHost) run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{name: name, args: append([]string(nil), args...)})
	if len(args) == 1 && args[0] == "--version" {
		v, ok := f.versions[name]
		if !ok {
			return nil, errors.New("exec: " + name + ": no such file or directory")
		}
		return []byte(versionLine(v)), nil
	}
	if strings.HasSuffix(name, "/aws/install") {
		if _, err := os.Stat(name); err != nil {
			f.t.Errorf("installer %s was not extracted before it ran: %v", name, err)
		}
		f.installDir = filepath.Dir(filepath.Dir(name))
		bin := filepath.Join(f.home, ".local", "bin", "aws")
		if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Join(f.home, ".local", "aws-cli"), 0o755); err != nil {
			return nil, err
		}
		f.versions[bin] = Version
		return []byte("You can now run: " + bin + " --version\n"), nil
	}
	return nil, errors.New("unexpected command " + name)
}

func (f *fakeHost) installCalls() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if strings.HasSuffix(c.name, "/aws/install") {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeHost) assertNoSudo() {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if filepath.Base(c.name) == "sudo" || filepath.Base(c.name) == "doas" {
			f.t.Errorf("ran %s %v: the installer must never escalate", c.name, c.args)
		}
		for _, a := range c.args {
			if a == "sudo" || a == "doas" {
				f.t.Errorf("ran %s %v: the installer must never escalate", c.name, c.args)
			}
		}
	}
}

func lookPath(paths map[string]string) func(string) (string, error) {
	return func(file string) (string, error) {
		if p, ok := paths[file]; ok {
			return p, nil
		}
		return "", errors.New("executable file not found in $PATH")
	}
}

func TestPinnedVersionMeetsMinimum(t *testing.T) {
	if MinVersion != "2.32.0" {
		t.Fatalf("MinVersion = %q, want 2.32.0 (aws login --remote)", MinVersion)
	}
	if !AtLeast(Version, MinVersion) {
		t.Fatalf("pinned Version %q is below MinVersion %q", Version, MinVersion)
	}
	for _, c := range []struct {
		v, min string
		want   bool
	}{
		{"2.32.0", "2.32.0", true},
		{"2.32.10", "2.32.9", true},
		{"2.100.0", "2.32.0", true},
		{"2.31.39", "2.32.0", false},
		{"1.44.0", "2.32.0", false},
		{"3.0.0", "2.32.0", true},
		{"", "2.32.0", false},
		{"garbage", "2.32.0", false},
	} {
		if got := AtLeast(c.v, c.min); got != c.want {
			t.Errorf("AtLeast(%q, %q) = %v, want %v", c.v, c.min, got, c.want)
		}
	}
	states := []string{StateOK, StateInstalling, StateFailed, StateMissing}
	want := []string{"ok", "installing", "failed", "missing"}
	for i := range states {
		if states[i] != want[i] {
			t.Errorf("state %d = %q, want %q", i, states[i], want[i])
		}
	}
}

func TestProbeParsesVersion(t *testing.T) {
	f := newFakeHost(t, t.TempDir())
	f.versions["/usr/bin/aws"] = "2.32.3"
	in := &Installer{Home: f.home, Run: f.run}
	v, err := in.Probe(context.Background(), "/usr/bin/aws")
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if v != "2.32.3" {
		t.Fatalf("Probe = %q, want 2.32.3", v)
	}
	if _, err := in.Probe(context.Background(), "/nowhere/aws"); err == nil {
		t.Fatal("Probe of a missing binary must fail")
	}
}

func TestEnsureKeepsCurrentCLIOnPath(t *testing.T) {
	home := t.TempDir()
	key := newPGPKey(t)
	zipBody := releaseZip(t)
	rel := serveRelease(t, "x86_64", zipBody, key.sign(t, zipBody, true))
	f := newFakeHost(t, home)
	f.versions["/usr/local/bin/aws"] = "2.33.1"

	in := &Installer{
		Home: home, HTTP: rel.srv.Client(), BaseURL: rel.srv.URL, Arch: "x86_64",
		PublicKey: key.public, Run: f.run,
		LookPath: lookPath(map[string]string{"aws": "/usr/local/bin/aws"}),
	}
	info, err := in.Ensure(context.Background())
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if info.State != StateOK || info.Version != "2.33.1" || info.Path != "/usr/local/bin/aws" {
		t.Fatalf("Ensure = %+v, want ok 2.33.1 at /usr/local/bin/aws", info)
	}
	if got := rel.requested(); len(got) != 0 {
		t.Fatalf("a current CLI must not trigger a download; requested %v", got)
	}
	if got := f.installCalls(); len(got) != 0 {
		t.Fatalf("a current CLI must not run the installer: %v", got)
	}
	f.assertNoSudo()
}

func TestEnsureInstallsOverOldCLI(t *testing.T) {
	home := t.TempDir()
	key := newPGPKey(t)
	zipBody := releaseZip(t)
	rel := serveRelease(t, "x86_64", zipBody, key.sign(t, zipBody, true))
	f := newFakeHost(t, home)
	f.versions["/usr/bin/aws"] = "2.15.0"

	in := &Installer{
		Home: home, HTTP: rel.srv.Client(), BaseURL: rel.srv.URL, Arch: "x86_64",
		PublicKey: key.public, Run: f.run,
		LookPath: lookPath(map[string]string{"aws": "/usr/bin/aws"}),
	}
	info, err := in.Ensure(context.Background())
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	bin := filepath.Join(home, ".local", "bin", "aws")
	if info.State != StateOK || info.Version != Version || info.Path != bin {
		t.Fatalf("Ensure = %+v, want ok %s at %s", info, Version, bin)
	}

	zipPath := "/awscli-exe-linux-x86_64-" + Version + ".zip"
	got := rel.requested()
	for _, want := range []string{zipPath, zipPath + ".sig"} {
		found := false
		for _, p := range got {
			if p == want {
				found = true
			}
		}
		if !found {
			t.Errorf("did not download %s; requested %v", want, got)
		}
	}

	calls := f.installCalls()
	if len(calls) != 1 {
		t.Fatalf("installer ran %d times, want once: %+v", len(calls), calls)
	}
	wantArgs := []string{"-i", filepath.Join(home, ".local", "aws-cli"), "-b", filepath.Join(home, ".local", "bin"), "--update"}
	if strings.Join(calls[0].args, " ") != strings.Join(wantArgs, " ") {
		t.Fatalf("installer args = %v, want %v", calls[0].args, wantArgs)
	}
	if strings.HasPrefix(calls[0].name, home+"/.local/") {
		t.Errorf("installer ran from %s: extract to a scratch directory, not the install target", calls[0].name)
	}
	if f.installDir != "" {
		if _, err := os.Stat(f.installDir); !os.IsNotExist(err) {
			t.Errorf("scratch directory %s left behind after install (err %v)", f.installDir, err)
		}
	}
	f.assertNoSudo()
}

func TestEnsureInstallsWhenNoCLIAndAcceptsBinarySignature(t *testing.T) {
	home := t.TempDir()
	key := newPGPKey(t)
	zipBody := releaseZip(t)
	rel := serveRelease(t, "aarch64", zipBody, key.sign(t, zipBody, false))
	f := newFakeHost(t, home)

	in := &Installer{
		Home: home, HTTP: rel.srv.Client(), BaseURL: rel.srv.URL, Arch: "aarch64",
		PublicKey: key.public, Run: f.run,
		LookPath: lookPath(nil),
	}
	info, err := in.Ensure(context.Background())
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if info.State != StateOK || info.Version != Version {
		t.Fatalf("Ensure = %+v, want ok %s", info, Version)
	}
	want := "/awscli-exe-linux-aarch64-" + Version + ".zip"
	found := false
	for _, p := range rel.requested() {
		if p == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("did not download %s; requested %v", want, rel.requested())
	}
	if len(f.installCalls()) != 1 {
		t.Fatalf("installer should run once, ran %d", len(f.installCalls()))
	}
	f.assertNoSudo()
}

func TestEnsureUsesItsOwnInstallFirst(t *testing.T) {
	home := t.TempDir()
	key := newPGPKey(t)
	zipBody := releaseZip(t)
	rel := serveRelease(t, "x86_64", zipBody, key.sign(t, zipBody, true))
	f := newFakeHost(t, home)
	bin := filepath.Join(home, ".local", "bin", "aws")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.versions[bin] = Version
	f.versions["/usr/bin/aws"] = "2.15.0"

	in := &Installer{
		Home: home, HTTP: rel.srv.Client(), BaseURL: rel.srv.URL, Arch: "x86_64",
		PublicKey: key.public, Run: f.run,
		LookPath: lookPath(map[string]string{"aws": "/usr/bin/aws"}),
	}
	info, err := in.Ensure(context.Background())
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if info.State != StateOK || info.Path != bin || info.Version != Version {
		t.Fatalf("Ensure = %+v, want the existing install at %s", info, bin)
	}
	if len(rel.requested()) != 0 || len(f.installCalls()) != 0 {
		t.Fatalf("an existing current install must not download or reinstall: %v %v", rel.requested(), f.installCalls())
	}
}

func assertNothingInstalled(t *testing.T, home string, f *fakeHost) {
	t.Helper()
	if got := f.installCalls(); len(got) != 0 {
		t.Fatalf("installer ran despite a bad signature: %+v", got)
	}
	for _, p := range []string{
		filepath.Join(home, ".local", "aws-cli"),
		filepath.Join(home, ".local", "bin", "aws"),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s exists after a refused install (err %v)", p, err)
		}
	}
}

func TestEnsureRefusesSignatureFromAnotherKey(t *testing.T) {
	home := t.TempDir()
	trusted := newPGPKey(t)
	other := newPGPKey(t)
	zipBody := releaseZip(t)
	rel := serveRelease(t, "x86_64", zipBody, other.sign(t, zipBody, true))
	f := newFakeHost(t, home)

	in := &Installer{
		Home: home, HTTP: rel.srv.Client(), BaseURL: rel.srv.URL, Arch: "x86_64",
		PublicKey: trusted.public, Run: f.run, LookPath: lookPath(nil),
	}
	info, err := in.Ensure(context.Background())
	if err == nil {
		t.Fatal("Ensure must fail when the signature is not from the pinned key")
	}
	if info.State != StateFailed {
		t.Fatalf("state = %q, want %q", info.State, StateFailed)
	}
	assertNothingInstalled(t, home, f)
	f.assertNoSudo()
}

func TestEnsureRefusesTamperedZip(t *testing.T) {
	home := t.TempDir()
	key := newPGPKey(t)
	zipBody := releaseZip(t)
	sig := key.sign(t, zipBody, true)
	tampered := append(append([]byte(nil), zipBody...), []byte("trailing bytes")...)
	rel := serveRelease(t, "x86_64", tampered, sig)
	f := newFakeHost(t, home)

	in := &Installer{
		Home: home, HTTP: rel.srv.Client(), BaseURL: rel.srv.URL, Arch: "x86_64",
		PublicKey: key.public, Run: f.run, LookPath: lookPath(nil),
	}
	info, err := in.Ensure(context.Background())
	if err == nil || info.State != StateFailed {
		t.Fatalf("Ensure = %+v, %v; want failed for a zip that does not match its signature", info, err)
	}
	assertNothingInstalled(t, home, f)
}

func TestEnsureRefusesMissingSignature(t *testing.T) {
	home := t.TempDir()
	key := newPGPKey(t)
	zipBody := releaseZip(t)
	// Serve the zip but 404 the .sig.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, ".zip") {
			_, _ = w.Write(zipBody)
			return
		}
		http.NotFound(w, req)
	}))
	t.Cleanup(srv.Close)
	f := newFakeHost(t, home)

	in := &Installer{
		Home: home, HTTP: srv.Client(), BaseURL: srv.URL, Arch: "x86_64",
		PublicKey: key.public, Run: f.run, LookPath: lookPath(nil),
	}
	info, err := in.Ensure(context.Background())
	if err == nil || info.State != StateFailed {
		t.Fatalf("Ensure = %+v, %v; want failed with no signature", info, err)
	}
	assertNothingInstalled(t, home, f)
}
