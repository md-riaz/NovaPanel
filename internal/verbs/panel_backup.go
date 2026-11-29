package verbs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"novapanel/internal/acme"
	"novapanel/internal/agent"
	"novapanel/internal/config"
	"novapanel/internal/jobs"
	"novapanel/internal/restic"
	"novapanel/internal/rpc"
	"novapanel/internal/secret"
)

type panelBackupArgs struct {
	RepoID string `json:"repo_id,omitempty"`
}
type panelBackupJobArgs struct {
	RepoID string `json:"repo_id"`
}

func init() {
	rpc.Register(rpc.Verb{Name: "panel.backup_config", MinRole: rpc.Owner, Slow: true, Effectful: true, NewArgs: func() any { return &panelBackupArgs{} }, NewJobArgs: func() any { return &panelBackupJobArgs{} }, JobObjectKey: func(any) string { return "panel" }, Run: panelBackup, Exec: panelBackupExec})
}

func panelBackup(ctx context.Context, a *agent.Agent, args any) (any, error) {
	v := args.(*panelBackupArgs)
	repo, err := a.Store.PanelRepo(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, rpc.Errf("precondition_failed", "Panel backup repository is not configured")
	}
	if err != nil {
		return nil, err
	}
	if v.RepoID != "" && v.RepoID != repo.ID {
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
	if err = copyPrivate(configPath, filepath.Join(dir, "agent.toml")); err != nil {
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
	snapshot, err := restic.New(a.Exec).Backup(ctx, restic.Repo{Kind: repo.Kind, Location: repo.Location}, string(pw), restic.Credentials{AWSAccessKeyID: creds.AWSAccessKeyID, AWSSecretAccessKey: creds.AWSSecretAccessKey, SSHKey: creds.SSHKey}, dir)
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
