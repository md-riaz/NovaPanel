package jobs

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

func TestBackupRestoreLocksTargetThenRepo(t *testing.T) {
	job := Job{Verb: "backup.restore", ObjectKey: "db:01ARZ3NDEKTSV4RRFFQ69G5FAV", Args: json.RawMessage(`{"repo_id":"01ARZ3NDEKTSV4RRFFQ69G5FAW","target_kind":"db","target_ref":"01ARZ3NDEKTSV4RRFFQ69G5FAV"}`)}
	got, err := (&Queue{}).operationKeys(context.Background(), job)
	want := []string{job.ObjectKey, "repo:01ARZ3NDEKTSV4RRFFQ69G5FAW"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("keys=%v err=%v want=%v", got, err, want)
	}
	job.ObjectKey = "site:changed"
	if _, err = (&Queue{}).operationKeys(context.Background(), job); err == nil {
		t.Fatal("changed restore target accepted")
	}
}

func TestBackupRestoreHoldsRepoUntilTerminal(t *testing.T) {
	q, _, _, ctx := fixture(t)
	job, err := q.Enqueue(ctx, "backup.restore", map[string]string{
		"repo_id":     "01ARZ3NDEKTSV4RRFFQ69G5FAW",
		"target_kind": "db",
		"target_ref":  "01ARZ3NDEKTSV4RRFFQ69G5FAV",
	}, "db:01ARZ3NDEKTSV4RRFFQ69G5FAV")
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	q.SetRunner(func(context.Context, *Job) error {
		close(entered)
		<-release
		return nil
	})
	done := make(chan error, 1)
	go func() { done <- q.execute(ctx, job.Job) }()
	<-entered
	if unlock, ok := q.locks.tryLock("repo:01ARZ3NDEKTSV4RRFFQ69G5FAW"); ok {
		unlock()
		t.Fatal("repo lock released during restore execution")
	}
	close(release)
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	got, err := q.Status(ctx, job.Job.ID)
	if err != nil || got.State != "done" {
		t.Fatalf("job=%+v err=%v", got, err)
	}
	unlock, ok := q.locks.tryLock("repo:01ARZ3NDEKTSV4RRFFQ69G5FAW")
	if !ok {
		t.Fatal("repo lock retained after terminal publication")
	}
	unlock()
}
