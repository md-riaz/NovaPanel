package verbs

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"novapanel/internal/agent"
	"novapanel/internal/audit"
	"novapanel/internal/exec"
	"novapanel/internal/jobs"
	"novapanel/internal/rpc"
	"novapanel/internal/store"
	"novapanel/internal/update"
)

func TestUpdateCheckAuthorization(t *testing.T) {
	a := agent.New()
	a.Cfg.UpdateManifestURL = "http://invalid.example/manifest.json"
	s := rpc.NewServer(a)
	admin := rpc.WithCaller(context.Background(), rpc.Caller{Kind: "user", Role: "admin", Session: "admin-session", UserID: "admin"})
	got := s.Dispatch(admin, rpc.Request{Verb: "update.check", Args: json.RawMessage(`{}`)})
	if got.Code != "invalid_argument" {
		t.Fatalf("authorized admin should reach manifest URL validation: %+v", got)
	}
	token := rpc.WithCaller(context.Background(), rpc.Caller{Kind: "token", Role: "token", Session: "token-id", Scopes: []string{"system:read"}})
	got = s.Dispatch(token, rpc.Request{Verb: "update.check", Args: json.RawMessage(`{}`)})
	if got.Code != "invalid_argument" {
		t.Fatalf("scoped token should reach manifest URL validation: %+v", got)
	}
	noScope := rpc.WithCaller(context.Background(), rpc.Caller{Kind: "token", Role: "token", Session: "token-id"})
	got = s.Dispatch(noScope, rpc.Request{Verb: "update.check", Args: json.RawMessage(`{}`)})
	if got.Code != "forbidden" {
		t.Fatalf("unscoped token accepted: %+v", got)
	}
}

func TestUpdateApplyExecResultShape(t *testing.T) {
	oldKey, oldClient, oldArtifactClient, oldVersion, oldHooks := update.PublicKeyHex, updateManifestClient, updateArtifactClient, updateInstalledVersion, updateApplyHooks
	defer func() {
		update.PublicKeyHex, updateManifestClient, updateArtifactClient, updateInstalledVersion, updateApplyHooks = oldKey, oldClient, oldArtifactClient, oldVersion, oldHooks
	}()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	update.PublicKeyHex = hex.EncodeToString(pub)
	updateInstalledVersion = "1.0.0"
	var raw []byte
	var sig string
	archive := updateTestArchive(t)
	digest := sha256.Sum256(archive)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_, _ = w.Write(raw)
		case "/manifest.json.sig":
			_, _ = w.Write([]byte(sig))
		case "/artifact.tar":
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	updateManifestClient = srv.Client()
	updateArtifactClient = srv.Client()
	updateApplyHooks = func(*agent.Agent) (func(context.Context) error, func(context.Context) error) {
		return func(context.Context) error { return nil }, func(context.Context) error { return nil }
	}
	raw = []byte(fmt.Sprintf(`{"version":"1.1.0","artifacts":[{"os":%q,"arch":%q,"filename":"release.tar","sha256":%q,"size":%d,"url":%q}]}`, runtime.GOOS, runtime.GOARCH, hex.EncodeToString(digest[:]), len(archive), srv.URL+"/artifact.tar"))
	sig = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, raw))
	base := t.TempDir()
	prior := filepath.Join(base, "1.0.0")
	if err := os.Mkdir(prior, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(prior, filepath.Join(base, "current")); err != nil {
		t.Fatal(err)
	}
	a := agent.New()
	a.Cfg.UpdateDir = base
	a.Exec = testUpdateRunner{}
	args, err := json.Marshal(updateJobArgs{From: "1.0.0", To: "1.1.0", Manifest: raw, Signature: sig})
	if err != nil {
		t.Fatal(err)
	}
	j := &jobs.Job{ObjectKey: "system", Args: args}
	if err := updateApplyExec(context.Background(), a, j); err != nil {
		t.Fatal(err)
	}
	var result struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := json.Unmarshal(j.Result, &result); err != nil {
		t.Fatal(err)
	}
	if result.From != "1.0.0" || result.To != "1.1.0" {
		t.Fatalf("unexpected result: %s", j.Result)
	}
}

type captureUpdateRunner struct{ args []string }

func (r *captureUpdateRunner) Run(_ context.Context, _ string, args []string, _ exec.RunOpts) ([]byte, []byte, int, error) {
	r.args = append([]string(nil), args...)
	return nil, nil, 0, nil
}

func TestUpdateRestartTargetsBothUnitsWithoutBlocking(t *testing.T) {
	runner := &captureUpdateRunner{}
	restart, _ := updateHooks(&agent.Agent{Exec: runner})
	if err := restart(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"restart", "--no-block", "novapanel-agent.service", "novapanel-web.service"}
	if !reflect.DeepEqual(runner.args, want) {
		t.Fatalf("restart args=%v want=%v", runner.args, want)
	}
}

