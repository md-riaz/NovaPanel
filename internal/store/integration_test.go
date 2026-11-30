package store

import (
	"context"
	"errors"
	"novapanel/internal/id"
	"novapanel/internal/secret"
	"testing"
)

func TestSetCloudflareIntegrationRotatesAndProtectsZones(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sealer, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	seal := func(value string) ACMESealed {
		v, err := sealer.Seal([]byte(value))
		if err != nil {
			t.Fatal(err)
		}
		return ACMESealed{Nonce: v.Nonce, Ciphertext: v.Ciphertext}
	}
	first, _ := id.New()
	owner, err := s.SetCloudflareIntegration(ctx, first, seal("first-token"), map[string]string{"example.com": "old"})
	if err != nil {
		t.Fatal(err)
	}
	next, _ := id.New()
	again, err := s.SetCloudflareIntegration(ctx, next, seal("second-token"), map[string]string{"example.com": "old", "other.example": "other-id"})
	if err != nil || again != owner {
		t.Fatalf("re-set integration: %v", err)
	}
	zone, err := s.DNSZoneByName(ctx, "example.com")
	if err != nil || zone.IntegrationID != owner || zone.ProviderZoneID != "old" {
		t.Fatal("zone mapping lost")
	}
	parent, err := s.DNSZoneForDomain(ctx, "www.example.com")
	if err != nil || parent.Zone != "example.com" {
		t.Fatalf("parent zone=%+v err=%v", parent, err)
	}
	var count int
	if err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM integrations").Scan(&count); err != nil || count != 1 {
		t.Fatal("integration duplicated")
	}
	saved, err := s.DNSCredential(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := sealer.Open(secret.Sealed{Nonce: saved.Nonce, Ciphertext: saved.Ciphertext})
	if err != nil || string(plain) != "second-token" {
		t.Fatal("token not rotated")
	}
	duplicate, _ := id.New()
	if _, err = s.db.ExecContext(ctx, "INSERT INTO dns_zones(id,integration_id,zone,provider_zone_id,created) VALUES(?,?,?,?,?)", duplicate, owner, "example.com", "duplicate", 1); err == nil {
		t.Fatal("duplicate zone accepted")
	}
	otherOwner, _ := id.New()
	if _, err = s.SetCloudflareIntegration(ctx, otherOwner, seal("other-token"), map[string]string{"separate.example": "separate"}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetCloudflareIntegration(ctx, next, seal("third-token"), map[string]string{"example.com": "old", "separate.example": "changed"}); !errors.Is(err, ErrZoneManaged) {
		t.Fatalf("two owners accepted: %v", err)
	}
	foreign, _ := id.New()
	foreignZone, _ := id.New()
	if _, err = s.db.ExecContext(ctx, "INSERT INTO integrations(id,kind,name,config_json,created) VALUES(?,'foreign','foreign','{}',1)", foreign); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.ExecContext(ctx, "INSERT INTO dns_zones(id,integration_id,zone,provider_zone_id,created) VALUES(?,?,?,?,1)", foreignZone, foreign, "foreign.example", "foreign-id"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetCloudflareIntegration(ctx, next, seal("third-token"), map[string]string{"example.com": "old", "foreign.example": "changed"}); !errors.Is(err, ErrZoneManaged) {
		t.Fatalf("foreign zone: %v", err)
	}
	saved, err = s.DNSCredential(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	plain, err = sealer.Open(secret.Sealed{Nonce: saved.Nonce, Ciphertext: saved.Ciphertext})
	if err != nil || string(plain) != "second-token" {
		t.Fatal("conflict rotated token")
	}
	zone, err = s.DNSZoneByName(ctx, "example.com")
	if err != nil || zone.ProviderZoneID != "old" {
		t.Fatal("conflict changed mapping")
	}
	if _, err = s.SetCloudflareIntegration(ctx, next, seal("third-token"), map[string]string{"example.com": "different"}); !errors.Is(err, ErrProviderZoneMismatch) {
		t.Fatalf("provider identity rebound: %v", err)
	}
	saved, err = s.DNSCredential(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	plain, err = sealer.Open(secret.Sealed{Nonce: saved.Nonce, Ciphertext: saved.Ciphertext})
	if err != nil || string(plain) != "second-token" {
		t.Fatal("provider mismatch rotated token")
	}
}

func TestCreateIntegrationSealedAtomically(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sealer, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := sealer.Seal([]byte("example-token"))
	if err != nil {
		t.Fatal(err)
	}
	integrationID, err := id.New()
	if err != nil {
		t.Fatal(err)
	}
	v := ACMESealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext}
	if err = s.CreateIntegration(context.Background(), integrationID, `{"kind":"cloudflare","zones":["example.com"]}`, v); err != nil {
		t.Fatal(err)
	}
	var nonce, ciphertext []byte
	if err = s.db.QueryRowContext(context.Background(), "SELECT nonce,ciphertext FROM secrets WHERE name=?", "integration:"+integrationID+":token").Scan(&nonce, &ciphertext); err != nil {
		t.Fatal(err)
	}
	plain, err := sealer.Open(secret.Sealed{Nonce: nonce, Ciphertext: ciphertext})
	if err != nil || string(plain) != "example-token" {
		t.Fatal("sealed secret failed round trip")
	}
	if err = s.CreateIntegration(context.Background(), integrationID, `{}`, v); err == nil {
		t.Fatal("duplicate accepted")
	}
}

func TestDeleteIntegrationRequiresManagedDNSRecordsDeleted(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sealer, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := sealer.Seal([]byte("token"))
	if err != nil {
		t.Fatal(err)
	}
	integrationID, _ := id.New()
	if err := s.CreateIntegration(ctx, integrationID, `{}`, ACMESealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext}, map[string]string{"example.com": "zone-id"}); err != nil {
		t.Fatal(err)
	}
	zone, err := s.DNSZoneByName(ctx, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	objID, _ := id.New()
	if err := s.ReserveDNSRecord(ctx, DNSRecord{ObjID: objID, ZoneID: zone.ID, Type: "A", Name: "www.example.com", Value: "192.0.2.1", TTL: 1}); err != nil {
		t.Fatal(err)
	}
	for _, state := range []struct {
		phase    string
		conflict any
	}{{"reserved", nil}, {"created", nil}, {"created", "ownership conflict"}, {"updating", nil}, {"deleting", nil}} {
		if _, err := s.db.ExecContext(ctx, `UPDATE dns_records SET phase=?,conflict_error=? WHERE obj_id=?`, state.phase, state.conflict, objID); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteIntegration(ctx, integrationID); !errors.Is(err, ErrIntegrationHasDNSRecords) {
			t.Fatalf("delete with %s managed record: %v", state.phase, err)
		}
		if _, err := s.DNSZoneByName(ctx, "example.com"); err != nil {
			t.Fatalf("failed delete removed zone: %v", err)
		}
		if _, err := s.DNSCredential(ctx, integrationID); err != nil {
			t.Fatalf("failed delete removed token: %v", err)
		}
	}
	if err := s.RemoveDNSRecord(ctx, objID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteIntegration(ctx, integrationID); err != nil {
		t.Fatalf("delete after record removal: %v", err)
	}
}

func TestRotateIntegrationTokenRejectsZoneSetChange(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sealer, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := sealer.Seal([]byte("token"))
	if err != nil {
		t.Fatal(err)
	}
	integrationID, _ := id.New()
	if err := s.CreateIntegration(ctx, integrationID, `{}`, ACMESealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext}, map[string]string{"example.com": "zone-id"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO dns_zones(id,integration_id,zone,provider_zone_id,created) VALUES(?,?,?,?,?)`, "01J00000000000000000000000", integrationID, "other.example", "other-id", 1); err != nil {
		t.Fatal(err)
	}
	if err := s.RotateIntegrationToken(ctx, integrationID, map[string]string{"example.com": "zone-id"}, ACMESealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext}); !errors.Is(err, ErrIntegrationZoneSetChanged) {
		t.Fatalf("rotation after zone set change: %v", err)
	}
}
