package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	apidoc "novapanel/docs/api"
	"novapanel/internal/agent"
	"novapanel/internal/audit"
	"novapanel/internal/auth"
	"novapanel/internal/jobs"
	"novapanel/internal/rpc"
	"novapanel/internal/secret"
	"novapanel/internal/store"
	_ "novapanel/internal/verbs"
)

const (
	restID   = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	restID2  = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	restKey  = "962775f0-35aa-4770-8ac3-f0760dfd5105"
	restSite = `{"type":"static","name":"example","primary_domain":"example.test"}`
)

func restRequest(h http.Handler, method, path, bearer, key, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: CookieName, Value: "browser-session"})
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func fixturePAT(id string) string { return "npat_" + id + "_" + strings.Repeat("a", 64) }

func restHandler(t *testing.T, options Options) http.Handler {
	t.Helper()
	options.Origin = "https://panel.example"
	h, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func checkREST(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if w.Code != status || !json.Valid(w.Body.Bytes()) || w.Header().Get("Content-Type") != "application/json" ||
		w.Header().Get("Cache-Control") != "no-store" || (code != "" && !strings.Contains(w.Body.String(), `"code":"`+code+`"`)) {
		t.Fatalf("HTTP %d %v %s, want %d %s", w.Code, w.Header(), w.Body.String(), status, code)
	}
}

func TestRESTOpenAPI31AndBindings(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromData(apidoc.OpenAPI)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restBindings(doc, restRoutes); err != nil {
		t.Fatal(err)
	}
	for _, rt := range restRoutes {
		v, ok := rpc.Registry[rt.verb]
		if !ok || v.Internal || v.Public || v.Scope == "" || v.Slow != (rt.method != "GET") {
			t.Fatalf("wrong agent binding for %s", rt.verb)
		}
	}
	routes := append([]route(nil), restRoutes...)
	routes[0].auth = ""
	if _, err := restBindings(doc, routes); err == nil {
		t.Fatal("allowed a route with no auth marker")
	}
	if _, err := restBindings(doc, restRoutes[1:]); err == nil {
		t.Fatal("allowed a documented operation without a handler")
	}
	// OpenAPI 3.1 uses a JSON Schema type union for a nullable PHP version.
	schema := doc.Components.Schemas["Site"].Value.Properties["php_version"].Value
	opts := openapi3.EnableJSONSchema2020()
	if schema.VisitJSON(nil, opts) != nil || schema.VisitJSON("8.3", opts) != nil || schema.VisitJSON(8, opts) == nil {
		t.Fatal("validator did not enforce the OpenAPI 3.1 type union")
	}
}

type restFixture struct {
	calls []string
	run   func(verb string, args any, session, key string) (rpc.Reply, error)
}

func (*restFixture) Close() error { return nil }
func (f *restFixture) Call(ctx context.Context, verb string, args any, session string) (rpc.Reply, error) {
	return f.CallWithIdempotency(ctx, verb, args, session, "")
}
func (f *restFixture) CallWithIdempotency(_ context.Context, verb string, args any, session, key string) (rpc.Reply, error) {
	f.calls = append(f.calls, verb)
	return f.run(verb, args, session, key)
}

func TestRESTValidationAndFixedProjection(t *testing.T) {
	pat := fixturePAT(restID)
	f := &restFixture{}
	f.run = func(verb string, args any, session, key string) (rpc.Reply, error) {
		if verb == "tokens.verify" {
			if session != "" || key != "" || args.(map[string]string)["token"] != pat {
				t.Fatal("incorrect token verification transport")
			}
			return rpc.OK(map[string]any{"token_id": restID}), nil
		}
		if session != pat {
			t.Fatal("original bearer not presented to the resource RPC")
		}
		switch verb {
		case "site.update":
			actual, _ := json.Marshal(args)
			if key != restKey || string(actual) != `{"maintenance":false,"site_id":"`+restID+`"}` {
				t.Fatalf("PATCH sent %s", actual)
			}
			return rpc.OK(map[string]any{"job": store.Job{ID: restID, Verb: verb, State: "queued"}}), nil
		case "site.delete":
			actual, _ := json.Marshal(args)
			if key != restKey || string(actual) != `{"purge_databases":true,"site_id":"`+restID+`"}` {
				t.Fatalf("DELETE sent %s", actual)
			}
			return rpc.OK(map[string]any{"job": store.Job{ID: restID, Verb: verb, State: "queued"}}), nil
		case "job.list":
			actual, _ := json.Marshal(args)
			if key != "" || string(actual) != `{"before":"`+restID+`","limit":1,"state":"done"}` {
				t.Fatalf("GET jobs sent %s", actual)
			}
			return rpc.OK(map[string]any{"jobs": []store.Job{{ID: restID2, Verb: "site.create", State: "done", ObjectKey: "private"}}, "next": restID2}), nil
		default:
			t.Fatalf("unexpected RPC %s", verb)
			return rpc.Reply{}, nil
		}
	}
	h := restHandler(t, Options{RateLimitBurst: 100, Dial: func() (RPCClient, error) { return f, nil }})
	for _, tc := range []struct{ method, path, key, body string }{
		{"POST", "/v1/sites", "", restSite},
		{"POST", "/v1/sites", "bad-uuid", restSite},
		{"POST", "/v1/sites", restKey, `{"type":"wordpress","primary_domain":"example.test"}`},
		{"POST", "/v1/sites", restKey, `{"type":"static","primary_domain":"a.test","php_version":"8.3"}`},
		{"POST", "/v1/sites", restKey, `{"type":"static","primary_domain":"a.test","site_id":"` + restID + `"}`},
		{"POST", "/v1/sites", restKey, `{"type":"static","type":"php","primary_domain":"a.test"}`},
		{"POST", "/v1/sites", restKey, restSite + "{}"},
		{"PATCH", "/v1/sites/" + restID, restKey, `{"site_id":"` + restID2 + `","maintenance":false}`},
		{"PATCH", "/v1/sites/" + restID, restKey, `{"maintenance":null}`},
		{"PATCH", "/v1/sites/" + restID, restKey, `{"redirects":[]}`},
		{"DELETE", "/v1/sites/" + restID, "", ""},
		{"GET", "/v1/jobs/no-id", "", ""},
		{"GET", "/v1/jobs?limit=201", "", ""},
		{"GET", "/v1/jobs?limit=1&limit=2", "", ""},
		{"GET", "/v1/jobs?page=2", "", ""},
		{"GET", "/v1/jobs?status=done", "", ""},
		{"GET", "/v1/sites", "", "{}"},
	} {
		before := len(f.calls)
		w := restRequest(h, tc.method, tc.path, pat, tc.key, tc.body)
		checkREST(t, w, 400, "bad_request")
		if len(f.calls) != before+1 || f.calls[before] != "tokens.verify" {
			t.Fatal("invalid request reached a resource RPC")
		}
	}
	checkREST(t, restRequest(h, "PATCH", "/v1/sites/"+restID, pat, strings.ToUpper(restKey), `{"site_id":"`+restID+`","maintenance":false}`), 202, "")
	checkREST(t, restRequest(h, "DELETE", "/v1/sites/"+restID, pat, restKey, `{"purge_files":false,"purge_databases":true}`), 202, "")
	w := restRequest(h, "GET", "/v1/jobs?status=succeeded&limit=1&before="+restID, pat, "", "")
	checkREST(t, w, 200, "")
	if got := w.Body.String(); !strings.Contains(got, `"status":"succeeded"`) || !strings.Contains(got, `"next":"`+restID2+`"`) ||
		strings.Contains(got, "total") || strings.Contains(got, "private") {
		t.Fatalf("unexpected job list %s", got)
	}
}

func TestRESTOnlyBearerAndSanitizedErrors(t *testing.T) {
	f := &restFixture{run: func(verb string, _ any, _, _ string) (rpc.Reply, error) {
		if verb == "tokens.verify" {
			return rpc.OK(map[string]string{"token_id": restID}), nil
		}
		return rpc.Reply{}, errors.New("private socket error " + fixturePAT(restID))
	}}
	var dials int
	h := restHandler(t, Options{Dial: func() (RPCClient, error) {
		dials++
		if dials == 1 {
			return nil, errors.New("private dial error")
		}
		return f, nil
	}})
	for _, path := range []string{"/v1/jobs/123/cancel", "/v1/tokens.verify", "/v1/webhooks/deploy/hook"} {
		checkREST(t, restRequest(h, "POST", path, fixturePAT(restID), restKey, ""), 404, "not_found")
	}
	checkREST(t, restRequest(h, "GET", "/v1/sites", "", "", ""), 401, "unauthenticated")
	checkREST(t, restRequest(h, "GET", "/v1/sites", "nps_session", "", ""), 401, "unauthenticated")
	if dials != 0 {
		t.Fatal("unauthenticated or deferred route reached the agent")
	}
	for range 2 {
		w := restRequest(h, "GET", "/v1/sites", fixturePAT(restID), "", "")
		checkREST(t, w, 503, "agent_unavailable")
		if strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), fixturePAT(restID)) {
			t.Fatal("agent error exposed private data")
		}
	}
}

