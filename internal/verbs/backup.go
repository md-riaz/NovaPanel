package verbs

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"novapanel/internal/agent"
	"novapanel/internal/id"
	"novapanel/internal/jobs"
	"novapanel/internal/restic"
	"novapanel/internal/rpc"
	"novapanel/internal/secret"
	"novapanel/internal/store"
)

type backupCreateArgs struct {
	RepoID     string `json:"repo_id"`
	TargetKind string `json:"target_kind"`
	TargetRef  string `json:"target_ref"`
}
type backupListArgs struct {
	RepoID    string `json:"repo_id,omitempty"`
	TargetRef string `json:"target_ref,omitempty"`
}
type backupVerifyArgs struct {
	RepoID string `json:"repo_id"`
	Mode   string `json:"mode,omitempty"`
}
type backupJobArgs struct {
	BackupID   string `json:"backup_id"`
	RepoID     string `json:"repo_id"`
	TargetKind string `json:"target_kind"`
	TargetRef  string `json:"target_ref"`
}
type backupVerifyJobArgs struct {
	RepoID string `json:"repo_id"`
	Mode   string `json:"mode,omitempty"`
}

var backupRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

func init() {
	rpc.Register(rpc.Verb{Name: "backup.create", MinRole: rpc.Admin, Scope: "backups:write", Slow: true, Effectful: true, NewArgs: func() any { return &backupCreateArgs{} }, NewJobArgs: func() any { return &backupJobArgs{} }, JobObjectKey: func(v any) string { return "repo:" + v.(*backupJobArgs).RepoID }, ObjectKey: func(v any) string { return "repo:" + v.(*backupCreateArgs).RepoID }, Run: backupCreate, Exec: backupCreateExec})
	rpc.Register(rpc.Verb{Name: "backup.list", MinRole: rpc.ReadOnly, ReadOnly: true, Scope: "backups:read", NewArgs: func() any { return &backupListArgs{} }, Run: backupList})
	rpc.Register(rpc.Verb{Name: "backup.verify", MinRole: rpc.Admin, Scope: "backups:read", Slow: true, NewArgs: func() any { return &backupVerifyArgs{} }, NewJobArgs: func() any { return &backupVerifyJobArgs{} }, JobObjectKey: func(v any) string { return "repo:" + v.(*backupVerifyJobArgs).RepoID }, ObjectKey: func(v any) string { return "repo:" + v.(*backupVerifyArgs).RepoID }, Run: backupVerify, Exec: backupVerifyExec})
}
func (v *backupCreateArgs) Validate() error {
	if !id.Valid(v.RepoID) || (v.TargetKind != "site" && v.TargetKind != "db" && v.TargetKind != "panel") || !backupRefPattern.MatchString(v.TargetRef) {
		return rpc.Errf("invalid_argument", "Invalid backup target")
	}
	if (v.TargetKind == "site" || v.TargetKind == "db") && !id.Valid(v.TargetRef) || v.TargetKind == "panel" && v.TargetRef != "panel" {
		return rpc.Errf("invalid_argument", "Invalid backup target")
	}
	return nil
}
func (v *backupListArgs) Validate() error {
	if v.RepoID != "" && !id.Valid(v.RepoID) {
		return rpc.Errf("invalid_argument", "Invalid repo id")
	}
	if v.TargetRef != "" && !backupRefPattern.MatchString(v.TargetRef) {
		return rpc.Errf("invalid_argument", "Invalid backup target")
	}
	return nil
}
func (v *backupVerifyArgs) Validate() error {
	if !id.Valid(v.RepoID) || (v.Mode != "" && v.Mode != "check" && v.Mode != "read-data") {
		return rpc.Errf("invalid_argument", "Invalid backup verification request")
	}
	return nil
}
func backupCreate(ctx context.Context, a *agent.Agent, args any) (any, error) {
	v := args.(*backupCreateArgs)
	if err := v.Validate(); err != nil {
		return nil, err
	}
	if _, e := a.Store.RequireRepoReady(ctx, v.RepoID); errors.Is(e, sql.ErrNoRows) {
		return nil, rpc.Errf("not_found", "Repo not found")
	} else if errors.Is(e, store.ErrRepoNotReady) {
		return nil, rpc.Errf("precondition_failed", "Repo is not ready")
	} else if e != nil {
		return nil, e
	}
	bid, e := id.New()
	if e != nil {
		return nil, e
	}
	arg := backupJobArgs{bid, v.RepoID, v.TargetKind, v.TargetRef}
	return a.Jobs.Enqueue(ctx, "backup.create", arg, "repo:"+v.RepoID)
}
func backupList(ctx context.Context, a *agent.Agent, args any) (any, error) {
	v := args.(*backupListArgs)
	if e := v.Validate(); e != nil {
		return nil, e
	}
	rows, e := a.Store.Backups(ctx, v.RepoID, v.TargetRef)
	if e != nil {
		return nil, e
	}
	out := make([]map[string]any, 0, len(rows))
	for _, b := range rows {
		out = append(out, map[string]any{"id": b.ID, "snapshot_id": b.SnapshotID, "target_kind": b.TargetKind, "target_ref": b.TargetRef, "bytes": b.Bytes, "created": b.Created})
	}
	return map[string]any{"backups": out}, nil
}
func backupVerify(ctx context.Context, a *agent.Agent, args any) (any, error) {
	v := args.(*backupVerifyArgs)
	if e := v.Validate(); e != nil {
		return nil, e
	}
	if _, e := a.Store.RequireRepoReady(ctx, v.RepoID); errors.Is(e, sql.ErrNoRows) {
		return nil, rpc.Errf("not_found", "Repo not found")
	} else if errors.Is(e, store.ErrRepoNotReady) {
		return nil, rpc.Errf("precondition_failed", "Repo is not ready")
	} else if e != nil {
		return nil, e
	}
	mode := v.Mode
	if mode == "" {
		mode = "check"
	}
	return a.Jobs.Enqueue(ctx, "backup.verify", backupVerifyJobArgs{v.RepoID, mode}, "repo:"+v.RepoID)
}

