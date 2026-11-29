package update

import (
	"archive/tar"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"novapanel/internal/rpcerr"
)

// PublicKeyHex is set by release builds with -ldflags; there is no source-tree trust anchor.
var PublicKeyHex string

type Artifact struct {
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Filename string `json:"filename"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	URL      string `json:"url"`
}
type Manifest struct {
	Version     string     `json:"version"`
	SecurityFix bool       `json:"security_fix,omitempty"`
	Notes       string     `json:"notes,omitempty"`
	Artifacts   []Artifact `json:"artifacts"`
	Artifact    Artifact   `json:"-"`
}

var semver = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)

func key() (ed25519.PublicKey, error) {
	b, err := hex.DecodeString(PublicKeyHex)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, rpcerr.Errf("unsupported", "updates are not configured")
	}
	return ed25519.PublicKey(b), nil
}

func VerifyManifest(pub ed25519.PublicKey, raw []byte, signature string) (*Manifest, error) {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(signature))
	if err != nil || len(pub) != ed25519.PublicKeySize || len(sig) != ed25519.SignatureSize || !ed25519.Verify(pub, raw, sig) {
		return nil, rpcerr.Errf("invalid_argument", "invalid update signature")
	}
	var m Manifest
	if json.Unmarshal(raw, &m) != nil {
		return nil, rpcerr.Errf("invalid_argument", "invalid update manifest")
	}
	if !semver.MatchString(m.Version) {
		return nil, rpcerr.Errf("invalid_argument", "invalid update version")
	}
	for _, a := range m.Artifacts {
		if a.OS == runtime.GOOS && a.Arch == runtime.GOARCH {
			m.Artifact = a
			return &m, nil
		}
	}
	return nil, rpcerr.Errf("unsupported", "no update for this platform")
}

func Check(raw []byte, sig, installed string) (*Manifest, error) {
	pub, err := key()
	if err != nil {
		return nil, err
	}
	m, err := VerifyManifest(pub, raw, sig)
	if err != nil {
		return nil, err
	}
	if prerelease(m.Version) {
		return nil, rpcerr.Errf("precondition_failed", "stable updates cannot be prereleases")
	}
	if installed != "dev" && semver.MatchString(installed) && compare(m.Version, installed) <= 0 {
		return nil, rpcerr.Errf("precondition_failed", "update is not newer than installed version")
	}
	return m, nil
}
func prerelease(v string) bool { x := semver.FindStringSubmatch(v); return x == nil || x[4] != "" }
func compare(a, b string) int {
	x, y := semver.FindStringSubmatch(a), semver.FindStringSubmatch(b)
	for i := 1; i <= 3; i++ {
		var n, m uint64
		fmt.Sscan(x[i], &n)
		fmt.Sscan(y[i], &m)
		if n < m {
			return -1
		}
		if n > m {
			return 1
		}
	}
	if x[4] == y[4] {
		return 0
	}
	if x[4] == "" {
		return 1
	}
	if y[4] == "" {
		return -1
	}
	if x[4] < y[4] {
		return -1
	}
	return 1
}

// Unpack verifies the signed artifact digest and safely writes only the three executables.
func Unpack(r io.Reader, dir string, a Artifact) error {
	f, err := os.CreateTemp("", "novapanel-update-*.tar")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), r)
	if err != nil {
		f.Close()
		return err
	}
	if n != a.Size || hex.EncodeToString(h.Sum(nil)) != strings.ToLower(a.SHA256) {
		f.Close()
		return rpcerr.Errf("invalid_argument", "update artifact integrity check failed")
	}
	if _, err = f.Seek(0, 0); err != nil {
		f.Close()
		return err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	allowed := map[string]bool{"panel-agent": true, "panel-web": true, "novapanelctl": true}
	seen := map[string]bool{}
	for {
		hdr, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		name := hdr.Name
		clean := path.Clean(name)
		if path.IsAbs(name) || clean == ".." || strings.HasPrefix(clean, "../") || clean != name {
			return fmt.Errorf("unsafe archive path")
		}
		parts := strings.Split(clean, "/")
		if len(parts) > 2 || (len(parts) == 2 && parts[0] != "novapanel") || !allowed[parts[len(parts)-1]] {
			return fmt.Errorf("unexpected archive path")
		}
		base := parts[len(parts)-1]
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			return fmt.Errorf("non-regular archive entry")
		}
		if seen[base] {
			return fmt.Errorf("duplicate archive entry")
		}
		seen[base] = true
		dst := filepath.Join(dir, filepath.FromSlash(clean))
		if err = os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return err
		}
		out, e := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
		if e != nil {
			return e
		}
		_, e = io.Copy(out, tr)
		ce := out.Close()
		if e != nil {
			return e
		}
		if ce != nil {
			return ce
		}
	}
	for name := range allowed {
		if !seen[name] {
			return fmt.Errorf("missing binary %s", name)
		}
	}
	return nil
}
