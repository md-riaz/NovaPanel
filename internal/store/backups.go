package store

import (
	"context"
	"errors"
)

type Backup struct {
	ID, RepoID, SnapshotID, TargetKind, TargetRef, State string
	Bytes, Created                                       int64
}

func (s *Store) RecordBackup(ctx context.Context, b Backup) error {
	if b.ID == "" || b.RepoID == "" || b.State == "" {
		return errors.New("invalid backup record")
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO backups(id,repo_id,target_kind,target_ref,snapshot_id,bytes,state,created) VALUES(?,?,?,?,?,?,?,?)`, b.ID, b.RepoID, b.TargetKind, b.TargetRef, b.SnapshotID, b.Bytes, b.State, b.Created)
	return err
}

func (s *Store) CompleteBackup(ctx context.Context, id, snapshotID string, bytes int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE backups SET snapshot_id=?,bytes=?,state='complete' WHERE id=? AND state IN ('pending','running')`, snapshotID, bytes, id)
	return err
}

func (s *Store) FailBackup(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE backups SET state='failed' WHERE id=? AND state IN ('pending','running')`, id)
	return err
}

func (s *Store) HasUnresolvedBackup(ctx context.Context, repoID string) (bool, error) {
	var unresolved bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM backups WHERE repo_id=? AND state='running')`, repoID).Scan(&unresolved)
	return unresolved, err
}

// HasUnresolvedPanelBackup reports interrupted self-backups that still need repo credentials.
func (s *Store) HasUnresolvedPanelBackup(ctx context.Context, repoID string) (bool, error) {
	var unresolved bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs WHERE verb='panel.backup_config' AND object_key='panel' AND state='failed' AND code='interrupted' AND json_valid(args_json) AND json_extract(args_json,'$.repo_id')=?)`, repoID).Scan(&unresolved)
	return unresolved, err
}

func (s *Store) Backups(ctx context.Context, repoID, targetRef string) ([]Backup, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,repo_id,coalesce(snapshot_id,''),target_kind,target_ref,state,coalesce(bytes,0),created FROM backups WHERE state='complete' AND (?='' OR repo_id=?) AND (?='' OR target_ref=?) ORDER BY created DESC,id`, repoID, repoID, targetRef, targetRef)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Backup{}
	for rows.Next() {
		var b Backup
		if err = rows.Scan(&b.ID, &b.RepoID, &b.SnapshotID, &b.TargetKind, &b.TargetRef, &b.State, &b.Bytes, &b.Created); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) Backup(ctx context.Context, id string) (Backup, error) {
	var b Backup
	err := s.db.QueryRowContext(ctx, `SELECT id,repo_id,coalesce(snapshot_id,''),target_kind,target_ref,state,coalesce(bytes,0),created FROM backups WHERE id=?`, id).Scan(&b.ID, &b.RepoID, &b.SnapshotID, &b.TargetKind, &b.TargetRef, &b.State, &b.Bytes, &b.Created)
	return b, err
}
