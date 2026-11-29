package store

import (
	"context"
	"database/sql"
	"errors"
	"novapanel/internal/id"
)

type Repo struct {
	ID, Name, Kind, Location, Role string
	Created                        int64
}

type RepoSecret struct{ Nonce, Ciphertext []byte }

func (s *Store) RepoSecret(ctx context.Context, repoID, key string) (RepoSecret, error) {
	var v RepoSecret
	err := s.db.QueryRowContext(ctx, `SELECT nonce,ciphertext FROM secrets WHERE name=?`, `repo:`+repoID+`:`+key).Scan(&v.Nonce, &v.Ciphertext)
	return v, err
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