type backupAccess struct {
	a   *agent.Agent
	ctx context.Context
}

func (b backupAccess) openRepo(repoID string) (store.Repo, string, restic.Credentials, error) {
	a, ctx := b.a, b.ctx
	r, e := a.Store.RequireRepoReady(ctx, repoID)
	if errors.Is(e, sql.ErrNoRows) || errors.Is(e, store.ErrRepoNotReady) {
		return r, "", restic.Credentials{}, rpc.Errf("precondition_failed", "Repo is not ready")
	}
	if e != nil {
		return r, "", restic.Credentials{}, e
	}
	if a.Secret == nil {
		return r, "", restic.Credentials{}, rpc.Errf("agent_error", "Backup unavailable")
	}
	sealed, e := a.Store.RepoSecrets(ctx, repoID)
	if e != nil {
		return r, "", restic.Credentials{}, rpc.Errf("agent_error", "Backup credentials unavailable")
	}
	pw, e := a.Secret.Open(secret.Sealed{Nonce: sealed.Password.Nonce, Ciphertext: sealed.Password.Ciphertext})
	if e != nil {
		return r, "", restic.Credentials{}, rpc.Errf("agent_error", "Backup credentials unavailable")
	}
	creds := restic.Credentials{}
	var credential store.RepoSealed
	if r.Kind == "s3" {
		credential = sealed.S3
	}
	if r.Kind == "sftp" {
		credential = sealed.SFTP
	}
	if r.Kind != "local" {
		raw, e := a.Secret.Open(secret.Sealed{Nonce: credential.Nonce, Ciphertext: credential.Ciphertext})
		if e != nil {
			clear(pw)
			return r, "", creds, rpc.Errf("agent_error", "Backup credentials unavailable")
		}
		var v struct {
			AWSAccessKeyID     string `json:"aws_access_key_id"`
			AWSSecretAccessKey string `json:"aws_secret_access_key"`
			SSHKey             string `json:"ssh_key"`
		}
		e = json.Unmarshal(raw, &v)
		clear(raw)
		if e != nil {
			clear(pw)
			return r, "", creds, rpc.Errf("agent_error", "Backup credentials unavailable")
		}
		creds = restic.Credentials{AWSAccessKeyID: v.AWSAccessKeyID, AWSSecretAccessKey: v.AWSSecretAccessKey, SSHKey: v.SSHKey}
	}
	return r, string(pw), creds, nil
}