func TestRESTBoundedRateLimits(t *testing.T) {
	now := time.Unix(100, 0)
	f := &restFixture{run: func(verb string, _ any, _, _ string) (rpc.Reply, error) {
		if verb == "tokens.verify" {
			return rpc.OK(map[string]string{"token_id": restID}), nil
		}
		return rpc.OK(map[string]any{"sites": []any{}}), nil
	}}
	h := restHandler(t, Options{Now: func() time.Time { return now }, RateLimitRPS: 1, RateLimitBurst: 1,
		Dial: func() (RPCClient, error) { return f, nil }})
	checkREST(t, restRequest(h, "GET", "/v1/sites", fixturePAT(restID), "", ""), 200, "")
	w := restRequest(h, "GET", "/v1/sites", fixturePAT(restID2), "", "")
	checkREST(t, w, 429, "rate_limited")
	if w.Header().Get("Retry-After") != "1" || fmt.Sprint(f.calls) != "[tokens.verify site.list tokens.verify]" {
		t.Fatal("bucket did not use the verified identity")
	}
	f.run = func(string, any, string, string) (rpc.Reply, error) {
		return rpc.Err("unauthenticated", "private"), nil
	}
	for i := 0; i < 3; i++ {
		pat := fixturePAT(fmt.Sprintf("01ARZ3NDEKTSV4RRFFQ69G5FA%d", i))
		w := restRequest(h, "GET", "/v1/sites", pat, "", "")
		if i < 2 {
			checkREST(t, w, 401, "unauthenticated")
		} else {
			checkREST(t, w, 429, "rate_limited")
		}
	}
	if len(f.calls) != 5 {
		t.Fatal("rotating unverified IDs bypassed the pre-authentication budget")
	}
	now = now.Add(time.Second)
	checkREST(t, restRequest(h, "GET", "/v1/sites", fixturePAT(restID), "", ""), 401, "unauthenticated")
}

