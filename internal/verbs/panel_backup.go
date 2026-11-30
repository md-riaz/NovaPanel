package verbs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/pelletier/go-toml/v2"

	"novapanel/internal/acme"
	"novapanel/internal/agent"
	"novapanel/internal/config"
	"novapanel/internal/jobs"
	"novapanel/internal/restic"
	"novapanel/internal/rpc"
	"novapanel/internal/secret"
	"novapanel/internal/store"
)

type panelBackupArgs struct {
	RepoID string `json:"repo_id"`
}
type panelBackupJobArgs struct {
	RepoID string `json:"repo_id"`
}

func init() {
	rpc.Register(rpc.Verb{Name: "panel.backup_config", MinRole: rpc.Owner, Slow: true, Effectful: true, NewArgs: func() any { return &panelBackupArgs{} }, NewJobArgs: func() any { return &panelBackupJobArgs{} }, JobObjectKey: func(any) string { return "panel" }, Run: panelBackup, Exec: panelBackupExec})
}

func panelBackup(ctx context.Context, a *agent.Agent, args any) (any, error) {
	v := args.(*panelBackupArgs)
	if v.RepoID == "" {
		return nil, rpc.Errf("invalid_argument", "repo_id is required")
	}
	repo, err := a.Store.RepoByID(ctx, v.RepoID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, rpc.Errf("invalid_argument", "Unknown repository")
	}
	if err != nil {
		return nil, err
	}
	if repo.Role != "panel" {
		return nil, rpc.Errf("precondition_failed", "Requested repository is not the panel repository")
	}
	return a.Jobs.Enqueue(ctx, "panel.backup_config", panelBackupJobArgs{RepoID: repo.ID}, "panel")
}

func panelBackupExec(ctx context.Context, a *agent.Agent, j *jobs.Job) error {
	var v panelBackupJobArgs
	if json.Unmarshal(j.Args, &v) != nil || v.RepoID == "" {
		return rpc.Errf("bad_request", "Invalid panel backup job")
	}
	repo, err := a.Store.RepoByID(ctx, v.RepoID)
	if errors.Is(err, sql.ErrNoRows) {
		return rpc.Errf("precondition_failed", "Panel backup repository was removed")
	}
	if err != nil {
		return err
	}
	if repo.Role != "panel" {
		return rpc.Errf("precondition_failed", "Repository is not the panel repository")
	}
	dir, err := os.MkdirTemp("", "novapanel-selfbackup-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err = os.Chmod(dir, 0700); err != nil {
		return err
	}
	write := func(name string, b []byte) error {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			return err
		}
		return os.WriteFile(p, b, 0600)
	}
	dbPath := filepath.Join(dir, "panel.db")
	if err = a.Store.Snapshot(ctx, dbPath); err != nil {
		return err
	}
	if err = os.Chmod(dbPath, 0600); err != nil {
		return err
	}
	configPath := a.Cfg.ConfigPath
	if configPath == "" {
		configPath = config.DefaultPath
	}
	if err = copyPrivate(configPath, filepath.Join(dir, "agent.toml")); errors.Is(err, os.ErrNotExist) {
		b, marshalErr := toml.Marshal(a.Cfg)
		if marshalErr != nil {
			return marshalErr
		}
		err = write("agent.toml", b)
	}
	if err != nil {
		return err
	}
	if err = copyPrivate(a.Cfg.SealKeyPath, filepath.Join(dir, "seal.key")); err != nil {
		return err
	}
	// The ACME private account keys are sealed in panel.db; preserve their original sealed records too.
	for _, name := range []string{"acme:account:staging", "acme:account:prod"} {
		sealed, e := a.Store.ACMEAccount(ctx, name)
		if errors.Is(e, sql.ErrNoRows) {
			continue
		}
		if e != nil {
			return e
		}
		b, e := json.Marshal(acme.AccountRecord{Name: name, Sealed: secret.Sealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext}})
		if e != nil {
			return e
		}
		if e = write(filepath.Join("acme", name+".json"), b); e != nil {
			return e
		}
	}
	pwSeal, err := a.Store.RepoPassword(ctx, repo.ID)
	if err != nil {
		return err
	}
	pw, err := a.Secret.Open(secret.Sealed{Nonce: pwSeal.Nonce, Ciphertext: pwSeal.Ciphertext})
	if err != nil {
		return err
	}
	defer clear(pw)
	var creds repoCreds
	for _, kind := range []string{"s3", "sftp"} {
		sealed, e := a.Store.RepoCredential(ctx, repo.ID, kind)
		if errors.Is(e, sql.ErrNoRows) {
			continue
		}
		if e != nil {
			return e
		}
		plain, e := a.Secret.Open(secret.Sealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext})
		if e != nil {
			return e
		}
		if e = json.Unmarshal(plain, &creds); e != nil {
			clear(plain)
			return e
		}
		clear(plain)
	}
	snapshot, err := restic.New(a.Exec).BackupTagged(ctx, restic.Repo{Kind: repo.Kind, Location: repo.Location}, string(pw), restic.Credentials{AWSAccessKeyID: creds.AWSAccessKeyID, AWSSecretAccessKey: creds.AWSSecretAccessKey, SSHKey: creds.SSHKey}, dir, "panel-backup-job:"+j.ID)
	if err != nil {
		var exitErr *restic.ExitError
		if errors.As(err, &exitErr) {
			return rpc.Errf(exitErr.RPCCode(), "Restic backup failed")
		}
		return err
	}
	b, _ := json.Marshal(map[string]string{"snapshot_id": snapshot})
	j.Result = b
	j.Step = "snapshot_created"
	return nil
}

