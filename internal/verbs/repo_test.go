package verbs_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"novapanel/internal/agent"
	"novapanel/internal/audit"
	"novapanel/internal/exec"
	"novapanel/internal/jobs"
	"novapanel/internal/rpc"
	"novapanel/internal/secret"
	"novapanel/internal/store"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type resticTestRunner struct {
	calls                    int
	args                     []string
	password, access, secret string
	mode                     os.FileMode
	initCode, verifyCode     int
	bundlePath               string
	bundleErr                error
}

func (r *resticTestRunner) Run(_ context.Context, _ string, args []string, o exec.RunOpts) ([]byte, []byte, int, error) {
	r.calls++
	r.args = append([]string(nil), args...)
	for _, e := range o.Env {
		if strings.HasPrefix(e, "RESTIC_PASSWORD_FILE=") {
			p := strings.TrimPrefix(e, "RESTIC_PASSWORD_FILE=")
			st, err := os.Stat(p)
			if err == nil {
				r.mode = st.Mode().Perm()
			}
			b, _ := os.ReadFile(p)
			r.password = string(b)
		}
		if strings.HasPrefix(e, "AWS_ACCESS_KEY_ID=") {
			r.access = strings.TrimPrefix(e, "AWS_ACCESS_KEY_ID=")
		}
		if strings.HasPrefix(e, "AWS_SECRET_ACCESS_KEY=") {
			r.secret = strings.TrimPrefix(e, "AWS_SECRET_ACCESS_KEY=")
		}
	}
	if len(args) >= 2 && args[len(args)-2] == "cat" && args[len(args)-1] == "config" {
		if r.verifyCode != 0 {
			return nil, nil, r.verifyCode, errors.New("exit")
		}
		return nil, nil, 0, nil
	}
	for _, arg := range args {
		if arg == "backup" {
			r.bundlePath = args[len(args)-1]
			r.bundleErr = inspectSelfBackup(r.bundlePath, r.password)
			return []byte(`{"message_type":"summary","snapshot_id":"snapshot-123"}`), nil, 0, nil
		}
		if arg == "snapshots" {
			return []byte(`[{"id":"snapshot-recovered"}]`), nil, 0, nil
		}
	}
	if r.calls > 1 {
		return nil, []byte("repository already initialized"), max(r.initCode, 1), errors.New("exit")
	}
	return nil, nil, 0, nil
}

func inspectSelfBackup(root, password string) error {
	st, err := os.Stat(root)
	if err != nil {
		return err
	}
	if st.Mode().Perm() != 0700 {
		return errors.New("staging directory not mode 0700")
	}
	for _, p := range []string{"panel.db", "agent.toml", "seal.key", "acme/acme:account:staging.json"} {
		st, err := os.Stat(filepath.Join(root, p))
		if err != nil {
			return err
		}
		if st.Mode().Perm() != 0600 {
			return errors.New("staged file not mode 0600: " + p)
		}
	}
	return filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), password) {
			return errors.New("repo password present in bundle")
		}
		return nil
	})
}

