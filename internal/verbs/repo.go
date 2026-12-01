package verbs

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"novapanel/internal/agent"
	"novapanel/internal/id"
	"novapanel/internal/jobs"
	"novapanel/internal/restic"
	"novapanel/internal/rpc"
	"novapanel/internal/secret"
	"novapanel/internal/store"
)

type repoCreds struct {
	AWSAccessKeyID     string `json:"aws_access_key_id,omitempty"`
	AWSSecretAccessKey string `json:"aws_secret_access_key,omitempty"`
	SSHKey             string `json:"ssh_key,omitempty"`
}
type repoCreateArgs struct {
	Name     string     `json:"name"`
	Kind     string     `json:"kind"`
	Location string     `json:"location"`
	Role     string     `json:"role,omitempty"`
	Creds    *repoCreds `json:"creds,omitempty"`
}
type repoJobArgs struct {
	RepoID   string    `json:"repo_id"`
	Name     string    `json:"name"`
	Kind     string    `json:"kind"`
	Location string    `json:"location"`
	Role     string    `json:"role"`
	Password string    `json:"password"`
	Creds    repoCreds `json:"creds,omitempty"`
}
type repoDeleteArgs struct {
	RepoID                    string   `json:"repo_id"`
	AckInterruptedRestoreJobs []string `json:"ack_interrupted_restore_job_ids,omitempty"`
}

var repoNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_. -]{0,63}$`)

func init() {
	rpc.Register(rpc.Verb{Name: "repo.create", MinRole: rpc.Admin, Scope: "backups:write", Slow: true, MFA: true, SealedInput: true, NewArgs: func() any { return &repoCreateArgs{} }, NewJobArgs: func() any { return &repoJobArgs{} }, JobObjectKey: func(v any) string { return "repo:" + v.(*repoJobArgs).RepoID }, Run: repoCreate, Exec: repoCreateExec})
	rpc.Register(rpc.Verb{Name: "repo.list", MinRole: rpc.ReadOnly, ReadOnly: true, Scope: "backups:read", NewArgs: func() any { return &emptyArgs{} }, Run: repoList})
	rpc.Register(rpc.Verb{Name: "repo.delete", MinRole: rpc.Admin, Scope: "backups:write", MFA: true, NewArgs: func() any { return &repoDeleteArgs{} }, ObjectKey: func(v any) string { return "repo:" + v.(*repoDeleteArgs).RepoID }, Run: repoDelete})
}
func (v *repoCreateArgs) Validate() error {
	if !repoNamePattern.MatchString(v.Name) || strings.TrimSpace(v.Name) != v.Name {
		return rpc.Errf("invalid_argument", "Invalid repo name")
	}
	if v.Kind != "local" && v.Kind != "sftp" && v.Kind != "s3" {
		return rpc.Errf("invalid_argument", "Invalid repo kind")
	}
	if v.Role == "" {
		v.Role = "site"
	}
	if v.Role != "site" && v.Role != "panel" {
		return rpc.Errf("invalid_argument", "Invalid repo role")
	}
	loc := strings.TrimSpace(v.Location)
	if loc == "" || loc != v.Location || strings.ContainsAny(loc, "\x00\r\n") {
		return rpc.Errf("invalid_argument", "Invalid repo location")
	}
	if v.Kind == "local" && !strings.HasPrefix(loc, "/") {
		return rpc.Errf("invalid_argument", "Local repo location must be absolute")
	}
	if v.Kind == "s3" && !strings.HasPrefix(loc, "s3:") || v.Kind == "sftp" && !strings.HasPrefix(loc, "sftp:") {
		return rpc.Errf("invalid_argument", "Repo location does not match its kind")
	}
	if v.Kind == "s3" && (v.Creds == nil || v.Creds.AWSAccessKeyID == "" || v.Creds.AWSSecretAccessKey == "") {
		return rpc.Errf("invalid_argument", "S3 credentials required")
	}
	if v.Kind == "sftp" && (v.Creds == nil || v.Creds.SSHKey == "") {
		return rpc.Errf("invalid_argument", "SFTP key required")
	}
	if v.Creds != nil && (strings.ContainsAny(v.Creds.AWSAccessKeyID+v.Creds.AWSSecretAccessKey+v.Creds.SSHKey, "\x00")) {
		return rpc.Errf("invalid_argument", "Invalid repo credentials")
	}
	return nil
}
func (v *repoJobArgs) Validate() error {
	if !id.Valid(v.RepoID) {
		return rpc.Errf("invalid_argument", "Invalid repo id")
	}
	c := v.Creds
	return (&repoCreateArgs{Name: v.Name, Kind: v.Kind, Location: v.Location, Role: v.Role, Creds: &c}).Validate()
}
func repoCreate(ctx context.Context, a *agent.Agent, args any) (any, error) {
	v := args.(*repoCreateArgs)
	if e := v.Validate(); e != nil {
		return nil, e
	}
	rid, e := id.New()
	if e != nil {
		return nil, e
	}
	var b [32]byte
	if _, e = rand.Read(b[:]); e != nil {
		return nil, e
	}
	pw := hex.EncodeToString(b[:])
	clear(b[:])
	jarg := repoJobArgs{RepoID: rid, Name: v.Name, Kind: v.Kind, Location: v.Location, Role: v.Role, Password: pw}
	if v.Creds != nil {
		jarg.Creds = *v.Creds
	}
	sealed, e := a.Secret.Seal([]byte(pw))
	if e != nil {
		return nil, e
	}
	var credSeal secret.Sealed
	if v.Creds != nil {
		raw, _ := json.Marshal(v.Creds)
		credSeal, e = a.Secret.Seal(raw)
		clear(raw)
		if e != nil {
			return nil, e
		}
	}
	res, e := a.Jobs.EnqueueSealedWithReservation(ctx, "repo.create", jarg, "repo:"+rid, func(c context.Context, tx *sql.Tx, j *store.Job) error {
		var s3Nonce, s3Cipher, sftpNonce, sftpCipher []byte
		if v.Kind == "s3" {
			s3Nonce, s3Cipher = credSeal.Nonce, credSeal.Ciphertext
		} else if v.Kind == "sftp" {
			sftpNonce, sftpCipher = credSeal.Nonce, credSeal.Ciphertext
		}
		return a.Store.ReserveRepoTx(c, tx, store.Repo{ID: rid, Name: v.Name, Kind: v.Kind, Location: v.Location, Role: v.Role, Created: a.Now()}, j, sealed.Nonce, sealed.Ciphertext, s3Nonce, s3Cipher, sftpNonce, sftpCipher)
	})
	clear([]byte(pw))
	if errors.Is(e, store.ErrSiteConflict) {
		return nil, rpc.Errf("conflict", "Repo name or panel repo already exists")
	}
	return res, e
}
func repoCreateExec(ctx context.Context, a *agent.Agent, j *jobs.Job) error {
	if !strings.HasPrefix(j.ObjectKey, "repo:") || !id.Valid(strings.TrimPrefix(j.ObjectKey, "repo:")) {
		return rpc.Errf("bad_request", "Invalid repo job key")
	}
	repoID := strings.TrimPrefix(j.ObjectKey, "repo:")
	unlock, e := a.Jobs.LockRepo(ctx, repoID)
	if e != nil {
		return e
	}
	defer unlock()
	reserved, e := a.Store.RepoByID(ctx, repoID)
	if errors.Is(e, sql.ErrNoRows) {
		return rpc.Errf("precondition_failed", "Repo reservation was deleted")
	} else if e != nil {
		return jobs.ErrRetry
	}
	raw, e := a.Jobs.OpenInput(j)
	if e != nil {
		return jobs.ErrRetry
	}
	defer clear(raw)
	var v repoJobArgs
	if e = json.Unmarshal(raw, &v); e != nil {
		return rpc.Errf("bad_request", "Invalid repo job")
	}
	if e = v.Validate(); e != nil {
		return e
	}
	if reserved.ID != v.RepoID || reserved.Name != v.Name || reserved.Kind != v.Kind || reserved.Location != v.Location || reserved.Role != v.Role {
		return rpc.Errf("precondition_failed", "Repo reservation does not match create job")
	}
	repo := restic.Repo{Kind: v.Kind, Location: v.Location}
	c := restic.New(a.Exec)
	e = c.Init(ctx, repo, v.Password, restic.Credentials{AWSAccessKeyID: v.Creds.AWSAccessKeyID, AWSSecretAccessKey: v.Creds.AWSSecretAccessKey, SSHKey: v.Creds.SSHKey})
	if e != nil {
		var x *restic.ExitError
		if errors.As(e, &x) {
			return rpc.Errf(x.RPCCode(), fmt.Sprintf("Restic init failed (%d)", x.Code))
		}
		return e
	}
	b, _ := json.Marshal(map[string]string{"repo_id": v.RepoID})
	j.Result = b
	j.Step = "repo_initialized"
	if e = a.Jobs.PublishClaimOnce(ctx, j.ID, map[string]any{"password": v.Password}); e != nil {
		return jobs.ErrRetry
	}
	return nil
}
func repoList(ctx context.Context, a *agent.Agent, _ any) (any, error) {
	rs, e := a.Store.Repos(ctx)
	if e != nil {
		return nil, e
	}
	out := make([]map[string]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, map[string]string{"id": r.ID, "name": r.Name, "kind": r.Kind, "location": r.Location, "role": r.Role, "status": r.Status})
	}
	return map[string]any{"repos": out}, nil
}
func repoDelete(ctx context.Context, a *agent.Agent, args any) (any, error) {
	v := args.(*repoDeleteArgs)
	if !id.Valid(v.RepoID) {
		return nil, rpc.Errf("invalid_argument", "Invalid repo id")
	}
	acknowledged := make(map[string]bool, len(v.AckInterruptedRestoreJobs))
	for _, jobID := range v.AckInterruptedRestoreJobs {
		if !id.Valid(jobID) || acknowledged[jobID] {
			return nil, rpc.Errf("invalid_argument", "Invalid interrupted restore acknowledgement")
		}
		acknowledged[jobID] = true
	}
	unlock, e := a.Jobs.LockRepo(ctx, v.RepoID)
	if e != nil {
		return nil, e
	}
	defer unlock()
	unresolved, e := a.Store.HasUnresolvedBackup(ctx, v.RepoID)
	if e != nil {
		return nil, e
	}
	if unresolved {
		return nil, rpc.Errf("precondition_failed", "Backup recovery is still pending")
	}
	unresolved, e = a.Store.HasUnresolvedPanelBackup(ctx, v.RepoID)
	if e != nil {
		return nil, e
	}
	if unresolved {
		return nil, rpc.Errf("precondition_failed", "Panel backup recovery is still pending")
	}
	interrupted, running, ambiguous, e := a.Store.RestoreRepoRecovery(ctx, v.RepoID)
	if e != nil {
		return nil, e
	}
	if running {
		return nil, rpc.Errf("precondition_failed", "Restore recovery is still pending")
	}
	if ambiguous || len(interrupted) != len(acknowledged) {
		return nil, rpc.Errf("precondition_failed", "Interrupted restore recovery acknowledgement does not match")
	}
	for _, jobID := range interrupted {
		if !acknowledged[jobID] {
			return nil, rpc.Errf("precondition_failed", "Interrupted restore recovery acknowledgement does not match")
		}
	}
	if e := a.Store.DeleteRepo(ctx, v.RepoID); errors.Is(e, sql.ErrNoRows) {
		return nil, rpc.Errf("not_found", "Repo not found")
	} else if e != nil {
		return nil, e
	}
	return map[string]any{}, nil
}