func TestRESTAgentAuthorizationAndReplay(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	log, err := audit.Open(st, filepath.Join(t.TempDir(), "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	sealer, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	a := agent.New()
	a.Store, a.Audit, a.Secret = st, log, sealer
	a.Jobs = jobs.NewQueue(st, sealer, log)
	s := rpc.NewServer(a)
	s.WebUID = 4200
	if err = st.CreateUser(ctx, store.User{ID: restID, Username: "rest", Email: "rest@example.test", Role: "admin", PWPHC: "fixture"}); err != nil {
		t.Fatal(err)
	}
	phc := auth.Hash(strings.Repeat("a", 64))
	writer, reader := fixturePAT(restID), fixturePAT(restID2)
	for tokenID, scopes := range map[string][]string{restID: {"sites:write"}, restID2: {"sites:read", "system:read"}} {
		if err = st.CreateAPIToken(ctx, store.APIToken{ID: tokenID, Name: tokenID, SecretPHC: phc, Scopes: scopes, CreatedBy: restID}); err != nil {
			t.Fatal(err)
		}
	}
	revokeOnResource := false
	f := &restFixture{run: func(verb string, args any, session, key string) (rpc.Reply, error) {
		if revokeOnResource && verb != "tokens.verify" {
			revokeOnResource = false
			if err := st.RevokeAPIToken(ctx, restID); err != nil {
				t.Fatal(err)
			}
		}
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		return s.Dispatch(rpc.WithCaller(ctx, rpc.Caller{Peer: s.WebUID}), rpc.Request{
			Verb: verb, Session: session, Args: raw, IdempotencyKey: key,
		}), nil
	}}
	h := restHandler(t, Options{RateLimitBurst: 100, Dial: func() (RPCClient, error) { return f, nil }})
	checkREST(t, restRequest(h, "POST", "/v1/sites", reader, restKey, restSite), 403, "forbidden")
	checkREST(t, restRequest(h, "DELETE", "/v1/sites/"+restID, writer, restKey, ""), 403, "forbidden")
	w := restRequest(h, "POST", "/v1/sites", writer, restKey, restSite)
	checkREST(t, w, 202, "")
	if strings.Contains(w.Body.String(), "claim") {
		t.Fatal("claim metadata exposed in admission")
	}
	var accepted struct{ Job restJob }
	if err = json.Unmarshal(w.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	jobPath := "/v1/jobs/" + accepted.Job.ID
	replay := restRequest(h, "POST", "/v1/sites", writer, restKey, ` { "name": "example", "primary_domain":"example.test", "type": "static" } `)
	checkREST(t, replay, 202, "")
	if replay.Body.String() != w.Body.String() || !strings.Contains(w.Body.String(), jobPath) {
		t.Fatal("idempotent replay or job link mismatch")
	}
	checkREST(t, restRequest(h, "POST", "/v1/sites", writer, restKey, strings.Replace(restSite, "example.test", "other.test", 1)), 409, "conflict")
	checkREST(t, restRequest(h, "GET", jobPath, writer, "", ""), 200, "")
	checkREST(t, restRequest(h, "GET", "/v1/jobs", writer, "", ""), 403, "forbidden")
	checkREST(t, restRequest(h, "GET", "/v1/jobs", reader, "", ""), 200, "")
	w = restRequest(h, "GET", "/v1/sites", reader, "", "")
	checkREST(t, w, 200, "")
	var sites struct{ Sites []struct{ ID string } }
	if err = json.Unmarshal(w.Body.Bytes(), &sites); err != nil || len(sites.Sites) != 1 {
		t.Fatalf("expected exactly one site, got %s", w.Body)
	}
	checkREST(t, restRequest(h, "GET", "/v1/sites/"+sites.Sites[0].ID, reader, "", ""), 200, "")
	revokeOnResource = true
	checkREST(t, restRequest(h, "GET", jobPath, writer, "", ""), 401, "unauthenticated")
	checkREST(t, restRequest(h, "GET", jobPath, writer, "", ""), 401, "unauthenticated")
}
