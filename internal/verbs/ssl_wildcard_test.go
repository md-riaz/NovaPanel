package verbs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"novapanel/internal/dns"

	"novapanel/internal/jobs"
	"novapanel/internal/rpc"
	certs "novapanel/internal/tls"
)

func TestACMEWildcardRPCContract(t *testing.T) {
	f := newACMEWorkerFixture(t)
	ctx := rpc.WithCaller(context.Background(), rpc.RootCaller(0))
	for _, tc := range []struct{ verb, value, code string }{
		{"ssl.issue", "true", "unsupported"},
		{"ssl.issue", `"bogus"`, "bad_request"},
		{"ssl.issue", "false", "precondition_failed"},
		{"ssl.renew", "true", "bad_request"},
		{"ssl.renew", "false", "bad_request"},
	} {
		t.Run(tc.verb+tc.value, func(t *testing.T) {
			reply := f.server.Dispatch(ctx, rpc.Request{Verb: tc.verb, Args: json.RawMessage(fmt.Sprintf(`{"site_id":%q,"wildcard":%s}`, f.sid, tc.value))})
			if reply.OK || reply.Code != tc.code {
				t.Fatalf("want %s, got %+v", tc.code, reply)
			}
		})
	}
	f.ca.mu.Lock()
	defer f.ca.mu.Unlock()
	if f.ca.requests != 0 {
		t.Fatalf("unsupported shape contacted CA: %d", f.ca.requests)
	}
}