func TestRepoCreateListDeleteAndClaim(t *testing.T) {
	ctx := context.Background()
	s, e := store.Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	log, e := audit.Open(s, filepath.Join(t.TempDir(), "audit"))
	if e != nil {
		t.Fatal(e)
	}
	defer log.Close()
	seal, e := secret.New(make([]byte, 32))
	if e != nil {
		t.Fatal(e)
	}
	a := agent.New()
	a.Store = s
	a.Audit = log
	a.Secret = seal
	a.Jobs = jobs.NewQueue(s, seal, log)
	if e = a.Jobs.PrepareOperations(ctx); e != nil {
		t.Fatal(e)
	}
	runner := &resticTestRunner{}
	a.Exec = runner
	now := time.Now().UnixMilli()
	caller := rpc.Caller{Kind: "user", Role: "admin", Session: "owner", MFAat: now, Scopes: []string{"backups:write", "backups:read"}}
	server := rpc.NewServer(a)
	for _, raw := range []string{
		`{"name":"wrong-s3","kind":"s3","location":"sftp:user@host:/repo","creds":{"aws_access_key_id":"key","aws_secret_access_key":"secret"}}`,
		`{"name":"wrong-sftp","kind":"sftp","location":"s3:bucket/repo","creds":{"ssh_key":"key"}}`,
	} {
		bad := server.Dispatch(rpc.WithCaller(ctx, caller), rpc.Request{Verb: "repo.create", Args: json.RawMessage(raw)})
		if bad.OK || bad.Code != "invalid_argument" || runner.calls != 0 {
			t.Fatalf("mismatched backend location accepted: %+v", bad)
		}
	}
	reply := server.Dispatch(rpc.WithCaller(ctx, caller), rpc.Request{Verb: "repo.create", Args: json.RawMessage(`{"name":"primary","kind":"local","location":"/srv/restic/primary","role":"panel"}`)})
	if !reply.OK {
		t.Fatalf("create admission: %+v", reply)
	}
	queued := reply.Data.(jobs.EnqueueResult)
	job, e := s.StartJob(ctx, queued.Job.ID, now)
	if e != nil {
		t.Fatal(e)
	}
	if e = server.ExecuteJob(ctx, &job); e != nil {
		t.Fatalf("create execution: %v", e)
	}
	if runner.password == "" || runner.mode != 0600 {
		t.Fatalf("password temp custody: mode=%o password=%q", runner.mode, runner.password)
	}
	for _, x := range runner.args {
		if strings.Contains(x, runner.password) {
			t.Fatalf("password argv leak: %#v", runner.args)
		}
	}
	var result map[string]string
	if json.Unmarshal(job.Result, &result) != nil || result["repo_id"] == "" {
		t.Fatalf("job result: %s", job.Result)
	}
	password := runner.password
	if e = server.ExecuteJob(ctx, &job); e != nil {
		t.Fatalf("replay: %v", e)
	}
	if runner.password != password || runner.calls != 3 {
		t.Fatalf("replay password changed or init not replayed: calls=%d", runner.calls)
	}
	job.State = "done"
	if e = s.UpdateJob(ctx, job); e != nil {
		t.Fatal(e)
	}
	runner.initCode, runner.verifyCode = 3, 12
	failed := server.Dispatch(rpc.WithCaller(ctx, caller), rpc.Request{Verb: "repo.create", Args: json.RawMessage(`{"name":"failed-init","kind":"local","location":"/srv/restic/failed"}`)})
	if !failed.OK {
		t.Fatalf("failed repo admission: %+v", failed)
	}
	failedJob := failed.Data.(jobs.EnqueueResult).Job
	failedJob, e = s.StartJob(ctx, failedJob.ID, now)
	if e != nil {
		t.Fatal(e)
	}
	if e = server.ExecuteJob(ctx, &failedJob); e == nil {
		t.Fatal("failed init unexpectedly succeeded")
	}
	failedJob.State = "failed"
	failedJob.Code = "precondition_failed"
	if e = s.UpdateJob(ctx, failedJob); e != nil {
		t.Fatal(e)
	}
	failedRepoID := strings.TrimPrefix(failedJob.ObjectKey, "repo:")
	if r, err := s.RepoByID(ctx, failedRepoID); err != nil || r.Status != "failed" {
		t.Fatalf("failed reservation lost or usable: %+v %v", r, err)
	}
	if retained, err := s.RepoSecrets(ctx, failedRepoID); err != nil || len(retained.Password.Ciphertext) == 0 {
		t.Fatalf("failed reservation credential was lost: present=%v err=%v", len(retained.Password.Ciphertext) != 0, err)
	}
	if j, err := s.GetJob(ctx, failedJob.ID); err != nil || j.State != "failed" || j.Code != "precondition_failed" {
		t.Fatalf("failed init job evidence: %+v %v", j, err)
	}
	runner.initCode, runner.verifyCode = 0, 0
	claimed := server.Dispatch(rpc.WithCaller(ctx, caller), rpc.Request{Verb: "job.claim", Args: json.RawMessage(`{"job_id":"` + job.ID + `","claim":"` + queued.ClaimToken + `"}`)})
	if !claimed.OK {
		t.Fatalf("claim: %+v", claimed)
	}
	claimBytes, _ := json.Marshal(claimed.Data)
	if !strings.Contains(string(claimBytes), password) {
		t.Fatalf("claim omitted password: %s", claimBytes)
	}
	for _, tc := range []struct {
		name, kind, location, creds, wanted, other string
	}{
		{"s3-store", "s3", "s3:https://s3.example/bucket", `"creds":{"aws_access_key_id":"access","aws_secret_access_key":"secret"}`, "s3", "sftp"},
		{"sftp-store", "sftp", "sftp:backup@host:/repo", `"creds":{"ssh_key":"PRIVATE KEY DATA"}`, "sftp", "s3"},
	} {
		args := `{"name":"` + tc.name + `","kind":"` + tc.kind + `","location":"` + tc.location + `",` + tc.creds + `}`
		created := server.Dispatch(rpc.WithCaller(ctx, caller), rpc.Request{Verb: "repo.create", Args: json.RawMessage(args)})
		if !created.OK {
			t.Fatalf("%s admission: %+v", tc.kind, created)
		}
		queuedRepo := created.Data.(jobs.EnqueueResult)
		repoJob, err := s.StartJob(ctx, queuedRepo.Job.ID, now)
		if err != nil {
			t.Fatal(err)
		}
		if err = server.ExecuteJob(ctx, &repoJob); err != nil {
			t.Fatalf("%s init: %v", tc.kind, err)
		}
		repoJob.State = "done"
		if err = s.UpdateJob(ctx, repoJob); err != nil {
			t.Fatal(err)
		}
		var repoResult map[string]string
		if err = json.Unmarshal(repoJob.Result, &repoResult); err != nil {
			t.Fatal(err)
		}
		for _, secretKind := range []string{tc.wanted, tc.other} {
			var count int
			err = s.Tx(ctx, func(tx *sql.Tx) error {
				return tx.QueryRowContext(ctx, `SELECT count(*) FROM secrets WHERE name=?`, "repo:"+repoResult["repo_id"]+":"+secretKind).Scan(&count)
			})
			if err != nil {
				t.Fatal(err)
			}
			if (secretKind == tc.wanted && count != 1) || (secretKind == tc.other && count != 0) {
				t.Fatalf("%s credential sealed as %s: count=%d", tc.kind, secretKind, count)
			}
		}
	}
	list := server.Dispatch(rpc.WithCaller(ctx, caller), rpc.Request{Verb: "repo.list", Args: json.RawMessage(`{}`)})
	if !list.OK {
		t.Fatalf("list: %+v", list)
	}
	raw, _ := json.Marshal(list.Data)
	if strings.Contains(string(raw), runner.password) || strings.Contains(string(raw), "aws_secret_access_key") {
		t.Fatalf("secret in repo.list: %s", raw)
	}
	var listed struct {
		Repos []struct{ Name, Status string }
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	status := make(map[string]string, len(listed.Repos))
	for _, r := range listed.Repos {
		status[r.Name] = r.Status
	}
	if status["primary"] != "ready" || status["failed-init"] != "failed" {
		t.Fatalf("repo readiness not exposed: %#v", status)
	}
	denied := server.Dispatch(rpc.WithCaller(ctx, rpc.Caller{Kind: "user", Role: "admin", Session: "owner"}), rpc.Request{Verb: "repo.delete", Args: json.RawMessage(`{"repo_id":"` + result["repo_id"] + `"}`)})
	if denied.Code != "forbidden" {
		t.Fatalf("delete without MFA: %+v", denied)
	}
	if e = s.RecordBackup(ctx, store.Backup{ID: "backup1", RepoID: result["repo_id"], TargetKind: "db", TargetRef: "db1", State: "complete", SnapshotID: "snap1", Created: now}); e != nil {
		t.Fatalf("record backup: %v", e)
	}
	del := server.Dispatch(rpc.WithCaller(ctx, caller), rpc.Request{Verb: "repo.delete", Args: json.RawMessage(`{"repo_id":"` + result["repo_id"] + `"}`)})
	if !del.OK {
		t.Fatalf("delete: %+v", del)
	}
	if _, e = s.RepoByID(ctx, result["repo_id"]); !errors.Is(e, sql.ErrNoRows) {
		t.Fatalf("repo remains or lookup failed: %v", e)
	}
	queuedCreate := server.Dispatch(rpc.WithCaller(ctx, caller), rpc.Request{Verb: "repo.create", Args: json.RawMessage(`{"name":"queued-after-delete","kind":"local","location":"/srv/restic/queued"}`)})
	if !queuedCreate.OK {
		t.Fatalf("queued create admission: %+v", queuedCreate)
	}
	queuedRepo := queuedCreate.Data.(jobs.EnqueueResult)
	reservationID := strings.TrimPrefix(queuedRepo.Job.ObjectKey, "repo:")
	panelRecovery := store.Job{ID: "panel-recovery", Verb: "panel.backup_config", ObjectKey: "panel", Effectful: true, Args: json.RawMessage(`{"repo_id":"` + reservationID + `"}`), State: "failed", Code: "interrupted"}
	if err = s.CreateJob(ctx, panelRecovery); err != nil {
		t.Fatal(err)
	}
	queuedDelete := server.Dispatch(rpc.WithCaller(ctx, caller), rpc.Request{Verb: "repo.delete", Args: json.RawMessage(`{"repo_id":"` + reservationID + `"}`)})
	if queuedDelete.Code != "precondition_failed" {
		t.Fatalf("delete ignored panel recovery: %+v", queuedDelete)
	}
	panelRecovery.State, panelRecovery.Code = "done", ""
	if err = s.UpdateJob(ctx, panelRecovery); err != nil {
		t.Fatal(err)
	}
	queuedDelete = server.Dispatch(rpc.WithCaller(ctx, caller), rpc.Request{Verb: "repo.delete", Args: json.RawMessage(`{"repo_id":"` + reservationID + `"}`)})
	if !queuedDelete.OK {
		t.Fatalf("delete queued repo: %+v", queuedDelete)
	}
	callsBefore := runner.calls
	queuedJob, err := s.StartJob(ctx, queuedRepo.Job.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = server.ExecuteJob(ctx, &queuedJob); err == nil {
		t.Fatal("queued create succeeded after deletion")
	}
	if runner.calls != callsBefore {
		t.Fatalf("deleted repo was initialized: calls %d -> %d", callsBefore, runner.calls)
	}
}