func backupJobKeyMatches(key, repoID string) bool {
	return key == "repo:"+repoID || key == "backup:"+repoID
}

func backupCreateExec(ctx context.Context, a *agent.Agent, j *jobs.Job) error {
	var v backupJobArgs
	if json.Unmarshal(j.Args, &v) != nil || !id.Valid(v.BackupID) || !id.Valid(v.RepoID) || !backupJobKeyMatches(j.ObjectKey, v.RepoID) {
		return rpc.Errf("bad_request", "Invalid backup job")
	}
	unlock, e := a.Jobs.LockRepo(ctx, v.RepoID)
	if e != nil {
		return e
	}
	defer unlock()
	r, pw, creds, e := (backupAccess{a: a, ctx: ctx}).openRepo(v.RepoID)
	if e != nil {
		return e
	}
	defer clear([]byte(pw))
	c := restic.New(a.Exec)
	var sid string
	var bytes int64
	if e = a.Store.RecordBackup(ctx, store.Backup{ID: v.BackupID, RepoID: v.RepoID, TargetKind: v.TargetKind, TargetRef: v.TargetRef, State: "running", Created: a.Now()}); e != nil {
		return e
	}
	switch v.TargetKind {
	case "site":
		s, x := a.Store.SiteByID(ctx, v.TargetRef)
		if x != nil {
			return rpc.Errf("not_found", "Site not found")
		}
		sid, bytes, e = c.BackupPath(ctx, restic.Repo{Kind: r.Kind, Location: r.Location}, pw, creds, s.Docroot, []string{"site:" + s.Name, "backup-id:" + v.BackupID}, "novapanel")
	case "db":
		d, _, x := a.Store.DatabaseWithUsers(ctx, v.TargetRef)
		if x != nil {
			return rpc.Errf("not_found", "Database not found")
		}
		sid, bytes, e = c.BackupDBStream(ctx, restic.Repo{Kind: r.Kind, Location: r.Location}, pw, creds, d.Name, "novapanel", "backup-id:"+v.BackupID)
	case "panel":
		return rpc.Errf("unsupported", "Panel backup target is unavailable")
	}
	if e != nil {
		_ = a.Store.FailBackup(ctx, v.BackupID)
		return resticError(e, "Restic backup failed")
	}
	if e = a.Store.CompleteBackup(ctx, v.BackupID, sid, bytes); e != nil {
		return e
	}
	j.Result, _ = json.Marshal(map[string]string{"snapshot_id": sid})
	return nil
}

// ReconcileBackups finalizes interrupted backup intents from Restic's durable snapshot tags.
func ReconcileBackups(ctx context.Context, a *agent.Agent) error {
	before := ""
	for {
		rows, err := a.Store.ListJobs(ctx, store.JobFilter{State: "failed", Before: before, Limit: 200})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		for _, j := range rows {
			before = j.ID
			if j.Verb != "backup.create" || j.Code != "interrupted" {
				continue
			}
			if err = (backupAccess{a: a, ctx: ctx}).reconcile(j); err != nil {
				return err
			}
		}
		if len(rows) < 200 {
			return nil
		}
	}
}

