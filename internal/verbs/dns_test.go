package verbs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"novapanel/internal/agent"
	"novapanel/internal/config"
	"novapanel/internal/dns"
	"novapanel/internal/id"
	"novapanel/internal/jobs"
	"novapanel/internal/rpc"
	"novapanel/internal/secret"
	"novapanel/internal/store"
)

type purgeErrorProvider struct {
	dns.Provider
	err error
}

func (p *purgeErrorProvider) Purge(ctx context.Context, zone string, urls []string) error {
	if p.err != nil {
		return p.err
	}
	return p.Provider.Purge(ctx, zone, urls)
}

func TestDNSValidation(t *testing.T) {
	tests := []struct {
		r  store.DNSRecord
		ok bool
	}{
		{store.DNSRecord{Type: "A", Name: "www.example.com", Value: "192.0.2.1", TTL: 1, Proxied: true}, true},
		{store.DNSRecord{Type: "A", Name: "www.example.com", Value: "::1", TTL: 1}, false},
		{store.DNSRecord{Type: "TXT", Name: "_dmarc.example.com", Value: "v=DMARC1", TTL: 1}, true},
		{store.DNSRecord{Type: "TXT", Name: "_dmarc.example.com", Value: "v=DMARC1", TTL: 1, Proxied: true}, false},
		{store.DNSRecord{Type: "MX", Name: "example.com", Value: "mail.example.com", TTL: 1, Priority: 10, Proxied: true}, false},
		{store.DNSRecord{Type: "CNAME", Name: "evil.example.net", Value: "example.com", TTL: 1}, false},
	}
	for _, tt := range tests {
		if got := validateDNSRecord("example.com", tt.r, false); (got == nil) != tt.ok {
			t.Errorf("%+v: %v", tt.r, got)
		}
	}
}

func TestDNSRejectsCallerSuppliedBindings(t *testing.T) {
	recordID, _ := id.New()
	zoneID, _ := id.New()
	integrationID, _ := id.New()
	a := &agent.Agent{}
	for _, call := range []func() error{
		func() error {
			_, err := dnsCreate(context.Background(), a, &dnsCreateArgs{Zone: "example.com", Type: "A", Name: "www.example.com", Value: "192.0.2.1", ZoneID: zoneID, IntegrationID: integrationID})
			return err
		},
		func() error {
			_, err := dnsUpdate(context.Background(), a, &dnsUpdateArgs{Zone: "example.com", RecordID: recordID, ZoneID: zoneID, IntegrationID: integrationID})
			return err
		},
		func() error {
			_, err := dnsDelete(context.Background(), a, &dnsIDArgs{Zone: "example.com", RecordID: recordID, ZoneID: zoneID, IntegrationID: integrationID})
			return err
		},
	} {
		if err := call(); err == nil {
			t.Fatal("caller-supplied durable binding accepted")
		}
	}
}

func TestLegacyDNSJobsWithoutDurableBindingsFailClosed(t *testing.T) {
	recordID, _ := id.New()
	value := "192.0.2.2"
	for _, tt := range []struct {
		verb string
		args any
	}{
		{"dns.record.create", dnsCreateArgs{Zone: "example.com", Type: "A", Name: "www.example.com", Value: "192.0.2.1", RecordID: recordID}},
		{"dns.record.update", dnsUpdateArgs{Zone: "example.com", RecordID: recordID, Value: &value}},
		{"dns.record.delete", dnsIDArgs{Zone: "example.com", RecordID: recordID}},
	} {
		raw, err := json.Marshal(tt.args)
		if err != nil {
			t.Fatal(err)
		}
		err = (dnsState{&agent.Agent{}}).execute(context.Background(), &jobs.Job{Verb: tt.verb, ObjectKey: "zone:example.com", Args: raw})
		var coded *rpc.CodedError
		if !errors.As(err, &coded) || coded.Code != "precondition_failed" {
			t.Fatalf("%s legacy binding: %v", tt.verb, err)
		}
	}
}

func TestDNSVerifyResolver(t *testing.T) {
	a := &agent.Agent{ResolveDNS: func(context.Context, string) ([]string, error) { return []string{"192.0.2.4", "2001:db8::1"}, nil }}
	if _, err := dnsVerify(context.Background(), a, &dnsVerifyArgs{Domain: "Bad.Example"}); err == nil {
		t.Fatal("accepted invalid domain")
	}
	if _, err := dnsVerify(context.Background(), a, &dnsVerifyArgs{Domain: "example.com"}); err == nil {
		t.Fatal("accepted missing public_ip")
	}
	a.Cfg.PublicIP = "192.0.2.4"
	got, err := dnsVerify(context.Background(), a, &dnsVerifyArgs{Domain: "example.com"})
	if err != nil || got.(dnsVerifyReply) != (dnsVerifyReply{true, "resolver"}) {
		t.Fatalf("verify: %#v %v", got, err)
	}
}

