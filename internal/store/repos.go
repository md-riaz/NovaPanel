package store

import (
	"context"
	"database/sql"
	"errors"
	"novapanel/internal/id"
	"path/filepath"
	"strings"
)

type Repo struct {
	ID, Name, Kind, Location, Role string
	Created                        int64
}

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
	rows, e := s.db.QueryContext(ctx, `SELECT id,name,kind,location,role,created FROM repos ORDER BY name,id`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []Repo
	for rows.Next() {
		var r Repo
		if e = rows.Scan(&r.ID, &r.Name, &r.Kind, &r.Location, &r.Role, &r.Created); e != nil {
			return nil, e
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
func (s *Store) RepoByID(ctx context.Context, id string) (Repo, error) {
	var r Repo
	e := s.db.QueryRowContext(ctx, `SELECT id,name,kind,location,role,created FROM repos WHERE id=?`, id).Scan(&r.ID, &r.Name, &r.Kind, &r.Location, &r.Role, &r.Created)
	return r, e
}

func (s *Store) PanelRepo(ctx context.Context) (Repo, error) {
	var r Repo
	e := s.db.QueryRowContext(ctx, `SELECT id,name,kind,location,role,created FROM repos WHERE role='panel'`).Scan(&r.ID, &r.Name, &r.Kind, &r.Location, &r.Role, &r.Created)
	return r, e
}

func (s *Store) RepoPassword(ctx context.Context, repoID string) (ACMESealed, error) {
	var v ACMESealed
	e := s.db.QueryRowContext(ctx, `SELECT nonce,ciphertext FROM secrets WHERE name=?`, "repo:"+repoID+":password").Scan(&v.Nonce, &v.Ciphertext)
	return v, e
}

func (s *Store) RepoCredential(ctx context.Context, repoID, kind string) (ACMESealed, error) {
	if kind != "s3" && kind != "sftp" {
		return ACMESealed{}, errors.New("invalid repository credential kind")
	}
	var v ACMESealed
	e := s.db.QueryRowContext(ctx, `SELECT nonce,ciphertext FROM secrets WHERE name=?`, "repo:"+repoID+":"+kind).Scan(&v.Nonce, &v.Ciphertext)
	return v, e
}

// Snapshot creates a transactionally consistent SQLite copy using VACUUM INTO.
func (s *Store) Snapshot(ctx context.Context, destination string) error {
	if !filepath.IsAbs(destination) || strings.ContainsAny(destination, "\x00\r\n") {
		return errors.New("invalid snapshot path")
	}
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO '`+strings.ReplaceAll(destination, "'", "''")+`'`); err != nil {
		return err
	}
	return nil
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
