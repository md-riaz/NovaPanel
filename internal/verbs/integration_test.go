package verbs

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"novapanel/internal/agent"
	"novapanel/internal/audit"
	"novapanel/internal/dns"
	"novapanel/internal/id"
	"novapanel/internal/jobs"
	"novapanel/internal/rpc"
	"novapanel/internal/secret"
	"novapanel/internal/store"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestIntegrationSetIsIdempotentAndRejectsForeignZone(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "panel.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sealer, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	a := &agent.Agent{Store: s, Secret: sealer, ProbeDNS: func(_ context.Context, _ string, zones []string) (map[string]string, error) {
		ids := map[string]string{}
		for _, z := range zones {
			ids[z] = "provider-" + z
		}
		return ids, nil
	}}
	args := &integrationSetArgs{Kind: "cloudflare", Token: "first", Zones: []string{"example.com"}}
	first, err := integrationSet(ctx, a, args)
	if err != nil {
		t.Fatal(err)
	}
	args.Token = "second"
	same, err := integrationSet(ctx, a, args)
	if err != nil {
		t.Fatal(err)
	}
	original, _ := json.Marshal(first)
	repeated, _ := json.Marshal(same)
	if !bytes.Equal(original, repeated) {
		t.Fatal("same-zone integration identity changed")
	}
	args.Zones = append(args.Zones, "other.example")
	second, err := integrationSet(ctx, a, args)
	if err != nil {
		t.Fatal(err)
	}
	a1, _ := json.Marshal(first)
	a2, _ := json.Marshal(second)
	if !bytes.Equal(a1, a2) {
		t.Fatal("integration identity changed")
	}
	if _, err = dnsList(ctx, a, &dnsZoneArgs{Zone: "example.com"}); err != nil {
		t.Fatal("DNS zone unavailable after re-set")
	}
	zone, err := s.DNSZoneByName(ctx, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := s.DNSCredential(ctx, zone.IntegrationID)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := sealer.Open(secret.Sealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext})
	if err != nil || string(plain) != "second" {
		t.Fatal("token did not rotate")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	foreign, _ := id.New()
	zoneID, _ := id.New()
	if _, err = db.Exec("INSERT INTO integrations(id,kind,name,config_json,created) VALUES(?,'other','other','{}',1)", foreign); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO dns_zones(id,integration_id,zone,provider_zone_id,created) VALUES(?,?,?,?,1)", zoneID, foreign, "foreign.example", "foreign"); err != nil {
		t.Fatal(err)
	}
	args.Token = "third"
	args.Zones = []string{"example.com", "foreign.example"}
	if _, err = integrationSet(ctx, a, args); err == nil {
		t.Fatal("foreign zone accepted")
	} else {
		var coded *rpc.CodedError
		if !errors.As(err, &coded) || coded.Code != "conflict" {
			t.Fatalf("wrong error: %v", err)
		}
	}
	sealed, err = s.DNSCredential(ctx, zone.IntegrationID)
	if err != nil {
		t.Fatal(err)
	}
	plain, err = sealer.Open(secret.Sealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext})
	if err != nil || string(plain) != "second" {
		t.Fatal("conflict changed token")
	}
}