func TestDNSVerifyUsesConfiguredProviderWithoutLocalRecord(t *testing.T) {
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
	sealed, err := sealer.Seal([]byte("test-token"))
	if err != nil {
		t.Fatal(err)
	}
	integrationID, _ := id.New()
	if err := s.CreateIntegration(ctx, integrationID, "{}", store.ACMESealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext}, map[string]string{"example.com": "zone"}); err != nil {
		t.Fatal(err)
	}
	fake := &dns.Fake{Verified: map[string]bool{"www.example.com": true}}
	providerCalled := false
	a := &agent.Agent{Store: s, Secret: sealer, Cfg: config.Defaults()}
	a.Cfg.PublicIP = "192.0.2.1"
	a.ResolveDNS = func(context.Context, string) ([]string, error) {
		t.Fatal("resolver fallback should not run")
		return nil, nil
	}
	a.DNSProvider = func(token string, zones map[string]string) dns.Provider {
		providerCalled = true
		if token != "test-token" || zones["example.com"] != "zone" {
			t.Fatal("incorrect provider binding")
		}
		return fake
	}
	got, err := dnsVerify(ctx, a, &dnsVerifyArgs{Domain: "www.example.com"})
	if err != nil || got.(dnsVerifyReply) != (dnsVerifyReply{true, "provider"}) || !providerCalled {
		t.Fatalf("verify: %#v %v, provider called=%v", got, err, providerCalled)
	}
}
func TestDNSCRUDAndSweep(t *testing.T) {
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
	sealed, err := sealer.Seal([]byte("test-token"))
	if err != nil {
		t.Fatal(err)
	}
	integrationID, _ := id.New()
	if err = s.CreateIntegration(ctx, integrationID, "{}", store.ACMESealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext}, map[string]string{"example.com": "zone"}); err != nil {
		t.Fatal(err)
	}
	fake := &dns.Fake{}
	a := &agent.Agent{Store: s, Secret: sealer, DNSProvider: func(token string, zones map[string]string) dns.Provider {
		if token != "test-token" || zones["example.com"] != "zone" {
			t.Fatal("incorrect provider binding")
		}
		return fake
	}}
	zone, err := s.DNSZoneByName(ctx, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	recordID, _ := id.New()
	create := dnsCreateArgs{Zone: "example.com", Type: "A", Name: "www.example.com", Value: "192.0.2.1", RecordID: recordID, ZoneID: zone.ID, IntegrationID: integrationID}
	raw, _ := json.Marshal(create)
	j := &jobs.Job{Verb: "dns.record.create", ObjectKey: "zone:example.com", Args: raw}
	if err = (dnsState{a}).execute(ctx, j); err != nil {
		t.Fatal(err)
	}
	result, err := dnsList(ctx, a, &dnsZoneArgs{Zone: "example.com"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(result)
	if string(b) == "" {
		t.Fatal("empty result")
	}
	value := "192.0.2.2"
	update := dnsUpdateArgs{Zone: "example.com", RecordID: recordID, Value: &value, ZoneID: zone.ID, IntegrationID: integrationID}
	raw, _ = json.Marshal(update)
	j = &jobs.Job{Verb: "dns.record.update", ObjectKey: "zone:example.com", Args: raw}
	if err = (dnsState{a}).execute(ctx, j); err != nil {
		t.Fatal(err)
	}
	records, _ := fake.List(ctx, "example.com")
	if len(records) != 1 || records[0].Value != value {
		t.Fatal("update missing")
	}
	record, err := s.DNSRecord(ctx, recordID)
	if err != nil {
		t.Fatal(err)
	}
	record.Value = "192.0.2.3"
	if err = s.BeginDNSUpdate(ctx, record); err != nil {
		t.Fatal(err)
	}
	if err = reconcileDNS(ctx, a); err != nil {
		t.Fatal(err)
	}
	records, _ = fake.List(ctx, "example.com")
	if len(records) != 1 || records[0].Value != "192.0.2.3" {
		t.Fatal("sweep did not apply intent")
	}
	raw, _ = json.Marshal(dnsIDArgs{Zone: "example.com", RecordID: recordID, ZoneID: zone.ID, IntegrationID: integrationID})
	j = &jobs.Job{Verb: "dns.record.delete", ObjectKey: "zone:example.com", Args: raw}
	if err = (dnsState{a}).execute(ctx, j); err != nil {
		t.Fatal(err)
	}
	records, _ = fake.List(ctx, "example.com")
	if len(records) != 0 {
		t.Fatal("delete missing")
	}
}

func TestDNSPurgeExecution(t *testing.T) {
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
	sealed, err := sealer.Seal([]byte("purge-token"))
	if err != nil {
		t.Fatal(err)
	}
	integrationID, _ := id.New()
	if err := s.CreateIntegration(ctx, integrationID, "{}", store.ACMESealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext}, map[string]string{"example.com": "zone"}); err != nil {
		t.Fatal(err)
	}
	fake := &dns.Fake{}
	provider := &purgeErrorProvider{Provider: fake}
	providerCalls := 0
	z, err := s.DNSZoneByName(ctx, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	a := &agent.Agent{Store: s, Secret: sealer, DNSProvider: func(token string, zones map[string]string) dns.Provider {
		providerCalls++
		if token != "purge-token" || zones["example.com"] != "zone" {
			t.Fatal("incorrect provider binding")
		}
		return provider
	}}
	for _, urls := range [][]string{nil, {"https://example.com/a"}} {
		raw, _ := json.Marshal(dnsPurgeJob{dnsPurgeArgs{Zone: "example.com", URLs: urls}, z.ID, z.IntegrationID, z.ProviderZoneID})
		j := &jobs.Job{Verb: "dns.purge", ObjectKey: "zone:example.com", Args: raw}
		if err := (dnsState{a}).execute(ctx, j); err != nil || string(j.Result) != "{}" {
			t.Fatalf("purge execution: %v", err)
		}
	}
	if len(fake.Purges["example.com"]) != 2 || len(fake.Purges["example.com"][0]) != 0 || fake.Purges["example.com"][1][0] != "https://example.com/a" {
		t.Fatal("incorrect purges")
	}
	for _, job := range []dnsPurgeJob{
		{dnsPurgeArgs{Zone: "example.com", URLs: []string{"https://notexample.com/a"}}, z.ID, z.IntegrationID, z.ProviderZoneID},
		{dnsPurgeArgs{Zone: "example.com"}, z.ID, z.IntegrationID, "changed"},
	} {
		raw, _ := json.Marshal(job)
		if err := (dnsState{a}).execute(ctx, &jobs.Job{Verb: "dns.purge", ObjectKey: "zone:example.com", Args: raw}); err == nil {
			t.Fatal("invalid purge job accepted")
		}
	}
	if len(fake.Purges["example.com"]) != 2 || providerCalls != 2 {
		t.Fatal("invalid job reached provider")
	}
	if _, err := dnsPurge(ctx, a, &dnsPurgeArgs{Zone: "example.com", URLs: []string{"https://notexample.com/a"}}); err == nil {
		t.Fatal("out-of-zone URL admitted")
	}
	replay, _ := json.Marshal(dnsPurgeJob{dnsPurgeArgs{Zone: "example.com", URLs: []string{"https://Sub.Example.com./a"}}, z.ID, z.IntegrationID, z.ProviderZoneID})
	for range 2 {
		if err := (dnsState{a}).execute(ctx, &jobs.Job{Verb: "dns.purge", ObjectKey: "zone:example.com", Args: replay}); err != nil {
			t.Fatal(err)
		}
	}
	if got := fake.Purges["example.com"]; len(got) != 4 || got[2][0] != "https://Sub.Example.com./a" || got[3][0] != got[2][0] {
		t.Fatal("replay changed URL selector")
	}
	for _, v := range []dnsPurgeArgs{{Zone: "BAD"}, {Zone: "example.com", URLs: []string{"bad"}}} {
		if v.Validate() == nil {
			t.Fatal("invalid arguments accepted")
		}
	}
	if _, err := (dnsState{a}).zone(ctx, "unknown.example"); err == nil {
		t.Fatal("missing zone accepted")
	}
	provider.err = context.DeadlineExceeded
	raw, _ := json.Marshal(dnsPurgeJob{dnsPurgeArgs{Zone: "example.com"}, z.ID, z.IntegrationID, z.ProviderZoneID})
	j := &jobs.Job{Verb: "dns.purge", ObjectKey: "zone:example.com", Args: raw}
	if err := (dnsState{a}).execute(ctx, j); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline error was not preserved: %v", err)
	}
}
