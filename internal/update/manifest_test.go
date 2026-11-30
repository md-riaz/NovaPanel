package update

import (
	"archive/tar"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"novapanel/internal/rpcerr"
)

func signed(t *testing.T, raw string) (ed25519.PublicKey, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(raw)))
}
func code(t *testing.T, err error, want string) {
	t.Helper()
	var e *rpcerr.CodedError
	if !errors.As(err, &e) || e.Code != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}
func TestVerifySignatureBeforeParse(t *testing.T) {
	pub, _ := signed(t, "{}")
	_, err := VerifyManifest(pub, []byte("{"), "bad")
	code(t, err, "invalid_argument")
}
func TestCheckAntiRollbackAndDev(t *testing.T) {
	for _, installed := range []string{"1.2.3", "1.2.4"} {
		raw := `{"version":"1.2.3","artifacts":[{"os":"` + runtime.GOOS + `","arch":"` + runtime.GOARCH + `","url":"https://example.test/a.tar","sha256":"` + strings.Repeat("a", 64) + `","size":1}]}`
		pub, sig := signed(t, raw)
		m, err := VerifyManifest(pub, []byte(raw), sig)
		if err != nil || m.Version != "1.2.3" {
			t.Fatalf("verify: %v", err)
		}
		PublicKeyHex = hex.EncodeToString(pub)
		_, err = Check([]byte(raw), sig, installed)
		code(t, err, "precondition_failed")
	}
	raw := `{"version":"1.2.3","artifacts":[{"os":"` + runtime.GOOS + `","arch":"` + runtime.GOARCH + `","url":"https://example.test/a.tar","sha256":"` + strings.Repeat("a", 64) + `","size":1}]}`
	pub, sig := signed(t, raw)
	PublicKeyHex = hex.EncodeToString(pub)
	if _, err := Check([]byte(raw), sig, "dev"); err != nil {
		t.Fatalf("dev should accept valid release: %v", err)
	}
}

func TestMissingPlatformArtifactAndStablePrerelease(t *testing.T) {
	raw := `{"version":"1.2.3","artifacts":[{"os":"no-such-os","arch":"no-such-arch"}]}`
	pub, sig := signed(t, raw)
	if _, err := VerifyManifest(pub, []byte(raw), sig); err == nil {
		t.Fatal("missing platform artifact accepted")
	}
	raw = `{"version":"1.2.3-rc.1","artifacts":[{"os":"` + runtime.GOOS + `","arch":"` + runtime.GOARCH + `","url":"https://example.test/a.tar","sha256":"` + strings.Repeat("a", 64) + `","size":1}]}`
	pub, sig = signed(t, raw)
	PublicKeyHex = hex.EncodeToString(pub)
	_, err := Check([]byte(raw), sig, "dev")
	code(t, err, "precondition_failed")
}
func TestUnsetKey(t *testing.T) {
	old := PublicKeyHex
	PublicKeyHex = ""
	defer func() { PublicKeyHex = old }()
	_, err := Check(nil, "", "dev")
	code(t, err, "unsupported")
}
func archive(t *testing.T, name string, typ byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "a.tar")
	f, e := os.Create(p)
	if e != nil {
		t.Fatal(e)
	}
	w := tar.NewWriter(f)
	if e = w.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: 1, Typeflag: typ}); e == nil && typ == tar.TypeReg {
		_, e = w.Write([]byte("x"))
	}
	if e != nil {
		t.Fatal(e)
	}
	w.Close()
	f.Close()
	return p
}
func TestUnpackRejectsUnsafeEntries(t *testing.T) {
	for _, tc := range []struct {
		name string
		typ  byte
	}{{"/x", tar.TypeReg}, {"../x", tar.TypeReg}, {"novapanel/panel-agent", tar.TypeSymlink}, {"novapanel/extra", tar.TypeReg}} {
		t.Run(tc.name, func(t *testing.T) {
			p := archive(t, tc.name, tc.typ)
			b, _ := os.ReadFile(p)
			if err := Unpack(strings.NewReader(string(b)), t.TempDir(), Artifact{SHA256: hex.EncodeToString(sha256Bytes(b)), Size: int64(len(b))}); err == nil {
				t.Fatal("accepted unsafe archive")
			}
		})
	}
}
func sha256Bytes(b []byte) []byte { h := sha256.Sum256(b); return h[:] }