func TestACMEWildcardConfiguredDNSProviderAndTokenSecrecy(t *testing.T) {
	const token = "wildcard-test-token-never-persist-594a1"
	f := newACMEWorkerFixture(t)
	fake := &dns.Fake{}
	f.ca.dnsProvider = fake
	f.a.ProbeDNS = func(context.Context, string, []string) (map[string]string, error) {
		return map[string]string{"example.test": "zone-id"}, nil
	}
	f.a.DNSProvider = func(got string, zones map[string]string) dns.Provider {
		if got != token || zones["example.test"] != "zone-id" {
			t.Errorf("provider setup mismatch")
		}
		return fake
	}
	ctx := rpc.WithCaller(context.Background(), rpc.RootCaller(0))
	setup, _ := json.Marshal(integrationSetArgs{Kind: "cloudflare", Token: token, Zones: []string{"example.test"}})
	reply := f.server.Dispatch(ctx, rpc.Request{Verb: "integration.set", Args: setup})
	encoded, _ := json.Marshal(reply)
	if !reply.OK || bytes.Contains(encoded, []byte(token)) {
		t.Fatalf("integration setup leaked/refused: %+v", reply)
	}

	args, _ := json.Marshal(map[string]any{"site_id": f.sid, "staging": true, "wildcard": true})
	reply = f.server.Dispatch(ctx, rpc.Request{Verb: "ssl.issue", Args: args})
	if !reply.OK {
		t.Fatalf("wildcard admission: %+v", reply)
	}
	enqueued := reply.Data.(jobs.EnqueueResult)
	deadline := time.Now().Add(15 * time.Second)
	var job jobs.Job
	for time.Now().Before(deadline) {
		job, _ = f.a.Store.GetJob(ctx, enqueued.Job.ID)
		if job.State == "done" || job.State == "failed" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if job.State != "done" {
		t.Fatalf("wildcard issuance: state=%s code=%s", job.State, job.Code)
	}
	var result struct {
		FQDNs []string `json:"fqdns"`
	}
	if err := json.Unmarshal(job.Result, &result); err != nil || !containsString(result.FQDNs, "*.example.test") {
		t.Fatalf("wildcard missing from result: %s err=%v", job.Result, err)
	}
	installed, err := certs.Load(f.a.Cfg.TLSDir, "example.test", []string{"example.test", "*.example.test"}, time.Now())
	if err != nil {
		t.Fatalf("installed wildcard SAN: %v", err)
	}
	if !containsString(installed.FQDNs, "*.example.test") {
		t.Fatalf("missing wildcard SAN: %v", installed.FQDNs)
	}
	txt, events := fake.SnapshotTXT()
	if len(txt) != 0 {
		t.Fatalf("TXT records not cleaned: %v", txt)
	}
	present, cleanup := false, false
	for _, event := range events {
		if strings.HasPrefix(event, "present:_acme-challenge.example.test.:") {
			present = true
		}
		if strings.HasPrefix(event, "cleanup:_acme-challenge.example.test.:") {
			cleanup = true
		}
	}
	if !present || !cleanup {
		t.Fatalf("TXT lifecycle: %v", events)
	}
	eventsJSON, _ := f.a.Store.JobEvents(ctx, job.ID)
	assertWildcardTokenAbsent(t, token, job.Result, eventsJSON, filepath.Join(f.root, "audit.log"), filepath.Join(f.root, "panel.db"), filepath.Join(f.root, "panel.db-wal"))
}

func TestACMEWildcardCleansTXTAfterIssuanceFailure(t *testing.T) {
	f := newACMEWorkerFixture(t)
	fake := &dns.Fake{}
	f.ca.dnsProvider = fake
	f.ca.failChallenge = true
	f.a.ProbeDNS = func(context.Context, string, []string) (map[string]string, error) {
		return map[string]string{"example.test": "zone-id"}, nil
	}
	f.a.DNSProvider = func(string, map[string]string) dns.Provider { return fake }
	ctx := rpc.WithCaller(context.Background(), rpc.RootCaller(0))
	setup, _ := json.Marshal(integrationSetArgs{Kind: "cloudflare", Token: "failure-test-token", Zones: []string{"example.test"}})
	if r := f.server.Dispatch(ctx, rpc.Request{Verb: "integration.set", Args: setup}); !r.OK {
		t.Fatal(r)
	}
	args, _ := json.Marshal(map[string]any{"site_id": f.sid, "staging": true, "wildcard": true})
	r := f.server.Dispatch(ctx, rpc.Request{Verb: "ssl.issue", Args: args})
	if !r.OK {
		t.Fatal(r)
	}
	enqueued := r.Data.(jobs.EnqueueResult)
	deadline := time.Now().Add(15 * time.Second)
	var job jobs.Job
	for time.Now().Before(deadline) {
		job, _ = f.a.Store.GetJob(ctx, enqueued.Job.ID)
		if job.State == "failed" || job.State == "done" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if job.State != "failed" {
		t.Fatalf("expected issuance failure, got %s", job.State)
	}
	txt, events := fake.SnapshotTXT()
	if len(txt) != 0 {
		t.Fatalf("failed issuance leaked TXT: %v", txt)
	}
	for _, event := range events {
		if strings.HasPrefix(event, "cleanup:_acme-challenge.example.test.:") {
			return
		}
	}
	t.Fatalf("failure did not clean challenge records: %v", events)
}

func assertWildcardTokenAbsent(t *testing.T, token string, values ...any) {
	t.Helper()
	for _, value := range values {
		var data []byte
		switch v := value.(type) {
		case []byte:
			data = v
		case string:
			b, err := os.ReadFile(v)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			data = b
		default:
			data, _ = json.Marshal(v)
		}
		if bytes.Contains(data, []byte(token)) {
			t.Fatal("wildcard provider token leaked")
		}
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestACMEWildcardWorkerRefusesDurableInput(t *testing.T) {
	f := newACMEWorkerFixture(t)
	ctx := rpc.WithCaller(context.Background(), rpc.RootCaller(0))
	queued := jobs.Job{ID: "wildcard-parent", Verb: "ssl.issue", ObjectKey: "site:" + f.sid, Role: "owner", CreatedBy: "local-root", Effectful: true, State: "running", Args: json.RawMessage(fmt.Sprintf(`{"site_id":%q,"staging":true,"wildcard":true}`, f.sid))}
	if err := f.a.Store.CreateJob(context.Background(), queued); err != nil {
		t.Fatal(err)
	}
	err := f.server.ExecuteJob(ctx, &queued)
	coded, ok := err.(*rpc.CodedError)
	if !ok || coded.Code != "unsupported" {
		t.Fatalf("want unsupported, got %v", err)
	}
	f.ca.mu.Lock()
	defer f.ca.mu.Unlock()
	if f.ca.requests != 0 {
		t.Fatalf("worker contacted CA: %d", f.ca.requests)
	}
}
