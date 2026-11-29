// Package awscli installs and probes the AWS CLI v2 for serve. The CLI is
// downloaded from AWS, checked against AWS's published PGP key and installed
// under the user's home; nothing here escalates privileges.
package awscli

import (
	"archive/zip"
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
)

const (
	// Version is the release serve installs when no usable CLI is present.
	Version = "2.42.5"
	// MinVersion is the oldest CLI that has `aws login --remote`.
	MinVersion = "2.32.0"

	StateOK         = "ok"
	StateInstalling = "installing"
	StateFailed     = "failed"
	StateMissing    = "missing"

	defaultBaseURL = "https://awscli.amazonaws.com"
	maxZipBytes    = 200 << 20
	maxUnpacked    = 1 << 30
	maxSigBytes    = 64 << 10
)

// publicKey is the AWS CLI team key (fingerprint
// FB5DB77FD5C118B80511ADA8A6310ACC4672475C) from the AWS CLI install guide.
//
//go:embed aws-cli-public-key.asc
var publicKey []byte

// Info describes the CLI serve found or installed.
type Info struct{ Version, Path, State string }

// Installer ensures a usable AWS CLI exists.
type Installer struct {
	Home      string
	HTTP      *http.Client
	BaseURL   string // default https://awscli.amazonaws.com
	Arch      string // "x86_64" or "aarch64"
	PublicKey []byte // armored AWS CLI signing key; default is AWS's
	LookPath  func(file string) (string, error)
	Run       func(ctx context.Context, name string, args ...string) ([]byte, error)

	mu sync.Mutex
}

var versionRe = regexp.MustCompile(`aws-cli/(\d+\.\d+\.\d+)`)

// Probe runs `<path> --version` and returns the CLI version.
func (i *Installer) Probe(ctx context.Context, path string) (string, error) {
	out, err := i.run(ctx, path, "--version")
	if err != nil {
		return "", err
	}
	m := versionRe.FindSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("unrecognised version output from %s", path)
	}
	return string(m[1]), nil
}

// Ensure returns a CLI at least MinVersion, installing Version under
// Home/.local when none is found. Calls are serialised.
func (i *Installer) Ensure(ctx context.Context) (Info, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	own := filepath.Join(i.Home, ".local", "bin", "aws")
	cands := []string{own}
	look := i.LookPath
	if look == nil {
		look = exec.LookPath
	}
	if p, err := look("aws"); err == nil && p != own {
		cands = append(cands, p)
	}
	for _, p := range cands {
		if v, err := i.Probe(ctx, p); err == nil && AtLeast(v, MinVersion) {
			return Info{Version: v, Path: p, State: StateOK}, nil
		}
	}
	if err := i.install(ctx); err != nil {
		return Info{State: StateFailed}, err
	}
	v, err := i.Probe(ctx, own)
	if err != nil {
		return Info{State: StateFailed}, fmt.Errorf("installed aws cli does not run: %w", err)
	}
	if !AtLeast(v, MinVersion) {
		return Info{State: StateFailed}, fmt.Errorf("installed aws cli %s is below %s", v, MinVersion)
	}
	return Info{Version: v, Path: own, State: StateOK}, nil
}

func (i *Installer) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if i.Run != nil {
		return i.Run(ctx, name, args...)
	}
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func (i *Installer) install(ctx context.Context) error {
	arch := i.Arch
	if arch != "x86_64" && arch != "aarch64" {
		return fmt.Errorf("unsupported architecture %q", arch)
	}
	base := strings.TrimRight(i.BaseURL, "/")
	if base == "" {
		base = defaultBaseURL
	}
	url := fmt.Sprintf("%s/awscli-exe-linux-%s-%s.zip", base, arch, Version)
	zipBody, err := i.fetch(ctx, url, maxZipBytes)
	if err != nil {
		return err
	}
	sig, err := i.fetch(ctx, url+".sig", maxSigBytes)
	if err != nil {
		return err
	}
	if err := i.verify(zipBody, sig); err != nil {
		return err
	}
	tmpRoot := filepath.Join(i.Home, ".aiman", "tmp")
	if err := os.MkdirAll(tmpRoot, 0o700); err != nil {
		return err
	}
	scratch, err := os.MkdirTemp(tmpRoot, "awscli-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	if err := unzip(zipBody, scratch); err != nil {
		return err
	}
	installer := filepath.Join(scratch, "aws", "install")
	out, err := i.run(ctx, installer, "-i", filepath.Join(i.Home, ".local", "aws-cli"),
		"-b", filepath.Join(i.Home, ".local", "bin"), "--update")
	if err != nil {
		return fmt.Errorf("aws cli installer: %w: %s", err, firstLine(out))
	}
	return nil
}