// StartPanelBackupRecovery reconciles snapshots committed before a job process died.
func StartPanelBackupRecovery(ctx context.Context, a *agent.Agent, failed func(error, time.Duration)) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			err := reconcilePanelBackups(ctx, a)
			if err != nil && failed != nil {
				failed(err, time.Minute)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Minute):
			}
		}
	}()
	return func() { cancel(); <-done }
}

func reconcilePanelBackups(ctx context.Context, a *agent.Agent) error {
	items, err := a.Store.ListJobs(ctx, store.JobFilter{State: "failed", Verb: "panel.backup_config", Limit: 200})
	if err != nil {
		return err
	}
	for _, j := range items {
		if j.Code != "interrupted" {
			continue
		}
		var args panelBackupJobArgs
		if err = json.Unmarshal(j.Args, &args); err != nil {
			return err
		}
		repo, e := a.Store.RepoByID(ctx, args.RepoID)
		if e != nil {
			return e
		}
		sealed, e := a.Store.RepoPassword(ctx, repo.ID)
		if e != nil {
			return e
		}
		pw, e := a.Secret.Open(secret.Sealed{Nonce: sealed.Nonce, Ciphertext: sealed.Ciphertext})
		if e != nil {
			return e
		}
		var creds repoCreds
		for _, kind := range []string{"s3", "sftp"} {
			cs, ce := a.Store.RepoCredential(ctx, repo.ID, kind)
			if errors.Is(ce, sql.ErrNoRows) {
				continue
			}
			if ce != nil {
				clear(pw)
				return ce
			}
			plain, ce := a.Secret.Open(secret.Sealed{Nonce: cs.Nonce, Ciphertext: cs.Ciphertext})
			if ce != nil {
				clear(pw)
				return ce
			}
			ce = json.Unmarshal(plain, &creds)
			clear(plain)
			if ce != nil {
				clear(pw)
				return ce
			}
		}
		snapshot, e := restic.New(a.Exec).SnapshotsByTag(ctx, restic.Repo{Kind: repo.Kind, Location: repo.Location}, string(pw), restic.Credentials{AWSAccessKeyID: creds.AWSAccessKeyID, AWSSecretAccessKey: creds.AWSSecretAccessKey, SSHKey: creds.SSHKey}, "panel-backup-job:"+j.ID)
		clear(pw)
		if e != nil {
			return e
		}
		if snapshot == "" {
			continue
		}
		j.State, j.Step, j.Code, j.Error = "done", "snapshot_created", "", ""
		j.Result, _ = json.Marshal(map[string]string{"snapshot_id": snapshot})
		now := a.Now()
		j.Updated = now
		j.Finished = &now
		if e = a.Store.UpdateJob(ctx, j); e != nil {
			return e
		}
	}
	return nil
}

func copyPrivate(src, dst string) error {
	b, e := os.ReadFile(src)
	if e != nil {
		return e
	}
	defer clear(b)
	if e = os.MkdirAll(filepath.Dir(dst), 0700); e != nil {
		return e
	}
	return os.WriteFile(dst, b, 0600)
}