func (access backupAccess) reconcile(scanned store.Job) error {
	a, ctx := access.a, access.ctx
	var v backupJobArgs
	if json.Unmarshal(scanned.Args, &v) != nil || !id.Valid(v.BackupID) || !id.Valid(v.RepoID) || !backupJobKeyMatches(scanned.ObjectKey, v.RepoID) {
		return rpc.Errf("bad_request", "Invalid interrupted backup job")
	}
	unlock, err := a.Jobs.LockRepo(ctx, v.RepoID)
	if err != nil {
		return err
	}
	defer unlock()
	j, err := a.Store.GetJob(ctx, scanned.ID)
	if err != nil {
		return err
	}
	if j.Verb != "backup.create" || j.State != "failed" || j.Code != "interrupted" || !backupJobKeyMatches(j.ObjectKey, v.RepoID) || !bytes.Equal(j.Args, scanned.Args) {
		return rpc.Errf("precondition_failed", "Interrupted backup identity changed")
	}
	b, err := a.Store.Backup(ctx, v.BackupID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && b.State != "running" {
		return nil
	}
	if err != nil {
		return err
	}
	if b.RepoID != v.RepoID {
		return rpc.Errf("precondition_failed", "Backup intent does not match repository")
	}
	r, pw, creds, err := (backupAccess{a: a, ctx: ctx}).openRepo(v.RepoID)
	if err != nil {
		return err
	}
	defer clear([]byte(pw))
	snaps, err := restic.New(a.Exec).Snapshots(ctx, restic.Repo{Kind: r.Kind, Location: r.Location}, pw, creds, "backup-id:"+v.BackupID)
	if err != nil {
		return err
	}
	if len(snaps) == 0 {
		return a.Store.FailBackup(ctx, v.BackupID)
	}
	snap := snaps[0]
	return a.Store.CompleteBackup(ctx, v.BackupID, snap.ID, snap.Summary.Bytes)
}

// StartBackupRecovery retries reconciliation while the agent is running.
func StartBackupRecovery(ctx context.Context, a *agent.Agent, failed func(error, time.Duration)) (stop func()) {
	workCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTimer(0)
		defer timer.Stop()
		for {
			select {
			case <-workCtx.Done():
				return
			case <-timer.C:
			}
			if err := ReconcileBackups(workCtx, a); err != nil && failed != nil {
				failed(err, time.Minute)
			}
			timer.Reset(time.Minute)
		}
	}()
	return func() { cancel(); <-done }
}
func backupVerifyExec(ctx context.Context, a *agent.Agent, j *jobs.Job) error {
	var v backupVerifyJobArgs
	if json.Unmarshal(j.Args, &v) != nil || !id.Valid(v.RepoID) || !backupJobKeyMatches(j.ObjectKey, v.RepoID) {
		return rpc.Errf("bad_request", "Invalid backup verification job")
	}
	unlock, e := a.Jobs.LockRepo(ctx, v.RepoID)
	if e != nil {
		return e
	}
	defer unlock()
	r, pw, creds, e := (backupAccess{a: a, ctx: ctx}).openRepo(v.RepoID)
	if e != nil {
		return e
	}
	defer clear([]byte(pw))
	day := int((a.Now() / 86400000) % 7)
	e = restic.New(a.Exec).Verify(ctx, restic.Repo{Kind: r.Kind, Location: r.Location}, pw, creds, v.Mode, day)
	if e != nil {
		return resticError(e, "Backup verification failed")
	}
	j.Result, _ = json.Marshal(map[string]any{"ok": true, "detail": "check, read-data and restore drill passed"})
	return nil
}
func resticError(e error, msg string) error {
	var x *restic.ExitError
	if errors.As(e, &x) {
		return rpc.Errf(x.RPCCode(), fmt.Sprintf("%s (%d)", msg, x.Code))
	}
	return rpc.Errf("agent_error", msg)
}

var _ = sql.ErrNoRows
