package jobs

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/md-riaz/NovaPanel/next/internal/control"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
)

var owner = control.Actor{ID: "owner"}

type applyFunc func(context.Context, string, control.Intent) (control.Outcome, error)

func (fn applyFunc) Apply(ctx context.Context, id string, intent control.Intent) (control.Outcome, error) {
	return fn(ctx, id, intent)
}

var success = applyFunc(func(context.Context, string, control.Intent) (control.Outcome, error) {
	return control.Outcome{}, nil
})

func openDB(t *testing.T, path string) (*db.DB, context.Context) {
	t.Helper()
	conn, err := db.Open(db.Config{URL: "sqlite:" + filepath.ToSlash(path)}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := (db.Migrator{DB: conn, Migrations: []db.Migration{migration}}).Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	return conn, conn.Context(t.Context())
}

func admit(t *testing.T, ctx context.Context, store *Store, key string, intent control.Intent) control.Job {
	t.Helper()
	job, err := store.Admit(ctx, owner, key, intent)
	if err != nil || !stableID.MatchString(job.ID) || !stableID.MatchString(job.SiteID) {
		t.Fatalf("admit %s: %+v, %v", intent.Kind, job, err)
	}
	return job
}

func deliver(t *testing.T, ctx context.Context, store *Store, executor control.Executor, id, want string) control.Job {
	t.Helper()
	if err := store.deliver(ctx, executor, id); err != nil {
		t.Fatal(err)
	}
	job, err := store.Job(ctx, id)
	if err != nil || job.Status != want {
		t.Fatalf("job: %+v, %v; want %s", job, err, want)
	}
	return job
}

func TestRecoveryAfterCommitAndInterruptedHostReply(t *testing.T) {
	path := filepath.Join(t.TempDir(), "panel.sqlite")
	conn, ctx := openDB(t, path)
	initial := &Store{}
	initial.FailNextNotificationForTest()
	request := control.Intent{Kind: control.CreateSite, Domain: "EXAMPLE.test", Workload: "static"}
	first := admit(t, ctx, initial, "create", request)
	notified, err := db.SelectOne[int](ctx, `SELECT notified FROM starter_jobs WHERE id = ?`, first.ID)
	if err != nil || notified != 0 || initial.failWake.Load() {
		t.Fatal("the injected failure did not consume the after-commit notification")
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	conn, ctx = openDB(t, path)
	reopened := &Store{}
	request.Domain = "example.test"
	if replay := admit(t, ctx, reopened, "create", request); replay != first {
		t.Fatalf("replay: %+v; first: %+v", replay, first)
	}
	conflict := request
	conflict.Workload = "php"
	if _, err := reopened.Admit(ctx, owner, "create", conflict); !errors.Is(err, control.ErrConflict) {
		t.Fatalf("idempotency mismatch: %v", err)
	}
	effects := map[string]int{}
	var attempts int
	executor := applyFunc(func(_ context.Context, id string, intent control.Intent) (control.Outcome, error) {
		attempts++
		if id != first.ID || intent.SiteID != first.SiteID || intent.Domain != request.Domain {
			t.Errorf("changed replay input: %q %+v", id, intent)
		}
		if effects[id] == 0 {
			effects[id]++
			return control.Outcome{}, control.ErrUnavailable
		}
		return control.Outcome{}, nil
	})
	deliver(t, ctx, reopened, executor, first.ID, "queued")
	if site, err := reopened.Site(ctx, first.SiteID); err != nil || site.Status != "provisioning" {
		t.Fatalf("committed an unconfirmed host effect: %+v, %v", site, err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	_, ctx = openDB(t, path)
	worker := &Store{}
	runCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- worker.Run(runCtx, executor) }()
	for {
		job, err := worker.Job(ctx, first.ID)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == "succeeded" {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("worker stopped before replay: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	deliver(t, ctx, worker, executor, first.ID, "succeeded")
	if attempts != 2 || effects[first.ID] != 1 {
		t.Fatalf("attempts = %d, effects = %v", attempts, effects)
	}
}

func TestRollbackDoesNotPublishAnOperation(t *testing.T) {
	_, ctx := openDB(t, filepath.Join(t.TempDir(), "panel.sqlite"))
	store := &Store{}
	store.FailNextNotificationForTest()
	rolledBack := errors.New("rollback")
	var pending control.Job
	if err := db.Transaction(ctx, func(ctx context.Context) error {
		pending = admit(t, ctx, store, "rollback", control.Intent{Kind: control.CreateSite, Domain: "rollback.test", Workload: "php"})
		return rolledBack
	}); !errors.Is(err, rolledBack) {
		t.Fatalf("rollback: %v", err)
	}
	if _, err := store.Job(ctx, pending.ID); !errors.Is(err, control.ErrNotFound) || !store.failWake.Load() {
		t.Fatalf("rollback persisted a row or notified: %v", err)
	}
}

func TestWorkerLockDoesNotBlockOtherSiteAdmission(t *testing.T) {
	path := filepath.Join(t.TempDir(), "panel.sqlite")
	_, ctx := openDB(t, path)
	store := &Store{}
	admit(t, ctx, store, "first", control.Intent{Kind: control.CreateSite, Domain: "first.test", Workload: "php"})
	runCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	entered := make(chan struct{})
	executor := applyFunc(func(ctx context.Context, _ string, _ control.Intent) (control.Outcome, error) {
		close(entered)
		<-ctx.Done()
		return control.Outcome{}, ctx.Err()
	})
	done := make(chan error, 1)
	go func() { done <- store.Run(runCtx, executor) }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("worker did not deliver: %v", err)
	case <-runCtx.Done():
		t.Fatal(runCtx.Err())
	}
	admit(t, ctx, store, "other", control.Intent{Kind: control.CreateSite, Domain: "other.test", Workload: "static"})
	lock, err := db.Open(db.Config{URL: "sqlite:" + filepath.ToSlash(path) + ".worker-lock", MaxConnections: 1}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := lock.Exec(ctx, `PRAGMA busy_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	if tx, err := lock.Begin(ctx); err == nil {
		_ = tx.Rollback(ctx)
		t.Fatal("a second worker can lock the same SQLite database")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if tx, err := lock.Begin(ctx); err != nil {
		t.Fatalf("worker did not release lock: %v", err)
	} else if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestHostNamespaceAndConcurrentMutations(t *testing.T) {
	_, ctx := openDB(t, filepath.Join(t.TempDir(), "panel.sqlite"))
	store := &Store{}
	var jobs [2]control.Job
	var errs [2]error
	var group sync.WaitGroup
	begin := make(chan struct{})
	for index, key := range []string{"one", "two"} {
		group.Go(func() {
			<-begin
			jobs[index], errs[index] = store.Admit(ctx, owner, key, control.Intent{Kind: control.CreateSite, Domain: "race.test", Workload: "php"})
		})
	}
	close(begin)
	group.Wait()
	var winner control.Job
	for index, err := range errs {
		if err == nil && winner.ID == "" {
			winner = jobs[index]
		} else if !errors.Is(err, control.ErrConflict) {
			t.Fatalf("race results: %v", errs)
		}
	}
	if winner.ID == "" {
		t.Fatalf("no successful claim: %v", errs)
	}
	if notified, err := db.SelectOne[int](ctx, `SELECT notified FROM starter_jobs WHERE id = ?`, winner.ID); err != nil || notified != 1 {
		t.Fatalf("normal admission did not notify after commit: %d, %v", notified, err)
	}
	deliver(t, ctx, store, success, winner.ID, "succeeded")
	change := admit(t, ctx, store, "change", control.Intent{Kind: control.ChangeDomain, SiteID: winner.SiteID, Domain: "target.test"})
	remove := control.Intent{Kind: control.RemoveSite, SiteID: winner.SiteID}
	if _, err := store.Admit(ctx, owner, "remove", remove); !errors.Is(err, control.ErrConflict) {
		t.Fatalf("same site admitted a concurrent operation: %v", err)
	}
	second := control.Intent{Kind: control.CreateSite, Domain: "target.test", Workload: "static"}
	if _, err := store.Admit(ctx, owner, "target", second); !errors.Is(err, control.ErrConflict) {
		t.Fatalf("change did not reserve global domain: %v", err)
	}
	if _, err := db.Exec(ctx, `DELETE FROM starter_domain_claims WHERE domain = 'target.test'`); err != nil {
		t.Fatal(err)
	}
	blocked := applyFunc(func(context.Context, string, control.Intent) (control.Outcome, error) {
		t.Fatal("invoked host without its domain claim")
		return control.Outcome{}, nil
	})
	deliver(t, ctx, store, blocked, change.ID, "failed")
	other := admit(t, ctx, store, "target", second)
	deliver(t, ctx, store, success, other.ID, "succeeded")
	backup := admit(t, ctx, store, "backup", control.Intent{Kind: control.BackupSite, SiteID: winner.SiteID})
	deliver(t, ctx, store, success, backup.ID, "succeeded")
	if _, err := store.Admit(ctx, owner, "wrong-backup", control.Intent{Kind: control.RestoreSite, SiteID: other.SiteID, BackupID: backup.ID}); !errors.Is(err, control.ErrNotFound) {
		t.Fatalf("accepted another site's backup: %v", err)
	}
	restore := admit(t, ctx, store, "restore", control.Intent{Kind: control.RestoreSite, SiteID: winner.SiteID, BackupID: backup.ID})
	deliver(t, ctx, store, success, restore.ID, "succeeded")
	removal := admit(t, ctx, store, "remove", remove)
	deliver(t, ctx, store, success, removal.ID, "succeeded")
	if _, err := store.Site(ctx, winner.SiteID); !errors.Is(err, control.ErrNotFound) {
		t.Fatalf("removed site remained live: %v", err)
	}
	if history, err := store.Jobs(ctx, winner.SiteID); err != nil || len(history) != 5 || history[1].ID != restore.ID {
		t.Fatalf("removed site's history: %+v, %v", history, err)
	}
	if _, err := store.Admit(ctx, owner, "same-id", control.Intent{Kind: control.CreateSite, SiteID: winner.SiteID, Domain: "race.test", Workload: "php"}); !errors.Is(err, control.ErrConflict) {
		t.Fatalf("reused removed site's identity: %v", err)
	}
	admit(t, ctx, store, "reuse-domain", control.Intent{Kind: control.CreateSite, Domain: "race.test", Workload: "static"})
}

func TestOnlyReadLogsCanStoreBoundedOutput(t *testing.T) {
	_, ctx := openDB(t, filepath.Join(t.TempDir(), "panel.sqlite"))
	store := &Store{}
	first := admit(t, ctx, store, "create", control.Intent{Kind: control.CreateSite, Domain: "logs.test", Workload: "static"})
	secret := "untrusted host message"
	executor := applyFunc(func(context.Context, string, control.Intent) (control.Outcome, error) {
		return control.Outcome{Output: strings.Repeat("ä", maxLogOutput) + "\x1b\nlast", Message: secret}, nil
	})
	if job := deliver(t, ctx, store, executor, first.ID, "succeeded"); job.Output != "" || strings.Contains(job.Message, secret) {
		t.Fatalf("unexpected host data: %+v", job)
	}
	logs := admit(t, ctx, store, "logs", control.Intent{Kind: control.ReadLogs, SiteID: first.SiteID})
	if job := deliver(t, ctx, store, executor, logs.ID, "succeeded"); len(job.Output) > maxLogOutput || strings.Contains(job.Output, "\x1b") || !strings.HasSuffix(job.Output, "\nlast") || !utf8.ValidString(job.Output) {
		t.Fatal("log output not safely bounded")
	}
	if list, err := store.Jobs(ctx, first.SiteID); err != nil || len(list) != 2 || list[0].Output != "" {
		t.Fatal("job summaries exposed log output")
	}
	failed := admit(t, ctx, store, "failed", control.Intent{Kind: control.ReadLogs, SiteID: first.SiteID})
	broken := applyFunc(func(context.Context, string, control.Intent) (control.Outcome, error) {
		return control.Outcome{Output: secret, Message: secret}, errors.New(secret)
	})
	if job := deliver(t, ctx, store, broken, failed.ID, "failed"); job.Output != "" || strings.Contains(job.Message, secret) {
		t.Fatalf("unexpected host failure data: %+v", job)
	}
}
