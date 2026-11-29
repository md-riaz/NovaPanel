package verbs

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"novapanel/internal/agent"
	"novapanel/internal/jobs"
	"novapanel/internal/rpc"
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
