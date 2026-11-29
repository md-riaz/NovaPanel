package store

import (
	"context"
	"database/sql"
	"errors"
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
