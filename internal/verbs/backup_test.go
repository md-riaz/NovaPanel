package verbs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"novapanel/internal/agent"
	"novapanel/internal/exec"
	"novapanel/internal/jobs"
	"novapanel/internal/rpc"
	"novapanel/internal/rpcerr"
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
	create := rpc.Registry["backup.create"]
	if create.ObjectKey(&backupCreateArgs{RepoID: valid}) != "repo:"+valid || create.JobObjectKey(&backupJobArgs{RepoID: valid}) != "repo:"+valid {
		t.Fatal("backup.create does not use the repo lock namespace")
	}
	verify := rpc.Registry["backup.verify"]
	if verify.ObjectKey(&backupVerifyArgs{RepoID: valid}) != "repo:"+valid || verify.JobObjectKey(&backupVerifyJobArgs{RepoID: valid}) != "repo:"+valid {
		t.Fatal("backup.verify does not use the repo lock namespace")
	}
}

type backupRecoveryRunner struct{ args []string }

func (r *backupRecoveryRunner) Run(_ context.Context, _ string, args []string, _ exec.RunOpts) ([]byte, []byte, int, error) {
	r.args = append([]string(nil), args...)
	if len(args) > 2 && args[2] == "snapshots" {
		return []byte(`[{"id":"snapshot-db","summary":{"total_bytes_processed":456}}]`), nil, 0, nil
	}
	return nil, nil, 0, errors.New("unexpected Restic command")
}

func seedBackupRepo(t *testing.T, ctx context.Context, s *store.Store, seal *secret.Sealer, repoID, state string) {
	t.Helper()
	password, err := seal.Seal([]byte("repo-password"))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO repos(id,name,kind,role,location,created) VALUES(?,?,?,?,?,?)`, repoID, "repo", "local", "panel", "/repo", 1); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO secrets(id,name,nonce,ciphertext,created) VALUES(?,?,?,?,?)`, "secret-"+repoID, "repo:"+repoID+":password", password.Nonce, password.Ciphertext, 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err = s.CreateJob(ctx, store.Job{ID: "repo-job-" + repoID, Verb: "repo.create", ObjectKey: "repo:" + repoID, State: state, Created: 1}); err != nil {
		t.Fatal(err)
	}
}

