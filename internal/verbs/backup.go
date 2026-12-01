package verbs

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"novapanel/internal/agent"
	"novapanel/internal/database"
	"novapanel/internal/exec"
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
type backupRestoreArgs struct {
	BackupID string   `json:"backup_id"`
	Confirm  string   `json:"confirm"`
	Scope    string   `json:"scope,omitempty"`
	Include  []string `json:"include,omitempty"`
}
type backupRestoreJobArgs struct {
	BackupID   string   `json:"backup_id"`
	TargetKind string   `json:"target_kind"`
	TargetRef  string   `json:"target_ref"`
	RepoID     string   `json:"repo_id"`
	Confirm    string   `json:"confirm"`
	Scope      string   `json:"scope,omitempty"`
	Include    []string `json:"include,omitempty"`
}

var backupRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

func init() {
	rpc.Register(rpc.Verb{Name: "backup.create", MinRole: rpc.Admin, Scope: "backups:write", Slow: true, Effectful: true, NewArgs: func() any { return &backupCreateArgs{} }, NewJobArgs: func() any { return &backupJobArgs{} }, JobObjectKey: func(v any) string { return "repo:" + v.(*backupJobArgs).RepoID }, ObjectKey: func(v any) string { return "repo:" + v.(*backupCreateArgs).RepoID }, Run: backupCreate, Exec: backupCreateExec})
	rpc.Register(rpc.Verb{Name: "backup.list", MinRole: rpc.ReadOnly, ReadOnly: true, Scope: "backups:read", NewArgs: func() any { return &backupListArgs{} }, Run: backupList})
	rpc.Register(rpc.Verb{Name: "backup.verify", MinRole: rpc.Admin, Scope: "backups:read", Slow: true, NewArgs: func() any { return &backupVerifyArgs{} }, NewJobArgs: func() any { return &backupVerifyJobArgs{} }, JobObjectKey: func(v any) string { return "repo:" + v.(*backupVerifyJobArgs).RepoID }, ObjectKey: func(v any) string { return "repo:" + v.(*backupVerifyArgs).RepoID }, Run: backupVerify, Exec: backupVerifyExec})
	rpc.Register(rpc.Verb{Name: "backup.restore", MinRole: rpc.Admin, Scope: "backups:restore", Slow: true, Effectful: true, MFA: true, NewArgs: func() any { return &backupRestoreArgs{} }, NewJobArgs: func() any { return &backupRestoreJobArgs{} }, ObjectKey: backupRestoreObjectKey, ResolveObjectKey: func(ctx context.Context, a *agent.Agent, args any) (string, error) {
		v := args.(*backupRestoreArgs)
		b, err := a.Store.Backup(ctx, v.BackupID)
		if errors.Is(err, sql.ErrNoRows) {
			return "", rpc.Errf("not_found", "Backup not found")
		}
		if err != nil {
			return "", err
		}
		if b.TargetKind != "site" && b.TargetKind != "db" {
			return "", rpc.Errf("invalid_argument", "Unsupported backup target")
		}
		return backupRestoreTargetKey(b.TargetKind, b.TargetRef), nil
	}, JobObjectKey: backupRestoreJobObjectKey, Run: backupRestore, Exec: backupRestoreExec})
}

