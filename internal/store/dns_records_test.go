package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"novapanel/internal/dns"
	"novapanel/internal/id"
	"novapanel/internal/secret"
)

func TestDNSRecordReplay(t *testing.T) {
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
	sealed, err := sealer.Seal([]byte("example"))
	if err != nil {
		t.Fatal(err)
	}
	integrationID, _ := id.New()
	if err := s.CreateIntegration(ctx, integrationID, "{}", ACMESealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext}, map[string]string{"example.com": "zone-provider"}); err != nil {
		t.Fatal(err)
	}
	var zoneID string
	if err := s.db.QueryRowContext(ctx, "SELECT id FROM dns_zones WHERE integration_id=?", integrationID).Scan(&zoneID); err != nil {
		t.Fatal(err)
	}
	objID, _ := id.New()
	r := DNSRecord{ObjID: objID, ZoneID: zoneID, Type: "A", Name: "www.example.com", Value: "192.0.2.1", TTL: 1}
	if err := s.ReserveDNSRecord(ctx, r); err != nil {
		t.Fatal(err)
	}
	r, err = s.DNSRecord(ctx, objID)
	if err != nil {
		t.Fatal(err)
	}
	jobID, _ := id.New()
	args, _ := json.Marshal(map[string]string{"record_id": objID})
	if err := s.CreateJob(ctx, Job{ID: jobID, Verb: "dns.record.create", ObjectKey: "zone:example.com", State: "running", Effectful: true, Args: args}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecoverJobs(ctx, 1); err != nil {
		t.Fatal(err)
	}
	job, err := s.GetJob(ctx, jobID)
	if err != nil || job.State != "failed" || job.Code != "interrupted" || r.Phase != "reserved" || r.Reconciled {
		t.Fatal("interrupted create was requeued")
	}
	p := &dns.Fake{}
	foreign := dns.Record{ID: "foreign", Type: r.Type, Name: r.Name, Value: r.Value, TTL: r.TTL}
	if _, err := p.Create(ctx, "example.com", foreign); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileDNSRecord(ctx, p, "example.com", r); err != ErrDNSOwnership {
		t.Fatalf("foreign record accepted: %v", err)
	}
	conflicted, err := s.DNSRecord(ctx, objID)
	if err != nil || !conflicted.ConflictError.Valid {
		t.Fatal("conflict was not surfaced")
	}
	pending, err := s.DNSPendingRecords(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatal("conflicted record was not excluded from sweep")
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE dns_records SET conflict_error=NULL WHERE obj_id=?", objID); err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(ctx, "example.com", foreign); err != nil {
		t.Fatal(err)
	}
	providerID, err := p.Create(ctx, "example.com", dns.Record{Type: r.Type, Name: r.Name, Value: r.Value, TTL: r.TTL, Comment: dnsComment(objID)})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileDNSCreate(ctx, p, "example.com", r); err != nil {
		t.Fatal(err)
	}
	r, err = s.DNSRecord(ctx, objID)
	if err != nil || r.ProviderRecordID.String != providerID || r.Phase != "created" {
		t.Fatalf("created: %+v %v", r, err)
	}
	if err := s.ReconcileDNSCreate(ctx, p, "example.com", r); err != nil {
		t.Fatal(err)
	}
	records, _ := p.List(ctx, "example.com")
	if len(records) != 1 {
		t.Fatalf("duplicate records: %d", len(records))
	}
	r.Value = "192.0.2.2"
	if err := s.BeginDNSUpdate(ctx, r); err != nil {
		t.Fatal(err)
	}
	r, err = s.DNSRecord(ctx, objID)
	if err != nil || r.Value != "192.0.2.2" || r.Phase != "updating" || r.Reconciled {
		t.Fatalf("update intent: %+v %v", r, err)
	}
	if err := s.ReconcileDNSRecord(ctx, p, "example.com", r); err != nil {
		t.Fatal(err)
	}
	saved, err := s.DNSRecord(ctx, objID)
	if err != nil || saved.Value != r.Value {
		t.Fatalf("update: %+v %v", saved, err)
	}
	if err := s.MarkDNSRecordDeleting(ctx, objID); err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(ctx, "example.com", dns.Record{ID: providerID}); err != nil {
		t.Fatal(err)
	}
	saved, err = s.DNSRecord(ctx, objID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Reconciled || saved.Phase != "deleting" {
		t.Fatal("delete intent was not marked for reconciliation")
	}
	if err := s.DeleteManagedDNSRecord(ctx, p, "example.com", saved); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DNSRecord(ctx, objID); err != sql.ErrNoRows {
		t.Fatalf("record remains: %v", err)
	}
}

func TestDeleteManagedDNSRecordMatchesNameAndTypeWithoutProviderID(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sealed, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	credential, err := sealed.Seal([]byte("token"))
	if err != nil {
		t.Fatal(err)
	}
	integrationID, _ := id.New()
	if err = s.CreateIntegration(ctx, integrationID, "{}", ACMESealed{Nonce: credential.Nonce, Ciphertext: credential.Ciphertext}, map[string]string{"example.com": "zone"}); err != nil {
		t.Fatal(err)
	}
	zone, err := s.DNSZoneByName(ctx, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	p := &dns.Fake{}
	objID, _ := id.New()
	r := DNSRecord{ObjID: objID, ZoneID: zone.ID, Type: "A", Name: "www.example.com", Value: "192.0.2.1", TTL: 1, Phase: "deleting"}
	if err = s.ReserveDNSRecord(ctx, DNSRecord{ObjID: objID, ZoneID: zone.ID, Type: r.Type, Name: r.Name, Value: r.Value, TTL: r.TTL}); err != nil {
		t.Fatal(err)
	}
	if err = s.MarkDNSRecordDeleting(ctx, objID); err != nil {
		t.Fatal(err)
	}
	foreignTXT := dns.Record{ID: "foreign-txt", Type: "TXT", Name: r.Name, Value: "foreign", TTL: 1}
	if _, err = p.Create(ctx, "example.com", foreignTXT); err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteManagedDNSRecord(ctx, p, "example.com", r); err != nil {
		t.Fatalf("different type blocked delete: %v", err)
	}

	objID, _ = id.New()
	r.ObjID = objID
	if err = s.ReserveDNSRecord(ctx, DNSRecord{ObjID: objID, ZoneID: zone.ID, Type: r.Type, Name: r.Name, Value: r.Value, TTL: r.TTL}); err != nil {
		t.Fatal(err)
	}
	if err = s.MarkDNSRecordDeleting(ctx, objID); err != nil {
		t.Fatal(err)
	}
	foreignA := dns.Record{ID: "foreign-a", Type: "A", Name: r.Name, Value: "192.0.2.99", TTL: 1}
	if _, err = p.Create(ctx, "example.com", foreignA); err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteManagedDNSRecord(ctx, p, "example.com", r); !errors.Is(err, ErrDNSOwnership) {
		t.Fatalf("same type did not fail safe: %v", err)
	}
	remaining, _ := p.List(ctx, "example.com")
	if len(remaining) != 2 {
		t.Fatalf("foreign records deleted: %d remain", len(remaining))
	}

	objID, _ = id.New()
	r.ObjID = objID
	if err = s.ReserveDNSRecord(ctx, DNSRecord{ObjID: objID, ZoneID: zone.ID, Type: r.Type, Name: r.Name, Value: r.Value, TTL: r.TTL}); err != nil {
		t.Fatal(err)
	}
	if err = s.MarkDNSRecordDeleting(ctx, objID); err != nil {
		t.Fatal(err)
	}
	ownedTXT := dns.Record{ID: "owned-txt", Type: "TXT", Name: r.Name, Value: "changed", TTL: 1, Comment: dnsComment(objID)}
	if _, err = p.Create(ctx, "example.com", ownedTXT); err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteManagedDNSRecord(ctx, p, "example.com", r); err != nil {
		t.Fatalf("owned record with changed type: %v", err)
	}
	remaining, _ = p.List(ctx, "example.com")
	if len(remaining) != 2 {
		t.Fatalf("owned changed-type record remains: %d records", len(remaining))
	}
}