func TestIntegrationSetProbeFailure(t *testing.T) {
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sealer, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	a := &agent.Agent{Store: s, Secret: sealer, ProbeDNS: func(context.Context, string, []string) (map[string]string, error) {
		return nil, errors.New("token leaked by provider")
	}}
	args := &integrationSetArgs{Kind: "cloudflare", Token: "token leaked by provider", Zones: []string{"example.com"}}
	if err := args.Validate(); err != nil {
		t.Fatal(err)
	}
	_, err = integrationSet(context.Background(), a, args)
	if err == nil || err.Error() == "token leaked by provider" {
		t.Fatal("probe error was not safely rejected")
	}
	a.ProbeDNS = func(context.Context, string, []string) (map[string]string, error) {
		return map[string]string{"example.com": "zone-id"}, nil
	}
	if _, err := integrationSet(context.Background(), a, args); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationSetAdoptsSingleOwnerAndRejectsSplitOwners(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sealer, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	a := &agent.Agent{Store: s, Secret: sealer, ProbeDNS: func(_ context.Context, token string, zones []string) (map[string]string, error) {
		out := map[string]string{}
		for _, z := range zones {
			out[z] = "provider-" + z
		}
		return out, nil
	}}
	first, err := integrationSet(ctx, a, &integrationSetArgs{Kind: "cloudflare", Token: "first-token", Zones: []string{"one.example"}})
	if err != nil {
		t.Fatal(err)
	}
	owner := first.(struct {
		IntegrationID string `json:"integration_id"`
	}).IntegrationID
	updated, err := integrationSet(ctx, a, &integrationSetArgs{Kind: "cloudflare", Token: "rotated-token", Zones: []string{"one.example", "two.example"}})
	if err != nil {
		t.Fatal(err)
	}
	if updated.(struct {
		IntegrationID string `json:"integration_id"`
	}).IntegrationID != owner {
		t.Fatal("single-owner set did not adopt existing integration")
	}
	zone, err := s.DNSZoneByName(ctx, "one.example")
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := s.DNSCredential(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := sealer.Open(secret.Sealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext})
	if err != nil || string(plain) != "rotated-token" {
		t.Fatal("single-owner set did not rotate token")
	}
	other, _ := id.New()
	cred, _ := sealer.Seal([]byte("other-token"))
	if err = s.CreateIntegration(ctx, other, `{"kind":"cloudflare"}`, store.ACMESealed{Nonce: cred.Nonce, Ciphertext: cred.Ciphertext}, map[string]string{"three.example": "provider-three.example"}); err != nil {
		t.Fatal(err)
	}
	_, err = integrationSet(ctx, a, &integrationSetArgs{Kind: "cloudflare", Token: "rejected-token", Zones: []string{"one.example", "three.example"}})
	var coded *rpc.CodedError
	if !errors.As(err, &coded) || coded.Code != "conflict" {
		t.Fatalf("split owners not rejected as conflict: %v", err)
	}
	sealed, err = s.DNSCredential(ctx, zone.IntegrationID)
	if err != nil {
		t.Fatal(err)
	}
	plain, err = sealer.Open(secret.Sealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext})
	if err != nil || string(plain) != "rotated-token" {
		t.Fatal("split-owner rejection changed token")
	}
}

func TestIntegrationSetRequiresCompleteStableProviderBindings(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sealer, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	a := &agent.Agent{Store: s, Secret: sealer, ProbeDNS: func(_ context.Context, _ string, zones []string) (map[string]string, error) {
		return map[string]string{"one.example": "one-id", "two.example": "two-id"}, nil
	}}
	created, err := integrationSet(ctx, a, &integrationSetArgs{Kind: "cloudflare", Token: "old", Zones: []string{"one.example", "two.example"}})
	if err != nil {
		t.Fatal(err)
	}
	integrationID := created.(struct {
		IntegrationID string `json:"integration_id"`
	}).IntegrationID
	assertOldToken := func() {
		sealed, e := s.DNSCredential(ctx, integrationID)
		if e != nil {
			t.Fatal(e)
		}
		plain, e := sealer.Open(secret.Sealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext})
		if e != nil || string(plain) != "old" {
			t.Fatal("failed set changed shared token")
		}
	}
	assertPrecondition := func(err error) {
		var coded *rpc.CodedError
		if !errors.As(err, &coded) || coded.Code != "precondition_failed" {
			t.Fatalf("binding failure: %v", err)
		}
	}
	a.ProbeDNS = func(_ context.Context, _ string, zones []string) (map[string]string, error) {
		if len(zones) != 3 {
			t.Fatalf("set did not probe existing plus requested zones: %v", zones)
		}
		return map[string]string{"one.example": "one-id", "new.example": "new-id"}, nil
	}
	_, err = integrationSet(ctx, a, &integrationSetArgs{Kind: "cloudflare", Token: "subset", Zones: []string{"one.example", "new.example"}})
	assertPrecondition(err)
	assertOldToken()
	a.ProbeDNS = func(_ context.Context, _ string, _ []string) (map[string]string, error) {
		return map[string]string{"one.example": "different-id", "two.example": "two-id"}, nil
	}
	_, err = integrationSet(ctx, a, &integrationSetArgs{Kind: "cloudflare", Token: "mismatch", Zones: []string{"one.example"}})
	assertPrecondition(err)
	assertOldToken()
	zone, err := s.DNSZoneByName(ctx, "one.example")
	if err != nil || zone.ProviderZoneID != "one-id" {
		t.Fatal("failed set rebound provider zone")
	}
}

