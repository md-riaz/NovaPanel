package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"novapanel/internal/id"
	"path/filepath"
	"strings"
)

type Repo struct {
	ID, Name, Kind, Location, Role string
	Status                         string
	Created                        int64
}

type RepoSealed struct{ Nonce, Ciphertext []byte }
type RepoSecrets struct{ Password, S3, SFTP RepoSealed }

var ErrRepoNotReady = errors.New("repo is not ready")

const repoStatusSQL = `CASE WHEN j.id IS NULL OR j.state='failed' THEN 'failed' WHEN j.state='done' THEN 'ready' ELSE 'pending' END`
const repoJobJoin = `LEFT JOIN jobs j ON j.id=(SELECT id FROM jobs WHERE verb='repo.create' AND object_key='repo:'||repos.id ORDER BY created DESC,id DESC LIMIT 1)`

func (s *Store) ReserveRepoTx(ctx context.Context, tx *sql.Tx, repo Repo, job *Job, passwordNonce, passwordCipher []byte, s3Nonce, s3Cipher, sftpNonce, sftpCipher []byte) error {
	if repo.ID == "" || repo.Name == "" || job == nil || len(passwordNonce) == 0 || len(passwordCipher) == 0 {
		return errors.New("invalid repo reservation")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO repos(id,name,kind,role,location,created) VALUES(?,?,?,?,?,?)`, repo.ID, repo.Name, repo.Kind, repo.Role, repo.Location, repo.Created); err != nil {
		return siteWriteError(err)
	}
	for _, v := range []struct {
		name          string
		nonce, cipher []byte
	}{{"password", passwordNonce, passwordCipher}, {"s3", s3Nonce, s3Cipher}, {"sftp", sftpNonce, sftpCipher}} {
		if len(v.cipher) == 0 {
			continue
		}
		sid, e := id.New()
		if e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, `INSERT INTO secrets(id,name,nonce,ciphertext,created) VALUES(?,?,?,?,?)`, sid, "repo:"+repo.ID+":"+v.name, v.nonce, v.cipher, repo.Created); e != nil {
			return e
		}
	}
	return nil
}

func (s *Store) Repos(ctx context.Context) ([]Repo, error) {
	rows, e := s.db.QueryContext(ctx, `SELECT repos.id,repos.name,repos.kind,repos.location,repos.role,`+repoStatusSQL+`,repos.created FROM repos `+repoJobJoin+` ORDER BY repos.name,repos.id`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []Repo
	for rows.Next() {
		var r Repo
		if e = rows.Scan(&r.ID, &r.Name, &r.Kind, &r.Location, &r.Role, &r.Status, &r.Created); e != nil {
			return nil, e
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
func (s *Store) RepoByID(ctx context.Context, id string) (Repo, error) {
	var r Repo
	e := s.db.QueryRowContext(ctx, `SELECT repos.id,repos.name,repos.kind,repos.location,repos.role,`+repoStatusSQL+`,repos.created FROM repos `+repoJobJoin+` WHERE repos.id=?`, id).Scan(&r.ID, &r.Name, &r.Kind, &r.Location, &r.Role, &r.Status, &r.Created)
	return r, e
}

func (s *Store) RequireRepoReady(ctx context.Context, id string) (Repo, error) {
	r, err := s.RepoByID(ctx, id)
	if err != nil {
		return r, err
	}
	if r.Status != "ready" {
		return r, fmt.Errorf("%w: %s", ErrRepoNotReady, r.Status)
	}
	return r, nil
}

func (s *Store) RepoSecrets(ctx context.Context, id string) (RepoSecrets, error) {
	var out RepoSecrets
	for _, v := range []struct {
		name string
		seal *RepoSealed
	}{{"password", &out.Password}, {"s3", &out.S3}, {"sftp", &out.SFTP}} {
		err := s.db.QueryRowContext(ctx, `SELECT nonce,ciphertext FROM secrets WHERE name=?`, "repo:"+id+":"+v.name).Scan(&v.seal.Nonce, &v.seal.Ciphertext)
		if errors.Is(err, sql.ErrNoRows) && v.name != "password" {
			continue
		}
		if err != nil {
			return RepoSecrets{}, err
		}
	}
	return out, nil
}

// Snapshot writes a transactionally consistent standalone database copy.
func (s *Store) Snapshot(ctx context.Context, destination string) error {
	destination = filepath.Clean(destination)
	if destination == "." || strings.ContainsRune(destination, '\x00') {
		return errors.New("invalid snapshot destination")
	}
	_, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, destination)
	return err
}
func (s *Store) DeleteRepo(ctx context.Context, id string) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		r, e := tx.ExecContext(ctx, `DELETE FROM repos WHERE id=?`, id)
		if e != nil {
			return e
		}
		n, e := r.RowsAffected()
		if e == nil && n == 0 {
			return sql.ErrNoRows
		}
		if e != nil {
			return e
		}
		_, e = tx.ExecContext(ctx, `DELETE FROM secrets WHERE name LIKE ? ESCAPE '\'`, "repo:"+id+":%")
		return e
	})
}
