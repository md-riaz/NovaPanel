package verbs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"novapanel/internal/agent"
	"novapanel/internal/rpc"
	"novapanel/internal/secret"
	"novapanel/internal/store"
)

func TestBackupTargetValidation(t *testing.T) {
	valid := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	for _, v := range []backupCreateArgs{{RepoID: valid, TargetKind: "site", TargetRef: valid}, {RepoID: valid, TargetKind: "db", TargetRef: valid}, {RepoID: valid, TargetKind: "panel", TargetRef: "panel"}} {
		if e := v.Validate(); e != nil {
			t.Errorf("valid target %+v: %v", v, e)
		}
	}
	for _, v := range []backupCreateArgs{{RepoID: valid, TargetKind: "site", TargetRef: "name"}, {RepoID: valid, TargetKind: "panel", TargetRef: "/etc/passwd"}} {
		if v.Validate() == nil {
			t.Errorf("accepted invalid target %+v", v)
		}
	}
	for _, mode := range []string{"", "check", "read-data"} {
		if e := (&backupVerifyArgs{RepoID: valid, Mode: mode}).Validate(); e != nil {
			t.Errorf("verify mode %q: %v", mode, e)
		}
	}
}

func TestBackupRestoreErrorDoesNotExposeSecret(t *testing.T) {
	err := resticError(errors.New("Bearer restore-secret"), "Backup restore failed")
	got := secret.RedactText(fmt.Sprint(err))
	if strings.Contains(got, "restore-secret") {
		t.Fatalf("secret leaked in restore error: %s", got)
	}
}

func TestBackupRestoreAppliesMaintenanceBeforeAndAfterSwap(t *testing.T) {
	var events []string
	err := backupRestoreWithMaintenance("site", func(enabled bool) error {
		if enabled {
			events = append(events, "maintenance-on")
		} else {
			events = append(events, "maintenance-off")
		}
		return nil
	}, func() error { events = append(events, "nginx-apply"); return nil }, func() error { events = append(events, "swap"); return nil })
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"maintenance-on", "nginx-apply", "swap", "maintenance-off", "nginx-apply"}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events=%v want=%v", events, want)
	}
}

func TestBackupRestoreConfirmAndRegistryContract(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const siteID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	const dbID = "01ARZ3NDEKTSV4RRFFQ69G5FAC"
	if err = s.Tx(ctx, func(tx *sql.Tx) error {
		if _, e := tx.ExecContext(ctx, `INSERT INTO sites(id,name,type,docroot,created,updated) VALUES(?,?,?,?,?,?)`, siteID, "example.test", "php", "/srv/example", 1, 1); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx, `INSERT INTO repos(id,name,kind,role,location,created) VALUES(?,?,?,?,?,?)`, "01ARZ3NDEKTSV4RRFFQ69G5FAA", "restore", "local", "site", "/repo", 1); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx, `INSERT INTO databases(id,name,site_id,created) VALUES(?,?,?,?)`, dbID, "sample_db", siteID, 1); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx, `INSERT INTO backups(id,repo_id,target_kind,target_ref,snapshot_id,bytes,state,created) VALUES(?,?,?,?,?,?,?,?)`, "01ARZ3NDEKTSV4RRFFQ69G5FABB", "01ARZ3NDEKTSV4RRFFQ69G5FAA", "site", siteID, "snap", 1, "complete", 1); e != nil {
			return e
		}
		return tx.QueryRowContext(ctx, `INSERT INTO backups(id,repo_id,target_kind,target_ref,snapshot_id,bytes,state,created) VALUES(?,?,?,?,?,?,?,?) RETURNING id`, "01ARZ3NDEKTSV4RRFFQ69G5FABC", "01ARZ3NDEKTSV4RRFFQ69G5FAA", "db", dbID, "snap-db", 1, "complete", 2).Scan(new(string))
	}); err != nil {
		t.Fatal(err)
	}
	a := &agent.Agent{Store: s}
	_, err = backupRestore(ctx, a, &backupRestoreArgs{BackupID: "01ARZ3NDEKTSV4RRFFQ69G5FABB", Confirm: "wrong"})
	var coded *rpc.CodedError
	if !errors.As(err, &coded) || coded.Code != "invalid_argument" {
		t.Fatalf("confirm err=%v", err)
	}
	key, err := rpc.Registry["backup.restore"].ResolveObjectKey(ctx, a, &backupRestoreArgs{BackupID: "01ARZ3NDEKTSV4RRFFQ69G5FABB"})
	if err != nil || key != "site:"+siteID {
		t.Fatalf("object key=%q err=%v", key, err)
	}
	key, err = rpc.Registry["backup.restore"].ResolveObjectKey(ctx, a, &backupRestoreArgs{BackupID: "01ARZ3NDEKTSV4RRFFQ69G5FABC"})
	if err != nil || key != "db:"+dbID {
		t.Fatalf("database object key=%q err=%v", key, err)
	}
	v := rpc.Registry["backup.restore"]
	if v.Scope != "backups:restore" || !v.MFA || !v.Slow || !v.Effectful {
		t.Fatalf("restore registry contract=%+v", v)
	}
}

func TestBackupListFilters(t *testing.T) {
	ctx := context.Background()
	repoID := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	s, e := store.Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = s.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO repos(id,name,kind,role,location,created) VALUES(?,?,?,?,?,?)`, repoID, "r", "local", "site", "/repo", 1)
		return err
	}); e != nil {
		t.Fatal(e)
	}
	for _, b := range []store.Backup{{ID: "a", RepoID: repoID, SnapshotID: "snap-a", TargetKind: "site", TargetRef: "site", Bytes: 1, State: "complete", Created: 10}, {ID: "b", RepoID: repoID, SnapshotID: "snap-b", TargetKind: "db", TargetRef: "db", Bytes: 2, State: "complete", Created: 20}} {
		if e = s.RecordBackup(ctx, b); e != nil {
			t.Fatal(e)
		}
	}
	out, e := backupList(ctx, &agent.Agent{Store: s}, &backupListArgs{RepoID: repoID, TargetRef: "site"})
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(out)
	var got struct {
		Backups []map[string]any `json:"backups"`
	}
	if json.Unmarshal(raw, &got) != nil || len(got.Backups) != 1 || got.Backups[0]["snapshot_id"] != "snap-a" {
		t.Fatalf("unexpected filtered response %s", raw)
	}
}
