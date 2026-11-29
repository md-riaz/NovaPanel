package verbs

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"novapanel/internal/agent"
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
