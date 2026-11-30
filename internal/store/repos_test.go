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
			if err := insertJob(ctx, tx, Job{ID: "job-" + id, Verb: "repo.create", ObjectKey: "repo:" + id, State: "queued"}); err != nil {
				return err
			}
			return s.ReserveRepoTx(ctx, tx, Repo{ID: id, Name: name, Kind: "local", Location: "/backup/" + name, Role: role, Created: 1}, &Job{ID: "job-" + id}, []byte{1}, []byte{2}, nil, nil, nil, nil)
		})
	}
	if e = reserve("repo1", "one", "panel"); e != nil {
		t.Fatal(e)
	}
	if _, e = s.RequireRepoReady(ctx, "repo1"); !errors.Is(e, ErrRepoNotReady) {
		t.Fatalf("pending repo accepted: %v", e)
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

func TestRepoReadinessTracksCreateJobAndFailsClosedForLegacy(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err = s.Tx(ctx, func(tx *sql.Tx) error {
		if err := insertJob(ctx, tx, Job{ID: "create", Verb: "repo.create", ObjectKey: "repo:repo1", State: "queued"}); err != nil {
			return err
		}
		return s.ReserveRepoTx(ctx, tx, Repo{ID: "repo1", Name: "one", Kind: "local", Location: "/one", Role: "site", Created: 1}, &Job{ID: "create"}, []byte{1}, []byte{2}, nil, nil, nil, nil)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RequireRepoReady(ctx, "repo1"); !errors.Is(err, ErrRepoNotReady) {
		t.Fatalf("queued repo accepted: %v", err)
	}
	j, err := s.GetJob(ctx, "create")
	if err != nil {
		t.Fatal(err)
	}
	j.State = "done"
	if err = s.UpdateJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if r, err := s.RequireRepoReady(ctx, "repo1"); err != nil || r.Status != "ready" {
		t.Fatalf("completed repo: %+v %v", r, err)
	}
	if err = s.Tx(ctx, func(tx *sql.Tx) error {
		return s.ReserveRepoTx(ctx, tx, Repo{ID: "repo2", Name: "legacy", Kind: "local", Location: "/legacy", Role: "site", Created: 1}, &Job{ID: "missing"}, []byte{1}, []byte{2}, nil, nil, nil, nil)
	}); err != nil {
		t.Fatal(err)
	}
	if r, err := s.RepoByID(ctx, "repo2"); err != nil || r.Status != "failed" {
		t.Fatalf("legacy repo did not fail closed: %+v %v", r, err)
	}
}
