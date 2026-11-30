package update

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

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
	if !validVersion(m.Version) {
		return nil, rpcerr.Errf("invalid_argument", "invalid update version")
	}
	for _, a := range m.Artifacts {
		if a.OS == runtime.GOOS && a.Arch == runtime.GOARCH {
			u, e := url.Parse(a.URL)
			if e != nil || u.Scheme != "https" || u.Host == "" || a.Size <= 0 || len(a.SHA256) != 64 {
				return nil, rpcerr.Errf("invalid_argument", "invalid update artifact")
			}
			if _, e = hex.DecodeString(a.SHA256); e != nil {
				return nil, rpcerr.Errf("invalid_argument", "invalid update artifact")
			}
			m.Artifact = a
			return &m, nil
		}
	}
	return nil, rpcerr.Errf("unsupported", "no update for this platform")
}

func Fetch(ctx context.Context, manifestURL string, client *http.Client) ([]byte, string, error) {
	u, err := url.Parse(manifestURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, "", rpcerr.Errf("invalid_argument", "invalid manifest URL")
	}
	if client == nil {
		client = http.DefaultClient
	}
	get := func(target string) ([]byte, error) {
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if e != nil {
			return nil, e
		}
		resp, e := client.Do(req)
		if e != nil {
			return nil, e
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("update server returned %s", resp.Status)
		}
		return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	}
	manifest, err := get(manifestURL)
	if err != nil {
		return nil, "", err
	}
	sigURL := *u
	sigURL.Path += ".sig"
	sig, err := get(sigURL.String())
	return manifest, string(sig), err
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
	if installed != "dev" && validVersion(installed) && compare(m.Version, installed) <= 0 {
		return nil, rpcerr.Errf("precondition_failed", "update is not newer than installed version")
	}
	return m, nil
}
func validVersion(v string) bool {
	x := semver.FindStringSubmatch(v)
	if x == nil {
		return false
	}
	if strings.Contains(v, "+") {
		meta := strings.SplitN(v, "+", 2)[1]
		for _, p := range strings.Split(meta, ".") {
			if p == "" {
				return false
			}
		}
	}
	if x[4] != "" {
		for _, p := range strings.Split(x[4], ".") {
			if p == "" {
				return false
			}
			if len(p) > 1 && p[0] == '0' && digits(p) {
				return false
			}
		}
	}
	return true
}
func prerelease(v string) bool { x := semver.FindStringSubmatch(v); return x == nil || x[4] != "" }
func compare(a, b string) int {
	x, y := semver.FindStringSubmatch(a), semver.FindStringSubmatch(b)
	for i := 1; i <= 3; i++ {
		if cmpNumeric(x[i], y[i]) < 0 {
			return -1
		}
		if cmpNumeric(x[i], y[i]) > 0 {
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
	xp, yp := strings.Split(x[4], "."), strings.Split(y[4], ".")
	for i := 0; i < len(xp) && i < len(yp); i++ {
		if xp[i] == yp[i] {
			continue
		}
		xd, yd := digits(xp[i]), digits(yp[i])
		switch {
		case xd && yd:
			return cmpNumeric(xp[i], yp[i])
		case xd:
			return -1
		case yd:
			return 1
		case xp[i] < yp[i]:
			return -1
		default:
			return 1
		}
	}
	if len(xp) < len(yp) {
		return -1
	}
	if len(xp) > len(yp) {
		return 1
	}
	return 0
}
func cmpNumeric(a, b string) int {
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return strings.Compare(a, b)
}
func digits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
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
		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("non-regular archive entry")
		}
		if seen[base] {
			return fmt.Errorf("duplicate archive entry")
		}
		seen[base] = true
		dst := filepath.Join(dir, base)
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

func unpackDownloaded(r io.Reader, dir string, a Artifact) error {
	return Unpack(io.LimitReader(r, a.Size+1), dir, a)
}

// Apply downloads the signed artifact, stages it, and commits by atomically replacing current.
func Apply(ctx context.Context, base string, m *Manifest, client *http.Client, restart func(context.Context) error, health func(context.Context) error) error {
	if m == nil || m.Version == "" || m.Artifact.URL == "" {
		return rpcerr.Errf("invalid_argument", "incomplete update manifest")
	}
	u, err := url.Parse(m.Artifact.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || m.Artifact.Size <= 0 || len(m.Artifact.SHA256) != 64 {
		return rpcerr.Errf("invalid_argument", "invalid update artifact")
	}
	if _, err = hex.DecodeString(m.Artifact.SHA256); err != nil {
		return rpcerr.Errf("invalid_argument", "invalid update artifact")
	}
	if client == nil {
		client = http.DefaultClient
	}
	base, err = filepath.Abs(base)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.Artifact.URL, nil)
	if err != nil {
		return rpcerr.Errf("invalid_argument", "invalid artifact URL")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("update download returned %s", resp.Status)
	}
	if err = os.MkdirAll(base, 0755); err != nil {
		return err
	}
	current := filepath.Join(base, "current")
	_, err = os.Readlink(current)
	if err != nil {
		return rpcerr.Errf("precondition_failed", "no current version to roll back to")
	}
	resolved, err := filepath.EvalSymlinks(current)
	if err != nil {
		return err
	}
	if !within(base, resolved) {
		return rpcerr.Errf("precondition_failed", "current update target is outside install directory")
	}
	if st, e := os.Stat(resolved); e != nil || !st.IsDir() {
		return rpcerr.Errf("precondition_failed", "current update target is not a directory")
	}
	prior := resolved
	staging, err := os.MkdirTemp(base, ".update-stage-")
	if err != nil {
		return err
	}
	defer func() {
		if staging != "" {
			_ = os.RemoveAll(staging)
		}
	}()
	if err = unpackDownloaded(resp.Body, staging, m.Artifact); err != nil {
		return err
	}
	versionDir := filepath.Join(base, m.Version)
	if _, err = os.Lstat(versionDir); err == nil {
		return rpcerr.Errf("conflict", "version directory already exists")
	} else if !os.IsNotExist(err) {
		return err
	}
	if err = writeJournal(base, prior, m.Version); err != nil {
		return err
	}
	if err = os.Rename(staging, versionDir); err != nil {
		return err
	}
	staging = ""
	if err = swap(current, versionDir); err != nil {
		return err
	}
	if err = restart(ctx); err == nil {
		err = health(ctx)
	}
	if err != nil {
		rollbackErr := swap(current, prior)
		restartErr := restart(ctx)
		return errors.Join(err, rollbackErr, restartErr)
	}
	return os.Remove(filepath.Join(base, ".update-state"))
}

// Recover completes health validation for a swapped update, or restores the retained version.
func Recover(ctx context.Context, base string, restart func(context.Context) error, health func(context.Context) error) error {
	base, err := filepath.Abs(base)
	if err != nil {
		return err
	}
	prior, target, err := readJournal(base)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if target == "" || filepath.Base(target) != target || !validVersion(target) {
		return fmt.Errorf("invalid update recovery target")
	}
	if prior != "" && !within(base, prior) {
		return fmt.Errorf("invalid update recovery previous target")
	}
	if prior != "" {
		resolvedPrior, e := filepath.EvalSymlinks(prior)
		if e != nil || !within(base, resolvedPrior) {
			return fmt.Errorf("invalid update recovery previous target")
		}
		st, e := os.Stat(resolvedPrior)
		if e != nil || !st.IsDir() {
			return fmt.Errorf("invalid update recovery previous target")
		}
		prior = resolvedPrior
	}
	current := filepath.Join(base, "current")
	resolved, e := filepath.EvalSymlinks(current)
	if e != nil && !os.IsNotExist(e) {
		return e
	}
	targetPath := filepath.Join(base, target)
	if e == nil {
		st, se := os.Stat(resolved)
		if se != nil || !st.IsDir() {
			return fmt.Errorf("invalid update recovery current target")
		}
	}
	if e != nil || resolved != targetPath && resolved != prior {
		if prior == "" {
			return fmt.Errorf("unexpected update recovery target")
		}
		if e = swap(current, prior); e != nil {
			return e
		}
		resolved = prior
	}
	err = health(ctx)
	if err != nil {
		if prior != "" {
			if e := swap(current, prior); e != nil {
				return errors.Join(err, e)
			}
		} else {
			return err
		}
		if e := restart(ctx); e != nil {
			return errors.Join(err, e)
		}
		if e := health(ctx); e != nil {
			return errors.Join(err, e)
		}
	} else if resolved != targetPath {
		if e := os.RemoveAll(targetPath); e != nil {
			return e
		}
	}
	return os.Remove(filepath.Join(base, ".update-state"))
}

func HasRecoveryState(base string) (bool, error) {
	_, err := os.Lstat(filepath.Join(base, ".update-state"))
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

// Bootstrap migrates legacy binaries into the initial immutable release directory.
func Bootstrap(base, initial string, binaries map[string]string) error {
	if !validVersion(initial) || len(binaries) != 3 {
		return rpcerr.Errf("invalid_argument", "invalid initial update release")
	}
	base, err := filepath.Abs(base)
	if err != nil {
		return err
	}
	if _, err = os.Lstat(filepath.Join(base, "current")); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	if err = os.MkdirAll(base, 0755); err != nil {
		return err
	}
	dir := filepath.Join(base, initial)
	contents := make(map[string][]byte, 3)
	for _, name := range []string{"panel-agent", "panel-web", "novapanelctl"} {
		src, e := os.ReadFile(binaries[name])
		if e != nil {
			return e
		}
		contents[name] = src
	}
	if entries, e := os.ReadDir(dir); e == nil {
		if len(entries) != len(contents) {
			return rpcerr.Errf("conflict", "initial update release already exists")
		}
		for _, entry := range entries {
			want, ok := contents[entry.Name()]
			if !ok || !entry.Type().IsRegular() {
				return rpcerr.Errf("conflict", "initial update release already exists")
			}
			got, readErr := os.ReadFile(filepath.Join(dir, entry.Name()))
			if readErr != nil || !bytes.Equal(got, want) {
				return rpcerr.Errf("conflict", "initial update release already exists")
			}
		}
		return swap(filepath.Join(base, "current"), dir)
	} else if !os.IsNotExist(e) {
		return e
	}
	tmp, err := os.MkdirTemp(base, ".bootstrap-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for name, src := range contents {
		if err = os.WriteFile(filepath.Join(tmp, name), src, 0755); err != nil {
			return err
		}
	}
	if err = os.Rename(tmp, dir); err != nil {
		return err
	}
	if err = swap(filepath.Join(base, "current"), dir); err != nil {
		return err
	}
	return nil
}

func CurrentVersion(base string, fallback ...string) (string, error) {
	base, err := filepath.Abs(base)
	if err != nil {
		return "", err
	}
	current := filepath.Join(base, "current")
	if _, e := os.Lstat(current); os.IsNotExist(e) && len(fallback) > 0 && validVersion(fallback[0]) {
		return fallback[0], nil
	} else if e != nil {
		return "", e
	}
	resolved, err := filepath.EvalSymlinks(current)
	if err != nil {
		return "", err
	}
	if !within(base, resolved) {
		return "", rpcerr.Errf("precondition_failed", "current update target is outside install directory")
	}
	if st, e := os.Stat(resolved); e != nil || !st.IsDir() {
		return "", rpcerr.Errf("precondition_failed", "current update target is not a directory")
	}
	return filepath.Base(resolved), nil
}

func writeJournal(base, prior, target string) error {
	state := filepath.Join(base, ".update-state")
	if _, e := os.Lstat(state); e == nil {
		return rpcerr.Errf("conflict", "update recovery is pending")
	} else if !os.IsNotExist(e) {
		return e
	}
	f, e := os.CreateTemp(base, ".update-state-")
	if e != nil {
		return e
	}
	name := f.Name()
	defer os.Remove(name)
	if e = f.Chmod(0600); e != nil {
		_ = f.Close()
		return e
	}
	_, e = fmt.Fprintf(f, "%s\n%s\n", prior, target)
	if e = errors.Join(e, f.Sync(), f.Close()); e != nil {
		return e
	}
	return os.Rename(name, state)
}
func readJournal(base string) (string, string, error) {
	b, e := os.ReadFile(filepath.Join(base, ".update-state"))
	if e != nil {
		return "", "", e
	}
	x := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(x) != 2 {
		return "", "", fmt.Errorf("invalid update recovery state")
	}
	return x[0], x[1], nil
}
func swap(link, target string) error {
	tmp := link + ".new"
	_ = os.Remove(tmp)
	if e := os.Symlink(target, tmp); e != nil {
		return e
	}
	return os.Rename(tmp, link)
}
func within(base, target string) bool {
	b, e := filepath.Abs(base)
	if e != nil {
		return false
	}
	t, e := filepath.Abs(target)
	if e != nil {
		return false
	}
	rel, e := filepath.Rel(b, t)
	return e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// HealthPing retries the agent ping until deadline.
func HealthPing(ctx context.Context, ping func(context.Context) error, deadline time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	for {
		if err := ping(ctx); err == nil {
			return nil
		}
		timer := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
