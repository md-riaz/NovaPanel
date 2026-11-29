package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRepoPanelUniquenessAndDelete(t *testing.T) {
	s, e := Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	ctx := context.Background()
	reserve := func(id, name, role string) error {
		return s.Tx(ctx, func(tx *sql.Tx) error {
			return s.ReserveRepoTx(ctx, tx, Repo{ID: id, Name: name, Kind: "local", Location: "/backup/" + name, Role: role, Created: 1}, &Job{ID: "job-" + id}, []byte{1}, []byte{2}, nil, nil, nil, nil)
		})
	}
	if e = reserve("repo1", "one", "panel"); e != nil {
		t.Fatal(e)
	}
	if e = reserve("repo2", "two", "panel"); !errors.Is(e, ErrSiteConflict) {
		t.Fatalf("second panel repo should conflict: %v", e)
	}
	rs, e := s.Repos(ctx)
	if e != nil || len(rs) != 1 || rs[0].ID != "repo1" {
		t.Fatalf("repos %#v, %v", rs, e)
	}
	if e = s.DeleteRepo(ctx, "repo1"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.RepoByID(ctx, "repo1"); !errors.Is(e, sql.ErrNoRows) {
		t.Fatalf("repo retained: %v", e)
	}
}

func TestSnapshotVACUUMIntoIncludesCommittedWALWrites(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "panel.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Tx(ctx, func(tx *sql.Tx) error {
		if _, e := tx.ExecContext(ctx, "CREATE TABLE wal_probe(value TEXT NOT NULL)"); e != nil {
			return e
		}
		_, e := tx.ExecContext(ctx, "INSERT INTO wal_probe(value) VALUES(?)", "committed-in-wal")
		return e
	}); err != nil {
		t.Fatal(err)
	}
	wal, err := os.Stat(path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	if wal.Size() == 0 {
		t.Fatal("expected uncheckpointed WAL data before snapshot")
	}
	snapshot := filepath.Join(t.TempDir(), "snapshot.db")
	if err = s.Snapshot(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	copyDB, err := sql.Open("sqlite", snapshot)
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	var got string
	if err = copyDB.QueryRowContext(ctx, "SELECT value FROM wal_probe").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "committed-in-wal" {
		t.Fatalf("snapshot value=%q", got)
	}
}