func TestInterruptedDBBackupReconcilesTaggedSnapshot(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	seal, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repoID, backupID := "01ARZ3NDEKTSV4RRFFQ69G5FAV", "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	seedBackupRepo(t, ctx, s, seal, repoID, "done")
	if err = s.RecordBackup(ctx, store.Backup{ID: backupID, RepoID: repoID, TargetKind: "db", TargetRef: "01ARZ3NDEKTSV4RRFFQ69G5FAY", State: "running", Created: 1}); err != nil {
		t.Fatal(err)
	}
	jobArgs, _ := json.Marshal(backupJobArgs{BackupID: backupID, RepoID: repoID, TargetKind: "db", TargetRef: "01ARZ3NDEKTSV4RRFFQ69G5FAY"})
	if err = s.CreateJob(ctx, store.Job{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAZ", Verb: "backup.create", Args: jobArgs, ObjectKey: "backup:" + repoID, State: "failed", Code: "interrupted", Effectful: true}); err != nil {
		t.Fatal(err)
	}
	runner := &backupRecoveryRunner{}
	a := &agent.Agent{Store: s, Secret: seal, Exec: runner, Jobs: jobs.NewQueue(s, seal, nil)}
	if err = ReconcileBackups(ctx, a); err != nil {
		t.Fatal(err)
	}
	got, err := s.Backup(ctx, backupID)
	if err != nil || got.State != "complete" || got.SnapshotID != "snapshot-db" || got.Bytes != 456 {
		t.Fatalf("backup=%+v err=%v", got, err)
	}
	if !strings.Contains(fmt.Sprint(runner.args), "--tag backup-id:"+backupID) {
		t.Fatalf("snapshot query omitted durable tag: %v", runner.args)
	}
}

func TestQueuedBackupRechecksRepoReadinessWithoutExternalEffect(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, state string
		deleteRepo  bool
	}{{"pending", "queued", false}, {"deleted", "done", true}} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := store.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			seal, _ := secret.New(make([]byte, 32))
			repoID := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
			seedBackupRepo(t, ctx, s, seal, repoID, tc.state)
			if tc.deleteRepo {
				if err = s.DeleteRepo(ctx, repoID); err != nil {
					t.Fatal(err)
				}
			}
			runner := &backupRecoveryRunner{}
			a := &agent.Agent{Store: s, Secret: seal, Exec: runner, Jobs: jobs.NewQueue(s, seal, nil)}
			args, _ := json.Marshal(backupJobArgs{BackupID: "01ARZ3NDEKTSV4RRFFQ69G5FAW", RepoID: repoID, TargetKind: "db", TargetRef: "01ARZ3NDEKTSV4RRFFQ69G5FAX"})
			err = backupCreateExec(ctx, a, &jobs.Job{ObjectKey: "repo:" + repoID, Args: args})
			var coded *rpcerr.CodedError
			if !errors.As(err, &coded) || coded.Code != "precondition_failed" || len(runner.args) != 0 {
				t.Fatalf("err=%v external calls=%v", err, runner.args)
			}
			args, _ = json.Marshal(backupVerifyJobArgs{RepoID: repoID, Mode: "check"})
			err = backupVerifyExec(ctx, a, &jobs.Job{ObjectKey: "repo:" + repoID, Args: args})
			if !errors.As(err, &coded) || coded.Code != "precondition_failed" || len(runner.args) != 0 {
				t.Fatalf("verify err=%v external calls=%v", err, runner.args)
			}
		})
	}
}

func TestBackupAdmissionRequiresReadyRepo(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	seal, _ := secret.New(make([]byte, 32))
	repoID := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	seedBackupRepo(t, ctx, s, seal, repoID, "queued")
	a := &agent.Agent{Store: s}
	for _, call := range []func() error{
		func() error {
			_, err := backupCreate(ctx, a, &backupCreateArgs{RepoID: repoID, TargetKind: "panel", TargetRef: "panel"})
			return err
		},
		func() error { _, err := backupVerify(ctx, a, &backupVerifyArgs{RepoID: repoID}); return err },
	} {
		err = call()
		var coded *rpcerr.CodedError
		if !errors.As(err, &coded) || coded.Code != "precondition_failed" {
			t.Fatalf("pending repo admitted: %v", err)
		}
	}
	_, err = backupVerify(ctx, a, &backupVerifyArgs{RepoID: "01ARZ3NDEKTSV4RRFFQ69G5FAX"})
	var coded *rpcerr.CodedError
	if !errors.As(err, &coded) || coded.Code != "not_found" {
		t.Fatalf("missing repo admission error: %v", err)
	}
}

func TestRepoDeleteWaitsForRecoveryAndRefusesRunningIntent(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	seal, _ := secret.New(make([]byte, 32))
	repoID := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	seedBackupRepo(t, ctx, s, seal, repoID, "done")
	if err = s.RecordBackup(ctx, store.Backup{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAW", RepoID: repoID, TargetKind: "db", TargetRef: "db", State: "running", Created: 1}); err != nil {
		t.Fatal(err)
	}
	q := jobs.NewQueue(s, seal, nil)
	a := &agent.Agent{Store: s, Jobs: q}
	release, err := q.LockRepo(ctx, repoID)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := repoDelete(ctx, a, &repoDeleteArgs{RepoID: repoID})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("delete bypassed recovery lock: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	release()
	err = <-done
	var coded *rpcerr.CodedError
	if !errors.As(err, &coded) || coded.Code != "precondition_failed" {
		t.Fatalf("delete did not preserve unresolved intent: %v", err)
	}
	if _, err = s.RepoByID(ctx, repoID); err != nil {
		t.Fatalf("repo was deleted: %v", err)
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