func TestUnpackIntegrityAndSuccess(t *testing.T) {
	var b strings.Builder
	w := tar.NewWriter(&b)
	for _, name := range []string{"panel-agent", "panel-web", "novapanelctl"} {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: 1, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(name[:1]))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	data := []byte(b.String())
	artifact := Artifact{SHA256: hex.EncodeToString(sha256Bytes(data)), Size: int64(len(data))}
	if err := Unpack(strings.NewReader(string(data)), t.TempDir(), Artifact{SHA256: artifact.SHA256, Size: artifact.Size + 1}); err == nil {
		t.Fatal("size mismatch accepted")
	}
	if err := Unpack(strings.NewReader(string(data)), t.TempDir(), Artifact{SHA256: strings.Repeat("0", 64), Size: artifact.Size}); err == nil {
		t.Fatal("sha256 mismatch accepted")
	}
	dir := t.TempDir()
	if err := Unpack(strings.NewReader(string(data)), dir, artifact); err != nil {
		t.Fatal(err)
	}
}

type countingReader struct {
	remaining int64
	read      int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	n := int64(len(p))
	if n > r.remaining {
		n = r.remaining
	}
	for i := int64(0); i < n; i++ {
		p[i] = 'x'
	}
	r.remaining -= n
	r.read += n
	return int(n), nil
}

func TestUnpackDownloadedCapsStreamingRead(t *testing.T) {
	r := &countingReader{remaining: 1 << 20}
	err := unpackDownloaded(r, t.TempDir(), Artifact{Size: 7})
	if err == nil || r.read != 8 {
		t.Fatalf("oversized stream: err=%v bytes read=%d", err, r.read)
	}
}

func TestBootstrapAndCurrentVersionFallback(t *testing.T) {
	base := t.TempDir()
	sources := map[string]string{}
	for _, name := range []string{"panel-agent", "panel-web", "novapanelctl"} {
		sources[name] = filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(sources[name], []byte(name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := CurrentVersion(base, "1.2.3"); err != nil || got != "1.2.3" {
		t.Fatalf("legacy current fallback: %q %v", got, err)
	}
	if err := Bootstrap(base, "1.2.3", sources); err != nil {
		t.Fatal(err)
	}
	if got, err := CurrentVersion(base, "1.2.3"); err != nil || got != "1.2.3" {
		t.Fatalf("bootstrapped current: %q %v", got, err)
	}
	if err := os.Remove(filepath.Join(base, "current")); err != nil {
		t.Fatal(err)
	}
	if err := Bootstrap(base, "1.2.3", sources); err != nil {
		t.Fatalf("replay bootstrap: %v", err)
	}
}

func TestApplyRollbackAndRecovery(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("atomic symlink replacement is a Linux install primitive")
	}
	var b strings.Builder
	w := tar.NewWriter(&b)
	for _, name := range []string{"panel-agent", "panel-web", "novapanelctl"} {
		_ = w.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: 1, Typeflag: tar.TypeReg})
		_, _ = w.Write([]byte("x"))
	}
	_ = w.Close()
	data := []byte(b.String())
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(data) }))
	defer srv.Close()
	base := t.TempDir()
	prior := filepath.Join(base, "1.0.0")
	if err := os.Mkdir(prior, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(prior, filepath.Join(base, "current")); err != nil {
		t.Fatal(err)
	}
	m := &Manifest{Version: "1.0.1", Artifact: Artifact{URL: srv.URL, SHA256: hex.EncodeToString(sha256Bytes(data)), Size: int64(len(data))}}
	restarts := 0
	restart := func(context.Context) error { restarts++; return nil }
	health := func(context.Context) error { return errors.New("unhealthy") }
	if err := Apply(context.Background(), base, m, srv.Client(), restart, health); err == nil {
		t.Fatal("failed health accepted")
	} else if restarts == 0 {
		t.Fatalf("apply failed before restart: %v", err)
	}
	got, err := os.Readlink(filepath.Join(base, "current"))
	if err != nil || got != prior {
		t.Fatalf("current=%q err=%v", got, err)
	}
	if restarts != 2 {
		t.Fatalf("restarts=%d", restarts)
	}
	if err := Recover(context.Background(), base, restart, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverInterruptedSwapRollsBack(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("atomic symlink replacement is a Linux install primitive")
	}
	base := t.TempDir()
	prior := filepath.Join(base, "1.0.0")
	next := filepath.Join(base, "1.0.1")
	if err := os.Mkdir(prior, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(next, 0755); err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(base, "current")
	if err := os.Symlink(prior, current); err != nil {
		t.Fatal(err)
	}
	if err := writeJournal(base, prior, "1.0.1"); err != nil {
		t.Fatal(err)
	}
	if err := swap(current, next); err != nil {
		t.Fatal(err)
	}
	checks := 0
	if err := Recover(context.Background(), base, func(context.Context) error { return nil }, func(context.Context) error {
		checks++
		if checks == 1 {
			return errors.New("unhealthy")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := os.Readlink(current)
	if err != nil || got != prior {
		t.Fatalf("current=%s err=%v", got, err)
	}
}
