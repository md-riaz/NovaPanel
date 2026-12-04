package verbs_test

import (
	"context"
	"encoding/json"
	"fmt"
	"novapanel/internal/rpc"
	"novapanel/internal/store"
	"strings"
	"testing"
)

func TestTokenVerifyRequiresWebPeerAndActiveBearer(t *testing.T) {
	s, clock, call := sessionHarness(t)
	ctx := context.Background()
	u, err := s.Agent.Store.UserByName(ctx, "reader")
	if err != nil {
		t.Fatal(err)
	}
	var audits []rpc.AuditEvent
	s.DurableAudit = func(event rpc.AuditEvent) error {
		audits = append(audits, event)
		return nil
	}
	owner := rpc.Caller{Kind: "user", Role: "admin", UserID: u.ID, Session: "test-session", Peer: s.WebUID, MFAat: clock.now}
	expires := clock.now + 1
	pat := sessionData(t, s.Dispatch(rpc.WithCaller(ctx, owner), rpc.Request{
		Verb: "tokens.create",
		Args: json.RawMessage(fmt.Sprintf(`{"name":"ci","scopes":["deploy"],"automation":true,"expires":%d}`, expires)),
	}))["token"].(string)
	tid := strings.Split(pat, "_")[1]
	args := func(credential string) string {
		body, err := json.Marshal(map[string]string{"token": credential})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	for _, peer := range []uint32{0, s.WebUID + 1} {
		r := s.Dispatch(rpc.WithCaller(ctx, rpc.RootCaller(peer)), rpc.Request{Verb: "tokens.verify", Args: json.RawMessage(args(pat))})
		if r.Code != "forbidden" {
			t.Fatalf("peer %d returned %q", peer, r.Code)
		}
	}
	verify := func(credential string) rpc.Reply { return call("tokens.verify", "", args(credential)) }
	got := sessionData(t, verify(pat))
	if len(got) != 3 || got["token_id"] != tid || got["automation"] != true || fmt.Sprint(got["scopes"]) != "[deploy]" {
		t.Fatal("unexpected token metadata")
	}
	if r := call("tokens.verify", pat, args(pat)); r.Code != "forbidden" {
		t.Fatalf("verify reachable by bearer as RPC session: code %q", r.Code)
	}
	anon := sessionData(t, call("session.start", "", `{}`))["session"].(string)
	for _, invalid := range []string{"", anon, "npat_" + tid + "_" + strings.Repeat("0", 64)} {
		if r := verify(invalid); r.Code != "unauthenticated" || r.Data != nil {
			t.Fatalf("invalid credential returned %q", r.Code)
		}
	}
	clock.now = expires
	if r := verify(pat); r.Code != "unauthenticated" {
		t.Fatalf("expired token returned %q", r.Code)
	}
	clock.now--
	sessionData(t, s.Dispatch(rpc.WithCaller(ctx, owner), rpc.Request{Verb: "tokens.revoke", Args: json.RawMessage(`{"token_id":"` + tid + `"}`)}))
	if r := verify(pat); r.Code != "unauthenticated" {
		t.Fatalf("revoked token returned %q", r.Code)
	}
	encoded, err := json.Marshal(audits)
	if err != nil || strings.Contains(string(encoded), pat) || strings.Contains(string(encoded), strings.Split(pat, "_")[2]) {
		t.Fatal("token leaked to audit")
	}
}

func TestUserManagementCanonicalLifecycle(t *testing.T) {
	s, c, call := sessionHarness(t)
	root := func(verb, args string) rpc.Reply {
		caller := rpc.RootCaller(0)
		caller.MFAat = c.now
		return s.Dispatch(rpc.WithCaller(context.Background(), caller), rpc.Request{ID: sessionID(t), Verb: verb, Args: json.RawMessage(args)})
	}
	created := sessionData(t, root("user.create", `{"username":"operator","email":"op@example.test","role":"admin","password":"initial password"}`))
	uid := created["user_id"].(string)
	args := func(m map[string]any) string { m["user_id"] = uid; b, _ := json.Marshal(m); return string(b) }
	anon := sessionData(t, call("session.start", "", `{}`))["session"].(string)
	token := sessionData(t, call("session.login", anon, `{"user":"operator","password":"initial password"}`))["session"].(string)
	if r := call("user.create", token, `{"username":"bad","email":"bad@example.test","role":"owner","password":"password"}`); r.Code != "forbidden" {
		t.Fatalf("admin write %+v", r)
	}
	list := sessionData(t, call("user.list", token, `{}`))
	b, _ := json.Marshal(list)
	for _, v := range []string{"pw_phc", "totp_", "created", "initial password"} {
		if strings.Contains(string(b), v) {
			t.Fatalf("projection %s", b)
		}
	}
	sessionData(t, root("user.update", args(map[string]any{"role": "read_only", "email": "new@example.test"})))
	if r := call("session.whoami", token, `{}`); r.Code != "unauthenticated" {
		t.Fatalf("role old token %+v", r)
	}
	sessionData(t, root("user.set_password", args(map[string]any{"password": "new password"})))
	anon = sessionData(t, call("session.start", "", `{}`))["session"].(string)
	token = sessionData(t, call("session.login", anon, `{"user":"operator","password":"new password"}`))["session"].(string)
	sessionData(t, root("user.delete", args(map[string]any{})))
	if r := call("session.whoami", token, `{}`); r.Code != "unauthenticated" {
		t.Fatalf("delete old token %+v", r)
	}
	if r := root("user.delete", args(map[string]any{})); r.Code != "not_found" {
		t.Fatalf("missing %+v", r)
	}
	for _, a := range []string{`{"username":"x","email":"bad","role":"admin","password":"p"}`, `{"username":"x","email":"x@example.test","role":"root","password":"p"}`, `{"username":"x","email":"x@example.test","role":"admin","password":""}`} {
		if r := root("user.create", a); r.Code != "invalid_argument" {
			t.Fatalf("validation %+v", r)
		}
	}
}
func TestTokenManagementExplicitMetadataAndScopes(t *testing.T) {
	s, c, call := sessionHarness(t)
	ctx := context.Background()
	u, _ := s.Agent.Store.UserByName(ctx, "reader")
	role := "admin"
	if e := s.Agent.Store.UpdateUser(ctx, u.ID, store.UserPatch{Role: &role}); e != nil {
		t.Fatal(e)
	}
	anon := sessionData(t, call("session.start", "", `{}`))["session"].(string)
	token := sessionData(t, call("session.login", anon, `{"user":"reader","password":"correct password"}`))["session"].(string)
	args := `{"name":"monitor","scopes":["system:read"],"automation":true}`
	if r := call("tokens.create", token, args); r.Code != "forbidden" {
		t.Fatalf("no stepup %+v", r)
	}
	// A persisted session with fresh MFA isolates token issuance from the separately tested MFA lifecycle.
	row, _ := s.Agent.Store.GetSession(ctx, strings.Split(token, "_")[1])
	_ = row
	stepped := rpc.Caller{Kind: "user", Role: "admin", UserID: u.ID, Session: "test-session", Peer: 1001, MFAat: c.now}
	create := func(args string) rpc.Reply {
		return s.Dispatch(rpc.WithCaller(ctx, stepped), rpc.Request{ID: sessionID(t), Verb: "tokens.create", Args: json.RawMessage(args)})
	}
	pat := sessionData(t, create(args))["token"].(string)
	if !strings.HasPrefix(pat, "npat_") {
		t.Fatal("format")
	}
	resolved, e := s.Sessions.Resolve(ctx, pat)
	if e != nil || !resolved.Automation || resolved.UserID != "" || resolved.Role != "" {
		t.Fatalf("caller %+v %v", resolved, e)
	}
	list := sessionData(t, call("tokens.list", token, `{}`))
	b, _ := json.Marshal(list)
	for _, v := range []string{pat, "secret_phc", "created_by", "user_id"} {
		if strings.Contains(string(b), v) {
			t.Fatalf("projection %s", b)
		}
	}
	tid := strings.Split(pat, "_")[1]
	rowToken, e := s.Agent.Store.GetAPIToken(ctx, tid)
	if e != nil || rowToken.CreatedBy != u.ID || rowToken.SecretPHC == pat {
		t.Fatalf("metadata %+v %v", rowToken, e)
	}
	sessionData(t, call("tokens.revoke", token, `{"token_id":"`+tid+`"}`))
	if _, e = s.Sessions.Resolve(ctx, pat); e == nil {
		t.Fatal("revoked resolves")
	}
	for _, a := range []string{`{"name":"x","scopes":["*"]}`, `{"name":"x","scopes":["unknown:write"]}`, `{"name":"x","scopes":[],"expires":1}`} {
		if r := create(a); r.Code != "invalid_argument" {
			t.Fatalf("invalid token %+v", r)
		}
	}
}
