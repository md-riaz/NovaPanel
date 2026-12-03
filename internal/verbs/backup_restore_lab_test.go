package verbs

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"novapanel/internal/agent"
	"novapanel/internal/audit"
	"novapanel/internal/database"
	"novapanel/internal/exec"
	"novapanel/internal/jobs"
	"novapanel/internal/restic"
	"novapanel/internal/rpc"
	"novapanel/internal/secret"
	"novapanel/internal/store"
)

func TestBackupRestoreDisposableLab(t *testing.T) {
	if os.Getenv("NOVAPANEL_PHASE6_RESTORE_LAB") != "1" {
		t.Skip("requires disposable Phase 6 restore lab")
	}
	if os.Getenv("NOVAPANEL_MARIADB_DISPOSABLE") != "network-none" {
		t.Fatal("explicit disposable network-none fixture assertion required")
	}
	marker, err := os.ReadFile("/run/novapanel-phase6-fixture")
	if err != nil || strings.TrimSpace(string(marker)) != "disposable-network-none" {
		t.Fatal("disposable fixture marker missing")
	}

	ctx := context.Background()
	runner := labRestoreRunner{t: t}
	if err = database.Bootstrap(ctx, runner); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	repoPath := filepath.Join(root, "repo")
	password := "phase6-disposable-password"
	client := restic.New(runner)
	if err = client.Init(ctx, restic.Repo{Kind: "local", Location: repoPath}, password, restic.Credentials{}); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(root, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	auditLog, err := audit.Open(st, filepath.Join(root, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer auditLog.Close()
	sealer, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	const (
		repoID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
		dbID   = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
		dbName = "phase6_restore_lab"
	)
	sealed, err := sealer.Seal([]byte(password))
	if err != nil {
		t.Fatal(err)
	}
	if err = st.Tx(ctx, func(tx *sql.Tx) error {
		if _, e := tx.ExecContext(ctx, `INSERT INTO repos(id,name,kind,role,location,created) VALUES(?,?,?,?,?,?)`, repoID, "lab", "local", "site", repoPath, 1); e != nil {
			return e
		}
		if _, e := tx.ExecContext(ctx, `INSERT INTO secrets(id,name,nonce,ciphertext,created) VALUES(?,?,?,?,?)`, "repo-secret", "repo:"+repoID+":password", sealed.Nonce, sealed.Ciphertext, 1); e != nil {
			return e
		}
		_, e := tx.ExecContext(ctx, `INSERT INTO databases(id,name,engine,created) VALUES(?,?,'mariadb',?)`, dbID, dbName, 1)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if err = st.CreateJob(ctx, store.Job{ID: "repo-create-lab", Verb: "repo.create", ObjectKey: "repo:" + repoID, State: "done", Created: 1}); err != nil {
		t.Fatal(err)
	}
	if err = labSQL(ctx, runner, fmt.Sprintf("CREATE DATABASE `%s`; INSERT INTO novapanel.managed_objects(kind,name,obj_id,phase,created_at) VALUES('schema','%s','%s','created',0); CREATE TABLE `%s`.sentinel(value INT NOT NULL); INSERT INTO `%s`.sentinel VALUES(41);", dbName, dbName, dbID, dbName, dbName)); err != nil {
		t.Fatal(err)
	}
	defer labSQL(ctx, runner, fmt.Sprintf("DROP DATABASE IF EXISTS `%s`; DROP DATABASE IF EXISTS `%s__old`; DELETE FROM novapanel.managed_objects WHERE obj_id='%s';", dbName, dbName, dbID))

	a := agent.New()
	a.Store, a.Secret, a.Exec, a.Audit = st, sealer, runner, auditLog
	a.Jobs = jobs.NewQueue(st, sealer, auditLog)
	server := rpc.NewServer(a)
	caller := rpc.WithCaller(ctx, rpc.Caller{Kind: "user", Role: "admin", Session: "phase6-lab", MFAat: time.Now().UnixMilli(), Scopes: []string{"backups:restore"}})

	badSnapshot := labDBSnapshot(t, ctx, runner, repoPath, password, dbName, "SELECT 'not a restorable dump';\n")
	badBackup := "01ARZ3NDEKTSV4RRFFQ69G5FAX"
	if err = st.RecordBackup(ctx, store.Backup{ID: badBackup, RepoID: repoID, SnapshotID: badSnapshot, TargetKind: "db", TargetRef: dbID, State: "complete", Created: 2}); err != nil {
		t.Fatal(err)
	}
	wrong := server.Dispatch(caller, rpc.Request{Verb: "backup.restore", Args: json.RawMessage(`{"backup_id":"` + badBackup + `","confirm":"wrong"}`)})
	if wrong.OK || wrong.Code != "invalid_argument" {
		t.Fatalf("typed confirmation was not enforced: %+v", wrong)
	}
	before, err := st.Backups(ctx, repoID, dbID)
	if err != nil {
		t.Fatal(err)
	}
	badJob := dispatchRestoreLab(t, ctx, server, st, caller, badBackup, dbName)
	restoreErr := server.ExecuteJob(ctx, &badJob)
	if restoreErr == nil {
		t.Fatal("malformed backup unexpectedly restored")
	}
	if got := labScalar(t, ctx, runner, "SELECT value FROM `"+dbName+"`.sentinel;"); got != "41" {
		t.Fatalf("malformed restore changed live data: %s", got)
	}
	after, err := st.Backups(ctx, repoID, dbID)
	if err != nil || len(after) != len(before)+1 {
		t.Fatalf("pre-restore safety snapshot missing: before=%d after=%d restore=%v list=%v", len(before), len(after), restoreErr, err)
	}

	goodSnapshot, _, err := client.BackupDBStream(ctx, restic.Repo{Kind: "local", Location: repoPath}, password, restic.Credentials{}, dbName, "phase6-lab")
	if err != nil {
		t.Fatal(err)
	}
	goodBackup := "01ARZ3NDEKTSV4RRFFQ69G5FAY"
	if err = st.RecordBackup(ctx, store.Backup{ID: goodBackup, RepoID: repoID, SnapshotID: goodSnapshot, TargetKind: "db", TargetRef: dbID, State: "complete", Created: 3}); err != nil {
		t.Fatal(err)
	}
	if err = labSQL(ctx, runner, "UPDATE `"+dbName+"`.sentinel SET value=99;"); err != nil {
		t.Fatal(err)
	}
	goodJob := dispatchRestoreLab(t, ctx, server, st, caller, goodBackup, dbName)
	if err = server.ExecuteJob(ctx, &goodJob); err != nil {
		t.Fatal(err)
	}
	if got := labScalar(t, ctx, runner, "SELECT value FROM `"+dbName+"`.sentinel;"); got != "41" {
		t.Fatalf("scratch swap did not restore snapshot: %s", got)
	}
}

func dispatchRestoreLab(t *testing.T, ctx context.Context, server *rpc.Server, st *store.Store, caller context.Context, backupID, confirm string) jobs.Job {
	t.Helper()
	reply := server.Dispatch(caller, rpc.Request{Verb: "backup.restore", Args: json.RawMessage(`{"backup_id":"` + backupID + `","confirm":"` + confirm + `"}`)})
	if !reply.OK {
		t.Fatalf("restore admission: %+v", reply)
	}
	enqueued := reply.Data.(jobs.EnqueueResult)
	job, err := st.StartJob(ctx, enqueued.Job.ID, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func labDBSnapshot(t *testing.T, ctx context.Context, runner exec.Runner, repoPath, password, dbName, dump string) string {
	t.Helper()
	dir := t.TempDir()
	passwordFile := filepath.Join(dir, "password")
	if err := os.WriteFile(passwordFile, []byte(password), 0600); err != nil {
		t.Fatal(err)
	}
	out, stderr, code, err := runner.Run(ctx, "/usr/bin/restic", []string{"-r", repoPath, "backup", "--json", "--stdin", "--stdin-filename", dbName + ".sql"}, exec.RunOpts{Env: []string{"HOME=" + dir, "RESTIC_PASSWORD_FILE=" + passwordFile}, Stdin: bytes.NewBufferString(dump)})
	if err != nil || code != 0 {
		t.Fatalf("invalid snapshot creation failed: code=%d err=%v stderr=%s", code, err, stderr)
	}
	var summary struct {
		MessageType string `json:"message_type"`
		SnapshotID  string `json:"snapshot_id"`
	}
	for _, line := range bytes.Split(out, []byte("\n")) {
		var row struct {
			MessageType string `json:"message_type"`
			SnapshotID  string `json:"snapshot_id"`
		}
		if json.Unmarshal(line, &row) == nil && row.MessageType == "summary" {
			summary = row
		}
	}
	if summary.SnapshotID == "" {
		t.Fatalf("invalid snapshot returned no ID: %s", out)
	}
	return summary.SnapshotID
}

func labSQL(ctx context.Context, runner exec.Runner, statement string) error {
	_, _, code, err := runner.Run(ctx, "/usr/bin/mariadb", []string{"--no-defaults", "--protocol=socket", "--user=root"}, exec.RunOpts{Stdin: strings.NewReader(statement)})
	if err != nil || code != 0 {
		return fmt.Errorf("mariadb statement failed: code=%d err=%v", code, err)
	}
	return nil
}

func labScalar(t *testing.T, ctx context.Context, runner exec.Runner, statement string) string {
	t.Helper()
	out, _, code, err := runner.Run(ctx, "/usr/bin/mariadb", []string{"--no-defaults", "--protocol=socket", "--user=root", "--batch", "--skip-column-names"}, exec.RunOpts{Stdin: strings.NewReader(statement)})
	if err != nil || code != 0 {
		t.Fatalf("mariadb query failed: code=%d err=%v", code, err)
	}
	return strings.TrimSpace(string(out))
}

type labRestoreRunner struct{ t *testing.T }

func (r labRestoreRunner) Run(ctx context.Context, program string, args []string, opts exec.RunOpts) ([]byte, []byte, int, error) {
	out, stderr, code, err := (exec.Real{}).Run(ctx, program, args, opts)
	if code != 0 || err != nil {
		r.t.Logf("%s %v: code=%d err=%v stderr=%s", program, args, code, err, stderr)
	}
	return out, stderr, code, err
}
