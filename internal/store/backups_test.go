package store

import (
	"context"
	"encoding/json"
	"testing"
)

func TestBackupRowsFilterAndOrdering(t *testing.T) {
	ctx := context.Background()
	s, e := Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if _, e = s.db.ExecContext(ctx, `INSERT INTO repos(id,name,kind,role,location,created) VALUES('repo1','r','local','site','/repo',1)`); e != nil {
		t.Fatal(e)
	}
	for _, b := range []Backup{{ID: "a", RepoID: "repo1", SnapshotID: "snap-a", TargetKind: "site", TargetRef: "site1", Bytes: 12, State: "complete", Created: 10}, {ID: "b", RepoID: "repo1", SnapshotID: "snap-b", TargetKind: "db", TargetRef: "db1", Bytes: 24, State: "complete", Created: 20}, {ID: "c", RepoID: "repo1", TargetKind: "site", TargetRef: "site1", State: "failed", Created: 30}} {
		if e = s.RecordBackup(ctx, b); e != nil {
			t.Fatal(e)
		}
	}
	rows, e := s.Backups(ctx, "repo1", "site1")
	if e != nil || len(rows) != 1 || rows[0].ID != "a" {
		t.Fatalf("rows=%+v err=%v", rows, e)
	}
	rows, e = s.Backups(ctx, "", "")
	if e != nil || len(rows) != 2 || rows[0].ID != "b" {
		t.Fatalf("all rows=%+v err=%v", rows, e)
	}
}

func TestUnresolvedPanelBackupTracksRecoveryDisposition(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	j := Job{ID: "panel-job", Verb: "panel.backup_config", ObjectKey: "panel", Effectful: true, Args: json.RawMessage(`{"repo_id":"repo1"}`), State: "queued"}
	if err = s.CreateJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if unresolved, e := s.HasUnresolvedPanelBackup(ctx, "repo1"); e != nil || unresolved {
		t.Fatalf("queued job vetoed deletion: unresolved=%v err=%v", unresolved, e)
	}
	j, err = s.GetJob(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	j.State, j.Code = "failed", "interrupted"
	if err = s.UpdateJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if unresolved, e := s.HasUnresolvedPanelBackup(ctx, "repo1"); e != nil || !unresolved {
		t.Fatalf("pending recovery not protected: unresolved=%v err=%v", unresolved, e)
	}
	j.State, j.Code = "done", ""
	if err = s.UpdateJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if unresolved, e := s.HasUnresolvedPanelBackup(ctx, "repo1"); e != nil || unresolved {
		t.Fatalf("recovered job retained veto: unresolved=%v err=%v", unresolved, e)
	}
}