func (v *backupRestoreArgs) Validate() error {
	if !id.Valid(v.BackupID) || v.Confirm == "" || (v.Scope != "" && v.Scope != "file" && v.Scope != "db" && v.Scope != "full") {
		return rpc.Errf("invalid_argument", "Invalid backup restore request")
	}
	for _, p := range v.Include {
		if p == "" || strings.ContainsAny(p, "\x00\r\n") {
			return rpc.Errf("invalid_argument", "Invalid restore include")
		}
	}
	return nil
}
func backupRestoreObjectKey(v any) string {
	return "site:"
}
func backupRestore(ctx context.Context, a *agent.Agent, args any) (any, error) {
	v := args.(*backupRestoreArgs)
	if e := v.Validate(); e != nil {
		return nil, e
	}
	b, e := a.Store.Backup(ctx, v.BackupID)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, rpc.Errf("not_found", "Backup not found")
	}
	if e != nil {
		return nil, e
	}
	var name string
	switch b.TargetKind {
	case "site":
		s, x := a.Store.SiteByID(ctx, b.TargetRef)
		if x != nil {
			return nil, rpc.Errf("not_found", "Backup target not found")
		}
		name = s.Name
	case "db":
		d, _, x := a.Store.DatabaseWithUsers(ctx, b.TargetRef)
		if x != nil {
			return nil, rpc.Errf("not_found", "Backup target not found")
		}
		name = d.Name
	default:
		return nil, rpc.Errf("invalid_argument", "Unsupported backup target")
	}
	if v.Confirm != name {
		return nil, rpc.Errf("invalid_argument", "Confirmation does not match target")
	}
	if (b.TargetKind == "site" && v.Scope == "db") || (b.TargetKind == "db" && (v.Scope == "file" || v.Scope == "full")) {
		return nil, rpc.Errf("invalid_argument", "Restore scope does not match backup target")
	}
	if b.State != "complete" || b.SnapshotID == "" {
		return nil, rpc.Errf("precondition_failed", "Backup is not restorable")
	}
	return a.Jobs.Enqueue(ctx, "backup.restore", backupRestoreJobArgs{BackupID: b.ID, TargetKind: b.TargetKind, TargetRef: b.TargetRef, RepoID: b.RepoID, Confirm: v.Confirm, Scope: v.Scope, Include: v.Include}, backupRestoreTargetKey(b.TargetKind, b.TargetRef))
}
func backupRestoreTargetKey(kind, ref string) string {
	if kind == "site" {
		return "site:" + ref
	}
	return "db:" + ref
}
func backupRestoreJobObjectKey(v any) string {
	a := v.(*backupRestoreJobArgs)
	return backupRestoreTargetKey(a.TargetKind, a.TargetRef)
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

func backupRestoreExec(ctx context.Context, a *agent.Agent, j *jobs.Job) error {
	var v backupRestoreJobArgs
	if json.Unmarshal(j.Args, &v) != nil || !id.Valid(v.BackupID) || !id.Valid(v.RepoID) || (v.TargetKind != "site" && v.TargetKind != "db") || j.ObjectKey != backupRestoreTargetKey(v.TargetKind, v.TargetRef) {
		return rpc.Errf("bad_request", "Invalid backup restore job")
	}
	b, e := a.Store.Backup(ctx, v.BackupID)
	if e != nil || b.RepoID != v.RepoID || b.TargetRef != v.TargetRef || b.TargetKind != v.TargetKind || b.State != "complete" || b.SnapshotID == "" {
		return rpc.Errf("precondition_failed", "Backup target changed")
	}
	if v.TargetKind == "site" {
		s, x := a.Store.SiteByID(ctx, v.TargetRef)
		if x != nil {
			return rpc.Errf("not_found", "Site not found")
		}
		if v.Confirm != s.Name {
			return rpc.Errf("invalid_argument", "Confirmation does not match target")
		}
		if v.Scope == "db" {
			return rpc.Errf("invalid_argument", "Database scope is invalid for a site backup")
		}
		type fullDBRestore struct {
			backup store.Backup
			db     store.Database
		}
		var fullDBs []fullDBRestore
		if v.Scope == "full" {
			dbs, x := a.Store.ListDatabases(ctx)
			if x != nil {
				return x
			}
			for _, d := range dbs {
				if d.SiteID == nil || *d.SiteID != s.ID {
					continue
				}
				rows, x := a.Store.Backups(ctx, v.RepoID, d.ID)
				if x != nil {
					return x
				}
				var dbBackup *store.Backup
				for i := range rows {
					if rows[i].TargetKind == "db" && rows[i].State == "complete" && rows[i].SnapshotID != "" {
						dbBackup = &rows[i]
						break
					}
				}
				if dbBackup == nil {
					return rpc.Errf("precondition_failed", "Full restore requires a database backup for every attached database")
				}
				fullDBs = append(fullDBs, fullDBRestore{*dbBackup, d})
			}
		}
		r, pw, creds, x := (backupAccess{a: a, ctx: ctx}).openRepo(v.RepoID)
		if x != nil {
			return x
		}
		defer clear([]byte(pw))
		c := restic.New(a.Exec)
		repo := restic.Repo{Kind: r.Kind, Location: r.Location}
		// Preserve the current tree as an independently catalogued safety snapshot before restore.
		safetyID, x := id.New()
		if x != nil {
			return x
		}
		sid, bytes, x := c.BackupPath(ctx, repo, pw, creds, s.Docroot, []string{"site:" + s.Name, "pre-restore:" + v.BackupID}, "novapanel")
		if x != nil {
			return resticError(x, "Pre-restore snapshot failed")
		}
		if x = a.Store.RecordBackup(ctx, store.Backup{ID: safetyID, RepoID: v.RepoID, SnapshotID: sid, TargetKind: "site", TargetRef: v.TargetRef, Bytes: bytes, State: "complete", Created: a.Now()}); x != nil {
			return x
		}
		if v.Scope == "full" {
			for i := range fullDBs {
				if x = backupSafetyDatabase(ctx, a, fullDBs[i].backup, fullDBs[i].db); x != nil {
					return x
				}
			}
		}
		// Path snapshots retain their absolute source prefix; targeting / restores
		// the selected tree back under its original docroot.
		if e = c.Restore(ctx, repo, pw, creds, b.SnapshotID, string(filepath.Separator), v.Include); e != nil {
			return resticError(e, "Backup restore failed")
		}
		if v.Scope == "full" {
			for _, target := range fullDBs {
				if x = backupRestoreDatabaseFromSnapshot(ctx, a, c, target.backup, target.db); x != nil {
					return x
				}
			}
		}
		return nil
	}
	d, _, e := a.Store.DatabaseWithUsers(ctx, v.TargetRef)
	if e != nil {
		return rpc.Errf("not_found", "Database not found")
	}
	if v.Confirm != d.Name {
		return rpc.Errf("invalid_argument", "Confirmation does not match target")
	}
	if v.Scope == "file" {
		return rpc.Errf("invalid_argument", "File scope is invalid for a database backup")
	}
	if v.Scope == "full" {
		return rpc.Errf("invalid_argument", "Full scope requires a site backup")
	}
	c := restic.New(a.Exec)
	return backupRestoreDatabase(ctx, a, c, b, d)
}

func backupRestoreDatabase(ctx context.Context, a *agent.Agent, client *restic.Client, backup store.Backup, d store.Database) error {
	if err := backupSafetyDatabase(ctx, a, backup, d); err != nil {
		return err
	}
	return backupRestoreDatabaseFromSnapshot(ctx, a, client, backup, d)
}

func backupSafetyDatabase(ctx context.Context, a *agent.Agent, backup store.Backup, d store.Database) error {
	r, pw, creds, err := (backupAccess{a: a, ctx: ctx}).openRepo(backup.RepoID)
	if err != nil {
		return err
	}
	defer clear([]byte(pw))
	repo := restic.Repo{Kind: r.Kind, Location: r.Location}
	// Safety dump is durable before either scratch database or live schema changes.
	safetyID, err := id.New()
	if err != nil {
		return err
	}
	sid, n, err := restic.New(a.Exec).BackupDBStream(ctx, repo, pw, creds, d.Name, "novapanel")
	if err != nil {
		return resticError(err, "Pre-restore snapshot failed")
	}
	if err = a.Store.RecordBackup(ctx, store.Backup{ID: safetyID, RepoID: backup.RepoID, SnapshotID: sid, TargetKind: "db", TargetRef: d.ID, Bytes: n, State: "complete", Created: a.Now()}); err != nil {
		return err
	}
	return nil
}

func backupRestoreDatabaseFromSnapshot(ctx context.Context, a *agent.Agent, client *restic.Client, backup store.Backup, d store.Database) error {
	r, pw, creds, err := (backupAccess{a: a, ctx: ctx}).openRepo(backup.RepoID)
	if err != nil {
		return err
	}
	defer clear([]byte(pw))
	repo := restic.Repo{Kind: r.Kind, Location: r.Location}
	dump, err := client.DumpSnapshotFile(ctx, repo, pw, creds, backup.SnapshotID, d.Name+".sql")
	if err != nil {
		return resticError(err, "Backup dump unavailable")
	}
	expected, err := database.ExpectedRestoreTables(dump)
	if err != nil {
		return rpc.Errf("invalid_argument", "Backup dump failed sanity check")
	}
	stamp := time.Now().UTC().Format("060102150405")
	maxBase := 64 - len("__r") - len(stamp)
	if maxBase < 1 {
		return rpc.Errf("invalid_argument", "Database name too long")
	}
	base := d.Name
	if len(base) > maxBase {
		base = base[:maxBase]
	}
	scratch := base + "__r" + stamp
	old := d.Name
	if len(old) > 57 {
		old = old[:57]
	}
	old += "__old"
	if err = database.ManagedCreateRestoreSchemaFresh(ctx, a.Exec, scratch, d.ID); err != nil {
		return rpc.Errf("conflict", "Restore scratch database is unavailable")
	}
	_, _, code, runErr := a.Exec.Run(ctx, "/usr/bin/mariadb", []string{"--no-defaults", "--protocol=socket", "--user=root", scratch}, exec.RunOpts{Stdin: bytes.NewReader(dump)})
	if runErr != nil || code != 0 {
		_ = database.ManagedDropRestoreSchema(ctx, a.Exec, scratch, d.ID)
		return rpc.Errf("agent_error", "Restore import failed")
	}
	if err = database.ValidateRestoreScratch(ctx, a.Exec, scratch, expected); err != nil {
		_ = database.ManagedDropRestoreSchema(ctx, a.Exec, scratch, d.ID)
		return rpc.Errf("invalid_argument", "Backup dump failed sanity check")
	}
	var siteID string
	if d.SiteID != nil {
		siteID = *d.SiteID
	}
	err = backupRestoreWithMaintenance(siteID, func(enabled bool) error {
		return a.Store.UpdateSite(ctx, siteID, store.SitePatch{Maintenance: &enabled})
	}, func() error {
		return (siteMutationState{a}).applySite(ctx, siteID, nil)
	}, func() error {
		return database.SwapRestoreTables(ctx, a.Exec, d.Name, scratch, old, d.ID, expected)
	})
	if err != nil {
		_ = database.ManagedDropRestoreSchema(ctx, a.Exec, scratch, d.ID)
		return err
	}
	return nil
}

func backupRestoreWithMaintenance(siteID string, set func(bool) error, apply, swap func() error) error {
	if siteID != "" {
		if err := set(true); err != nil {
			return rpc.Errf("agent_error", "Could not enable maintenance")
		}
		if err := apply(); err != nil {
			return rpc.Errf("agent_error", "Could not enable maintenance")
		}
	}
	if err := swap(); err != nil {
		return rpc.Errf("interrupted", "Database restore interrupted; operator action required")
	}
	if siteID != "" {
		if err := set(false); err != nil {
			return rpc.Errf("agent_error", "Could not clear maintenance")
		}
		if err := apply(); err != nil {
			return rpc.Errf("agent_error", "Could not clear maintenance")
		}
	}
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