func firstLine(b []byte) string {
	s := strings.TrimSpace(string(b))
	if n := strings.IndexByte(s, '\n'); n >= 0 {
		s = s[:n]
	}
	return s
}

func (i *Installer) fetch(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	c := i.HTTP
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Minute}
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("GET %s: larger than %d bytes", url, limit)
	}
	return b, nil
}

func (i *Installer) verify(body, sig []byte) error {
	key := i.PublicKey
	if len(key) == 0 {
		key = publicKey
	}
	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(key))
	if err != nil {
		return fmt.Errorf("aws cli public key: %w", err)
	}
	if bytes.HasPrefix(bytes.TrimSpace(sig), []byte("-----BEGIN")) {
		_, err = openpgp.CheckArmoredDetachedSignature(ring, bytes.NewReader(body), bytes.NewReader(sig), nil)
	} else {
		_, err = openpgp.CheckDetachedSignature(ring, bytes.NewReader(body), bytes.NewReader(sig), nil)
	}
	if err != nil {
		return fmt.Errorf("aws cli signature check failed: %w", err)
	}
	return nil
}

func unzip(body []byte, dst string) error {
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer root.Close()
	var total uint64
	for _, f := range zr.File {
		name := f.Name
		if filepath.IsAbs(name) || strings.HasPrefix(name, "/") || hasDotDot(name) {
			return fmt.Errorf("unsafe path %q in archive", name)
		}
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 || (!mode.IsRegular() && !mode.IsDir()) {
			return fmt.Errorf("unsupported entry %q in archive", name)
		}
		if mode.IsDir() {
			if err := root.MkdirAll(name, 0o755); err != nil {
				return err
			}
			continue
		}
		total += f.UncompressedSize64
		if total > maxUnpacked {
			return errors.New("archive unpacks past the size limit")
		}
		if dir := filepath.Dir(name); dir != "." {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}
		if err := writeEntry(root, f, name, mode.Perm()|0o600); err != nil {
			return err
		}
	}
	return nil
}

func writeEntry(root *os.Root, f *zip.File, name string, perm os.FileMode) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	// The caller has already refused an archive whose entries sum past
	// maxUnpacked, so the declared size fits an int64.
	n, err := io.Copy(out, io.LimitReader(rc, int64(f.UncompressedSize64)+1)) //nolint:gosec // G115: bounded by maxUnpacked
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n < 0 || uint64(n) != f.UncompressedSize64 { //nolint:gosec // G115: n is checked non-negative first
		return fmt.Errorf("entry %q is not its declared size", name)
	}
	return nil
}

func hasDotDot(name string) bool {
	for _, p := range strings.Split(filepath.ToSlash(name), "/") {
		if p == ".." {
			return true
		}
	}
	return false
}

// AtLeast reports whether version v is >= min, both dotted numerics.
func AtLeast(v, min string) bool {
	a, ok1 := parse(v)
	b, ok2 := parse(min)
	if !ok1 || !ok2 {
		return false
	}
	for k := range a {
		if a[k] != b[k] {
			return a[k] > b[k]
		}
	}
	return true
}

func parse(s string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(strings.TrimSpace(s), ".")
	if len(parts) != 3 {
		return out, false
	}
	for k, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[k] = n
	}
	return out, true
}