func TestIntegrationRotateAndDelete(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sealer, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	probes := 0
	a := &agent.Agent{Store: s, Secret: sealer, ProbeDNS: func(_ context.Context, token string, zones []string) (map[string]string, error) {
		probes++
		if len(zones) != 1 || zones[0] != "example.com" {
			t.Fatalf("wrong probe zones: %v", zones)
		}
		return map[string]string{"example.com": "zone"}, nil
	}}
	created, err := integrationSet(ctx, a, &integrationSetArgs{Kind: "cloudflare", Token: "old", Zones: []string{"example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	integrationID := created.(struct {
		IntegrationID string `json:"integration_id"`
	}).IntegrationID
	a.ProbeDNS = func(_ context.Context, _ string, _ []string) (map[string]string, error) {
		return map[string]string{"example.com": "different-zone"}, nil
	}
	if _, err = integrationRotate(ctx, a, &integrationRotateArgs{IntegrationID: integrationID, Token: "mismatch"}); err == nil {
		t.Fatal("rotation rebound provider zone")
	} else {
		var coded *rpc.CodedError
		if !errors.As(err, &coded) || coded.Code != "precondition_failed" {
			t.Fatalf("provider mismatch: %v", err)
		}
	}
	sealed, err := s.DNSCredential(ctx, integrationID)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := sealer.Open(secret.Sealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext})
	if err != nil || string(plain) != "old" {
		t.Fatal("provider mismatch rotated token")
	}
	a.ProbeDNS = func(_ context.Context, _ string, zones []string) (map[string]string, error) {
		probes++
		return map[string]string{"example.com": "zone"}, nil
	}
	unlock, err := dnsLockSet(ctx, integrationID, []string{"example.com"})
	if err != nil {
		t.Fatal(err)
	}
	rotated := make(chan error, 1)
	go func() {
		_, e := integrationRotate(ctx, a, &integrationRotateArgs{IntegrationID: integrationID, Token: "new"})
		rotated <- e
	}()
	select {
	case err = <-rotated:
		unlock()
		t.Fatalf("rotation escaped DNS lock: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	unlock()
	if err = <-rotated; err != nil {
		t.Fatal(err)
	}
	if probes != 2 {
		t.Fatalf("rotation probe count: %d", probes)
	}
	sealed, err = s.DNSCredential(ctx, integrationID)
	if err != nil {
		t.Fatal(err)
	}
	plain, err = sealer.Open(secret.Sealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext})
	if err != nil || string(plain) != "new" {
		t.Fatal("rotated token not stored sealed")
	}
	if _, err = integrationDelete(ctx, a, &integrationIDArgs{IntegrationID: integrationID}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DNSZoneByName(ctx, "example.com"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("zone cascade failed: %v", err)
	}
	if _, err = s.DNSCredential(ctx, integrationID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("token removal failed: %v", err)
	}
	if _, err = integrationDelete(ctx, a, &integrationIDArgs{IntegrationID: integrationID}); err == nil {
		t.Fatal("missing integration was deleted")
	} else {
		var coded *rpc.CodedError
		if !errors.As(err, &coded) || coded.Code != "not_found" {
			t.Fatalf("missing integration error: %v", err)
		}
	}
}

func TestIntegrationDeleteWaitsForInFlightDNSAndKeepsManagedBinding(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sealer, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := sealer.Seal([]byte("token"))
	integrationID, _ := id.New()
	if err = s.CreateIntegration(ctx, integrationID, `{}`, store.ACMESealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext}, map[string]string{"example.com": "zone"}); err != nil {
		t.Fatal(err)
	}
	zone, err := s.DNSZoneByName(ctx, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	objID, _ := id.New()
	if err = s.ReserveDNSRecord(ctx, store.DNSRecord{ObjID: objID, ZoneID: zone.ID, Type: "A", Name: "www.example.com", Value: "192.0.2.1", TTL: 1}); err != nil {
		t.Fatal(err)
	}
	unlock, err := dnsLockSet(ctx, integrationID, []string{"example.com"})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, e := integrationDelete(ctx, &agent.Agent{Store: s}, &integrationIDArgs{IntegrationID: integrationID})
		done <- e
	}()
	select {
	case err = <-done:
		t.Fatalf("delete escaped DNS lock: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	unlock()
	err = <-done
	var coded *rpc.CodedError
	if !errors.As(err, &coded) || coded.Code != "precondition_failed" {
		t.Fatalf("managed record delete: %v", err)
	}
	if _, err = s.DNSZoneByID(ctx, zone.ID); err != nil {
		t.Fatalf("failed delete removed binding: %v", err)
	}
	if _, err = s.DNSCredential(ctx, integrationID); err != nil {
		t.Fatalf("failed delete removed token: %v", err)
	}
}

func TestQueuedDNSWorkRejectsReplacementIntegration(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sealer, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := sealer.Seal([]byte("token"))
	oldID, _ := id.New()
	if err = s.CreateIntegration(ctx, oldID, `{}`, store.ACMESealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext}, map[string]string{"example.com": "old-zone"}); err != nil {
		t.Fatal(err)
	}
	oldZone, err := s.DNSZoneByName(ctx, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	recordID, _ := id.New()
	value := "192.0.2.2"
	jobsToReplay := []struct {
		verb string
		args any
	}{
		{"dns.record.create", dnsCreateArgs{Zone: "example.com", Type: "A", Name: "www.example.com", Value: "192.0.2.1", RecordID: recordID, ZoneID: oldZone.ID, IntegrationID: oldID}},
		{"dns.record.update", dnsUpdateArgs{Zone: "example.com", RecordID: recordID, Value: &value, ZoneID: oldZone.ID, IntegrationID: oldID}},
		{"dns.record.delete", dnsIDArgs{Zone: "example.com", RecordID: recordID, ZoneID: oldZone.ID, IntegrationID: oldID}},
	}
	if _, err = integrationDelete(ctx, &agent.Agent{Store: s}, &integrationIDArgs{IntegrationID: oldID}); err != nil {
		t.Fatal(err)
	}
	newID, _ := id.New()
	if err = s.CreateIntegration(ctx, newID, `{}`, store.ACMESealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext}, map[string]string{"example.com": "new-zone"}); err != nil {
		t.Fatal(err)
	}
	providerCalls := 0
	a := &agent.Agent{Store: s, Secret: sealer, DNSProvider: func(string, map[string]string) dns.Provider {
		providerCalls++
		return &dns.Fake{}
	}}
	for _, queued := range jobsToReplay {
		raw, _ := json.Marshal(queued.args)
		err = (dnsState{a}).execute(ctx, &jobs.Job{Verb: queued.verb, ObjectKey: "zone:example.com", Args: raw})
		var coded *rpc.CodedError
		if !errors.As(err, &coded) || coded.Code != "precondition_failed" {
			t.Fatalf("queued %s accepted replacement binding: %v", queued.verb, err)
		}
	}
	newZone, err := s.DNSZoneByName(ctx, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.DNSRecordsInZone(ctx, newZone.ID)
	if err != nil || len(rows) != 0 || providerCalls != 0 {
		t.Fatalf("queued create affected replacement: rows=%d calls=%d err=%v", len(rows), providerCalls, err)
	}
}

func TestIntegrationDeleteSerializesNewBinding(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sealer, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	sealed, _ := sealer.Seal([]byte("old"))
	oldID, _ := id.New()
	if err = s.CreateIntegration(ctx, oldID, `{}`, store.ACMESealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext}, map[string]string{"example.com": "old-zone"}); err != nil {
		t.Fatal(err)
	}
	stableUnlock, err := dnsLockSet(ctx, oldID, []string{"example.com"})
	if err != nil {
		t.Fatal(err)
	}
	deleteDone := make(chan error, 1)
	go func() {
		_, e := integrationDelete(ctx, &agent.Agent{Store: s}, &integrationIDArgs{IntegrationID: oldID})
		deleteDone <- e
	}()
	deadline := time.Now().Add(time.Second)
	for {
		raw, ok := dnsLocks.Load("integration")
		if ok && len(raw.(chan struct{})) == 0 {
			break
		}
		if time.Now().After(deadline) {
			stableUnlock()
			t.Fatal("delete did not acquire integration-management lock")
		}
		time.Sleep(time.Millisecond)
	}
	a := &agent.Agent{Store: s, Secret: sealer, ProbeDNS: func(context.Context, string, []string) (map[string]string, error) {
		return map[string]string{"example.com": "new-zone"}, nil
	}}
	setDone := make(chan struct {
		result any
		err    error
	}, 1)
	go func() {
		result, e := integrationSet(ctx, a, &integrationSetArgs{Kind: "cloudflare", Token: "new", Zones: []string{"example.com"}})
		setDone <- struct {
			result any
			err    error
		}{result, e}
	}()
	select {
	case result := <-setDone:
		stableUnlock()
		t.Fatalf("new binding escaped delete lock: %v", result.err)
	case <-time.After(25 * time.Millisecond):
	}
	stableUnlock()
	if err = <-deleteDone; err != nil {
		t.Fatal(err)
	}
	set := <-setDone
	if set.err != nil {
		t.Fatal(set.err)
	}
	newID := set.result.(struct {
		IntegrationID string `json:"integration_id"`
	}).IntegrationID
	if newID == oldID {
		t.Fatal("new binding reused deleted integration identity")
	}
	zone, err := s.DNSZoneByName(ctx, "example.com")
	if err != nil || zone.IntegrationID != newID || zone.ProviderZoneID != "new-zone" {
		t.Fatalf("replacement binding: %+v %v", zone, err)
	}
}

func TestIntegrationSetSecretsStaySealed(t *testing.T) {
	const token = "cloudflare-test-token-never-persist-0123456789"
	dir := t.TempDir()
	path := filepath.Join(dir, "panel.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sealer, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	auditPath := filepath.Join(dir, "audit.log")
	auditLog, err := audit.Open(s, auditPath)
	if err != nil {
		t.Fatal(err)
	}
	defer auditLog.Close()
	a := &agent.Agent{Store: s, Secret: sealer, Audit: auditLog, ProbeDNS: func(_ context.Context, got string, zones []string) (map[string]string, error) {
		if got != token || len(zones) != 1 || zones[0] != "example.com" {
			t.Fatal("incorrect probe inputs")
		}
		return map[string]string{"example.com": "zone-id"}, nil
	}}
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	srv := rpc.NewServer(a)
	args, err := json.Marshal(integrationSetArgs{Kind: "cloudflare", Token: token, Zones: []string{"example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := rpc.WithCaller(context.Background(), rpc.RootCaller(0))
	req := rpc.Request{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", Verb: "integration.set", Args: args}
	reply := srv.Dispatch(ctx, req)
	if !reply.OK {
		t.Fatalf("integration failed: %+v", reply)
	}
	encoded, err := json.Marshal(reply)
	if err != nil || bytes.Contains(encoded, []byte(token)) {
		t.Fatal("secret in reply")
	}
	a.ProbeDNS = func(context.Context, string, []string) (map[string]string, error) { return nil, errors.New(token) }
	failure := srv.Dispatch(ctx, req)
	if failure.OK || bytes.Contains([]byte(failure.Error), []byte(token)) {
		t.Fatal("secret in error")
	}
	redacted, err := json.Marshal(secret.Redact(map[string]any{"token": token}))
	if err != nil || bytes.Contains(redacted, []byte(token)) {
		t.Fatal("secret redaction failed")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var nonce, ciphertext []byte
	if err := db.QueryRow("SELECT nonce,ciphertext FROM secrets WHERE name LIKE 'integration:%:token'").Scan(&nonce, &ciphertext); err != nil {
		t.Fatal(err)
	}
	plain, err := sealer.Open(secret.Sealed{Nonce: nonce, Ciphertext: ciphertext})
	if err != nil || string(plain) != token {
		t.Fatal("stored token is not sealed correctly")
	}
	var jobs, events int
	if err := db.QueryRow("SELECT count(*) FROM jobs").Scan(&jobs); err != nil || jobs != 0 {
		t.Fatal("unexpected job")
	}
	if err := db.QueryRow("SELECT count(*) FROM events WHERE verb='integration.set'").Scan(&events); err != nil || events == 0 {
		t.Fatal("missing audit events")
	}
	for _, file := range []string{path, path + "-wal", auditPath} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(token)) {
			t.Fatalf("secret found in %s", filepath.Base(file))
		}
	}
	if bytes.Contains(logs.Bytes(), []byte(token)) {
		t.Fatal("secret found in log")
	}
}