func TestStartUpdateRecoveryClearsJournal(t *testing.T) {
	oldHooks := updateRecoveryHooks
	defer func() { updateRecoveryHooks = oldHooks }()
	updateRecoveryHooks = func(*agent.Agent) (func(context.Context) error, func(context.Context) error) {
		return func(context.Context) error { return nil }, func(context.Context) error { return nil }
	}
	base := t.TempDir()
	prior := filepath.Join(base, "1.0.0")
	target := filepath.Join(base, "1.1.0")
	for _, dir := range []string{prior, target} {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, filepath.Join(base, "current")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, ".update-state"), []byte(prior+"\n1.1.0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a := agent.New()
	a.Cfg.UpdateDir = base
	a.Exec = testUpdateRunner{}
	stop := StartUpdateRecovery(context.Background(), a, nil)
	stop()
	pending, err := update.HasRecoveryState(base)
	if err != nil || pending {
		t.Fatalf("update journal remains pending=%t err=%v", pending, err)
	}
	current, err := update.CurrentVersion(base)
	if err != nil || current != "1.1.0" {
		t.Fatalf("current version=%q err=%v", current, err)
	}
}

type testUpdateRunner struct{}

func (testUpdateRunner) Run(context.Context, string, []string, exec.RunOpts) ([]byte, []byte, int, error) {
	return nil, nil, 0, nil
}

func updateTestArchive(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, name := range []string{"panel-agent", "panel-web", "novapanelctl"} {
		data := []byte("binary")
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestUpdateCheckManifests(t *testing.T) {
	oldKey, oldClient, oldVersion := update.PublicKeyHex, updateManifestClient, updateInstalledVersion
	defer func() {
		update.PublicKeyHex = oldKey
		updateManifestClient = oldClient
		updateInstalledVersion = oldVersion
	}()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	update.PublicKeyHex = hex.EncodeToString(pub)
	updateInstalledVersion = "1.2.3"
	var raw []byte
	var signature string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sig") {
			_, _ = w.Write([]byte(signature))
			return
		}
		_, _ = w.Write(raw)
	}))
	defer srv.Close()
	updateManifestClient = srv.Client()
	makeManifest := func(v string) {
		raw = []byte(fmt.Sprintf(`{"version":%q,"security_fix":true,"notes":"release","artifacts":[{"os":%q,"arch":%q,"filename":"release.tar","sha256":%q,"size":1,"url":"https://example.test/release.tar"}]}`, v, runtime.GOOS, runtime.GOARCH, strings.Repeat("a", 64)))
		signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, raw))
	}
	a := agent.New()
	a.Cfg.UpdateManifestURL = srv.URL + "/manifest.json"
	makeManifest("1.2.4")
	data, err := updateCheck(context.Background(), a, &updateArgs{})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(data)
	if !strings.Contains(string(encoded), `"current"`) || !strings.Contains(string(encoded), `"latest":"1.2.4"`) {
		t.Fatalf("unexpected reply: %s", encoded)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log, err := audit.Open(st, filepath.Join(t.TempDir(), "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	a.Store, a.Audit = st, log
	server := rpc.NewServer(a)
	server.ConfigureJobs()
	caller := rpc.RootCaller(0)
	scheduled := server.Dispatch(rpc.WithCaller(context.Background(), caller), rpc.Request{Verb: "schedule.set", Args: json.RawMessage(`{"verb":"update.check","args":{},"cron":"daily"}`)})
	if !scheduled.OK {
		t.Fatalf("schedule.set update.check: %+v", scheduled)
	}
	scheduledJob := &jobs.Job{Verb: "update.check", Args: []byte(`{}`), ObjectKey: "system", Role: "admin", CreatedBy: "admin-session"}
	if err := server.ExecuteJob(context.Background(), scheduledJob); err != nil {
		t.Fatalf("scheduled update.check: %v", err)
	}
	if !bytes.Contains(scheduledJob.Result, []byte(`"latest":"1.2.4"`)) {
		t.Fatalf("scheduled result: %s", scheduledJob.Result)
	}
	signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte("tampered")))
	_, err = updateCheck(context.Background(), a, &updateArgs{})
	var coded *rpc.CodedError
	if !errors.As(err, &coded) || coded.Code != "invalid_argument" {
		t.Fatalf("invalid signature: %v", err)
	}
	makeManifest("1.2.3")
	_, err = updateCheck(context.Background(), a, &updateArgs{})
	if !errors.As(err, &coded) || coded.Code != "precondition_failed" {
		t.Fatalf("older release: %v", err)
	}
}

func TestUpdateApplyRequiresOwnerMFA(t *testing.T) {
	a := agent.New()
	a.Cfg.UpdateManifestURL = "http://invalid.example/manifest.json"
	a.Jobs = jobs.NewQueue(nil, nil, nil)
	s := rpc.NewServer(a)
	for _, tc := range []struct {
		name   string
		caller rpc.Caller
		want   string
	}{{"admin", rpc.Caller{Kind: "user", Role: "admin", Session: "admin", UserID: "u", MFAat: time.Now().UnixMilli()}, "forbidden"}, {"owner-no-mfa", rpc.Caller{Kind: "user", Role: "owner", Session: "owner", UserID: "u"}, "forbidden"}, {"owner-mfa", rpc.Caller{Kind: "user", Role: "owner", Session: "owner", UserID: "u", MFAat: time.Now().UnixMilli()}, "invalid_argument"}} {
		t.Run(tc.name, func(t *testing.T) {
			got := s.Dispatch(rpc.WithCaller(context.Background(), tc.caller), rpc.Request{Verb: "update.apply", Args: json.RawMessage(`{}`)})
			if got.Code != tc.want {
				t.Fatalf("got %s want %s: %+v", got.Code, tc.want, got)
			}
		})
	}
}
