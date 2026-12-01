package verbs_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"novapanel/internal/acme"
	"novapanel/internal/agent"
	"novapanel/internal/audit"
	"novapanel/internal/config"
	"novapanel/internal/exec"
	"novapanel/internal/jobs"
	"novapanel/internal/rpc"
	"novapanel/internal/secret"
	"novapanel/internal/store"
	"novapanel/internal/verbs"
)

type panelRecoveryRunner struct {
	out  []byte
	code int
	err  error
}

func (r *panelRecoveryRunner) Run(_ context.Context, _ string, _ []string, _ exec.RunOpts) ([]byte, []byte, int, error) {
	return r.out, nil, r.code, r.err
}

func TestPanelBackupOwnerOnlyMissingRepoStagingAndSecretAbsence(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "panel.db")
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	log, err := audit.Open(s, filepath.Join(dir, "audit"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	sealer, err := secret.New(key)
	if err != nil {
		t.Fatal(err)
	}
	a := agent.New()
	a.Store, a.Audit, a.Secret = s, log, sealer
	a.Cfg = config.Defaults()
	a.Cfg.ConfigPath = filepath.Join(dir, "agent.toml")
	a.Cfg.SealKeyPath = filepath.Join(dir, "seal.key")
	if err = os.WriteFile(a.Cfg.ConfigPath, []byte("db_path = \"/var/lib/novapanel/panel.db\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(a.Cfg.SealKeyPath, key, 0600); err != nil {
		t.Fatal(err)
	}
	q := jobs.NewQueue(s, sealer, log)
	a.Jobs = q
	if err = q.PrepareOperations(ctx); err != nil {
		t.Fatal(err)
	}
	runner := &resticTestRunner{}
	a.Exec = runner
	server := rpc.NewServer(a)
	now := time.Now().UnixMilli()
	owner := rpc.Caller{Kind: "user", Role: "owner", Session: "owner", MFAat: now}
	for _, role := range []string{"admin", "read_only"} {
		caller := rpc.Caller{Kind: "user", Role: role, Session: "not-owner", MFAat: now}
		r := server.Dispatch(rpc.WithCaller(ctx, caller), rpc.Request{Verb: "panel.backup_config", Args: json.RawMessage(`{}`)})
		if r.Code != "forbidden" {
			t.Fatalf("%v panel backup code=%s want forbidden", role, r.Code)
		}
	}
	missing := server.Dispatch(rpc.WithCaller(ctx, owner), rpc.Request{Verb: "panel.backup_config", Args: json.RawMessage(`{}`)})
	if missing.Code != "invalid_argument" {
		t.Fatalf("missing panel repo code=%s", missing.Code)
	}

	create := server.Dispatch(rpc.WithCaller(ctx, owner), rpc.Request{Verb: "repo.create", Args: json.RawMessage(`{"name":"panel","kind":"local","location":"` + filepath.ToSlash(filepath.Join(dir, "restic")) + `","role":"panel"}`)})
	if !create.OK {
		t.Fatalf("repo create: %+v", create)
	}
	repoEnqueue := create.Data.(jobs.EnqueueResult)
	repoJob, err := s.StartJob(ctx, repoEnqueue.Job.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = server.ExecuteJob(ctx, &repoJob); err != nil {
		t.Fatal(err)
	}
	pending := server.Dispatch(rpc.WithCaller(ctx, owner), rpc.Request{Verb: "panel.backup_config", Args: json.RawMessage(`{"repo_id":"` + strings.TrimPrefix(repoJob.ObjectKey, "repo:") + `"}`)})
	if pending.Code != "precondition_failed" {
		t.Fatalf("pending repo admitted: %+v", pending)
	}
	repoJob.State = "done"
	if err = s.UpdateJob(ctx, repoJob); err != nil {
		t.Fatal(err)
	}
	var repoResult map[string]string
	if err = json.Unmarshal(repoJob.Result, &repoResult); err != nil {
		t.Fatal(err)
	}
	_, err = s.ACMEAccount(ctx, "acme:account:staging")
	if err != sql.ErrNoRows {
		t.Fatalf("expected no initial ACME record, got %v", err)
	}
	account, err := acme.NewAccount(sealer, acme.Staging, "https://acme-staging-v02.api.letsencrypt.org/directory", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CreateACMEAccount(ctx, account.Name, store.ACMESealed(account.Sealed)); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(a.Cfg.ConfigPath); err != nil {
		t.Fatal(err)
	}
	backup := server.Dispatch(rpc.WithCaller(ctx, owner), rpc.Request{Verb: "panel.backup_config", Args: json.RawMessage(`{"repo_id":"` + repoResult["repo_id"] + `"}`)})
	if !backup.OK {
		t.Fatalf("backup admission: %+v", backup)
	}
	enqueued := backup.Data.(jobs.EnqueueResult)
	repoJob.State = "failed"
	if err = s.UpdateJob(ctx, repoJob); err != nil {
		t.Fatal(err)
	}
	staleJob, err := s.StartJob(ctx, enqueued.Job.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = server.ExecuteJob(ctx, &staleJob); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("execution did not revalidate readiness: %v", err)
	}
	repoJob.State = "done"
	if err = s.UpdateJob(ctx, repoJob); err != nil {
		t.Fatal(err)
	}
	backup = server.Dispatch(rpc.WithCaller(ctx, owner), rpc.Request{Verb: "panel.backup_config", Args: json.RawMessage(`{"repo_id":"` + repoResult["repo_id"] + `"}`)})
	if !backup.OK {
		t.Fatalf("backup readmission: %+v", backup)
	}
	enqueued = backup.Data.(jobs.EnqueueResult)
	job, err := s.StartJob(ctx, enqueued.Job.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = server.ExecuteJob(ctx, &job); err != nil {
		t.Fatal(err)
	}
	if runner.bundleErr != nil {
		t.Fatalf("staging contract: %v", runner.bundleErr)
	}
	if runner.bundlePath == "" {
		t.Fatal("restic backup was not invoked")
	}
	if _, err = os.Stat(runner.bundlePath); !os.IsNotExist(err) {
		t.Fatalf("staging directory survived: %v", err)
	}
	var result map[string]string
	if json.Unmarshal(job.Result, &result) != nil || result["snapshot_id"] != "snapshot-123" {
		t.Fatalf("backup result: %s", job.Result)
	}
	password := runner.password
	redacted, _ := json.Marshal(secret.Redact(map[string]any{"repo_password": password}))
	if strings.Contains(string(redacted), password) {
		t.Fatal("secret.Redact failed to redact repo password field")
	}
	assertAbsent := func(where string, b []byte) {
		t.Helper()
		if strings.Contains(string(b), password) {
			t.Errorf("repo password leaked into %s", where)
		}
	}
	assertAbsent("job result", job.Result)
	events, err := s.JobEvents(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	eventsJSON, _ := json.Marshal(events)
	assertAbsent("job events", eventsJSON)
	auditEvents, err := s.ListEvents(ctx, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	auditJSON, _ := json.Marshal(auditEvents)
	assertAbsent("audit", auditJSON)
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		b, e := os.ReadFile(p)
		if e == nil {
			assertAbsent(p, b)
		}
	}
	if runner.password == "" {
		t.Fatal("test restic runner did not receive password via RESTIC_PASSWORD_FILE")
	}
	// Model a process dying after restic committed but before the job result was saved.
	backup2 := server.Dispatch(rpc.WithCaller(ctx, owner), rpc.Request{Verb: "panel.backup_config", Args: json.RawMessage(`{"repo_id":"` + repoResult["repo_id"] + `"}`)})
	if !backup2.OK {
		t.Fatalf("backup admission: %+v", backup2)
	}
	job2, err := s.StartJob(ctx, backup2.Data.(jobs.EnqueueResult).Job.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	job2.State, job2.Code, job2.Step = "failed", "interrupted", "running"
	job2.Error = "process stopped"
	if err = s.UpdateJob(ctx, job2); err != nil {
		t.Fatal(err)
	}
	repoJob.State = "failed"
	if err = s.UpdateJob(ctx, repoJob); err != nil {
		t.Fatal(err)
	}
	recoveryFailed := make(chan error, 1)
	stopNotReady := verbs.StartPanelBackupRecovery(ctx, a, func(err error, _ time.Duration) { recoveryFailed <- err })
	select {
	case err = <-recoveryFailed:
		if !errors.Is(err, store.ErrRepoNotReady) {
			t.Fatalf("recovery readiness error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("recovery did not reject unready repo")
	}
	stopNotReady()
	if got, e := s.GetJob(ctx, job2.ID); e != nil || got.State != "failed" {
		t.Fatalf("unready recovery changed disposition: %+v %v", got, e)
	}
	repoJob.State = "done"
	if err = s.UpdateJob(ctx, repoJob); err != nil {
		t.Fatal(err)
	}
	stop := verbs.StartPanelBackupRecovery(ctx, a, func(err error, _ time.Duration) { t.Errorf("recovery: %v", err) })
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		got, e := s.GetJob(ctx, job2.ID)
		if e != nil {
			t.Fatal(e)
		}
		if got.State == "done" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	stop()
	recovered, err := s.GetJob(ctx, job2.ID)
	if err != nil || recovered.State != "done" || !strings.Contains(string(recovered.Result), "snapshot-recovered") {
		t.Fatalf("snapshot not reconciled: %+v %v", recovered, err)
	}
	if !strings.Contains(strings.Join(runner.args, " "), "backup") {
		t.Fatal("restic backup argv missing backup action")
	}
	if len(runner.args) > 0 {
		assertAbsent("argv", []byte(strings.Join(runner.args, " ")))
	}

	backup3 := server.Dispatch(rpc.WithCaller(ctx, owner), rpc.Request{Verb: "panel.backup_config", Args: json.RawMessage(`{"repo_id":"` + repoResult["repo_id"] + `"}`)})
	if !backup3.OK {
		t.Fatalf("backup admission: %+v", backup3)
	}
	job3, err := s.StartJob(ctx, backup3.Data.(jobs.EnqueueResult).Job.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	job3.State, job3.Code, job3.Step, job3.Error = "failed", "interrupted", "running", "process stopped"
	if err = s.UpdateJob(ctx, job3); err != nil {
		t.Fatal(err)
	}
	a.Exec = &panelRecoveryRunner{code: 3, err: errors.New("provider unavailable")}
	providerFailed := make(chan error, 1)
	stop = verbs.StartPanelBackupRecovery(ctx, a, func(err error, _ time.Duration) { providerFailed <- err })
	select {
	case <-providerFailed:
	case <-time.After(time.Second):
		t.Fatal("provider failure did not retain recovery")
	}
	stop()
	stillInterrupted, err := s.GetJob(ctx, job3.ID)
	if err != nil || stillInterrupted.State != "failed" || stillInterrupted.Code != "interrupted" {
		t.Fatalf("provider failure changed recovery disposition: %+v %v", stillInterrupted, err)
	}
	blockedDelete := server.Dispatch(rpc.WithCaller(ctx, owner), rpc.Request{Verb: "repo.delete", Args: json.RawMessage(`{"repo_id":"` + repoResult["repo_id"] + `"}`)})
	if blockedDelete.Code != "precondition_failed" {
		t.Fatalf("unresolved recovery did not block repo delete: %+v", blockedDelete)
	}

	a.Exec = &panelRecoveryRunner{out: []byte(`[]`)}
	stop = verbs.StartPanelBackupRecovery(ctx, a, func(err error, _ time.Duration) { t.Errorf("empty recovery: %v", err) })
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		resolved, e := s.GetJob(ctx, job3.ID)
		if e != nil {
			t.Fatal(e)
		}
		if resolved.Code != "interrupted" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	stop()
	resolved, err := s.GetJob(ctx, job3.ID)
	if err != nil || resolved.State != "failed" || resolved.Code != "not_found" || resolved.Error != "job execution failed" {
		t.Fatalf("empty result did not resolve recovery: %+v %v", resolved, err)
	}
	deleted := server.Dispatch(rpc.WithCaller(ctx, owner), rpc.Request{Verb: "repo.delete", Args: json.RawMessage(`{"repo_id":"` + repoResult["repo_id"] + `"}`)})
	if !deleted.OK {
		t.Fatalf("resolved recovery still blocked repo delete: %+v", deleted)
	}
}
