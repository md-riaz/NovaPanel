package update

import (
	"archive/tar"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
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
		raw := `{"version":"1.2.3","artifacts":[{"os":"` + runtime.GOOS + `","arch":"` + runtime.GOARCH + `"}]}`
		pub, sig := signed(t, raw)
		m, err := VerifyManifest(pub, []byte(raw), sig)
		if err != nil || m.Version != "1.2.3" {
			t.Fatalf("verify: %v", err)
		}
		PublicKeyHex = hex.EncodeToString(pub)
		_, err = Check([]byte(raw), sig, installed)
		code(t, err, "precondition_failed")
	}
	raw := `{"version":"1.2.3","artifacts":[{"os":"` + runtime.GOOS + `","arch":"` + runtime.GOARCH + `"}]}`
	pub, sig := signed(t, raw)
	PublicKeyHex = hex.EncodeToString(pub)
	if _, err := Check([]byte(raw), sig, "dev"); err != nil {
		t.Fatalf("dev should accept valid release: %v", err)
	}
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
