package verbs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"novapanel/internal/agent"
	"novapanel/internal/jobs"
	"novapanel/internal/rpcerr"
	"novapanel/internal/store"
)

const restoreDeleteRepoID = "01ARZ3NDEKTSV4RRFFQ69G5FAV"

func restoreDeleteFixture(t *testing.T) (context.Context, *store.Store, *agent.Agent) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err = s.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO repos(id,name,kind,role,location,created) VALUES(?,?,?,?,?,?)`, restoreDeleteRepoID, "restore", "local", "site", "/repo", 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	a := &agent.Agent{Store: s, Jobs: jobs.NewQueue(s, nil, nil)}
	return ctx, s, a
}

func addRestoreRecoveryJob(t *testing.T, ctx context.Context, s *store.Store, jobID, state, code, repoID string) {
	t.Helper()
	args, err := json.Marshal(map[string]string{"repo_id": repoID})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CreateJob(ctx, store.Job{ID: jobID, Verb: "backup.restore", Args: args, ObjectKey: "site:01ARZ3NDEKTSV4RRFFQ69G5FAZ", State: state, Code: code}); err != nil {
		t.Fatal(err)
	}
}

func requireRestoreDeleteRefusal(t *testing.T, err error) {
	t.Helper()
	var coded *rpcerr.CodedError
	if !errors.As(err, &coded) || coded.Code != "precondition_failed" {
		t.Fatalf("delete error=%v", err)
	}
}

func TestRepoDeleteRequiresExactInterruptedRestoreAcknowledgements(t *testing.T) {
	ctx, s, a := restoreDeleteFixture(t)
	const first = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	const second = "01ARZ3NDEKTSV4RRFFQ69G5FAX"
	addRestoreRecoveryJob(t, ctx, s, first, "failed", "interrupted", restoreDeleteRepoID)
	addRestoreRecoveryJob(t, ctx, s, second, "failed", "interrupted", restoreDeleteRepoID)
	for _, acknowledgements := range [][]string{nil, {first}, {first, second, "01ARZ3NDEKTSV4RRFFQ69G5FAY"}, {"01ARZ3NDEKTSV4RRFFQ69G5FAY"}} {
		_, err := repoDelete(ctx, a, &repoDeleteArgs{RepoID: restoreDeleteRepoID, AckInterruptedRestoreJobs: acknowledgements})
		requireRestoreDeleteRefusal(t, err)
	}
	if _, err := s.RepoByID(ctx, restoreDeleteRepoID); err != nil {
		t.Fatalf("refused repo was removed: %v", err)
	}
}

func TestRepoDeleteAcceptsExactInterruptedRestoreSet(t *testing.T) {
	ctx, s, a := restoreDeleteFixture(t)
	const first = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	const second = "01ARZ3NDEKTSV4RRFFQ69G5FAX"
	addRestoreRecoveryJob(t, ctx, s, first, "failed", "interrupted", restoreDeleteRepoID)
	addRestoreRecoveryJob(t, ctx, s, second, "failed", "interrupted", restoreDeleteRepoID)
	if _, err := repoDelete(ctx, a, &repoDeleteArgs{RepoID: restoreDeleteRepoID, AckInterruptedRestoreJobs: []string{second, first}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RepoByID(ctx, restoreDeleteRepoID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("repo remains: %v", err)
	}
}

func TestQueuedRestoreDoesNotBlockRepoDelete(t *testing.T) {
	ctx, s, a := restoreDeleteFixture(t)
	addRestoreRecoveryJob(t, ctx, s, "01ARZ3NDEKTSV4RRFFQ69G5FAW", "queued", "", restoreDeleteRepoID)
	if _, err := repoDelete(ctx, a, &repoDeleteArgs{RepoID: restoreDeleteRepoID}); err != nil {
		t.Fatal(err)
	}
}

func TestRunningRestoreBlocksRepoDelete(t *testing.T) {
	ctx, s, a := restoreDeleteFixture(t)
	addRestoreRecoveryJob(t, ctx, s, "01ARZ3NDEKTSV4RRFFQ69G5FAW", "running", "", restoreDeleteRepoID)
	_, err := repoDelete(ctx, a, &repoDeleteArgs{RepoID: restoreDeleteRepoID})
	requireRestoreDeleteRefusal(t, err)
	if _, err = s.RepoByID(ctx, restoreDeleteRepoID); err != nil {
		t.Fatalf("repo was removed: %v", err)
	}
}

func TestRestoreAcknowledgementCannotOverridePrimaryRecovery(t *testing.T) {
	ctx, s, a := restoreDeleteFixture(t)
	const jobID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	addRestoreRecoveryJob(t, ctx, s, jobID, "failed", "interrupted", restoreDeleteRepoID)
	if err := s.RecordBackup(ctx, store.Backup{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAX", RepoID: restoreDeleteRepoID, TargetKind: "db", TargetRef: "db", State: "running", Created: 1}); err != nil {
		t.Fatal(err)
	}
	_, err := repoDelete(ctx, a, &repoDeleteArgs{RepoID: restoreDeleteRepoID, AckInterruptedRestoreJobs: []string{jobID}})
	requireRestoreDeleteRefusal(t, err)
	if _, err = s.RepoByID(ctx, restoreDeleteRepoID); err != nil {
		t.Fatalf("repo was removed: %v", err)
	}
}

func TestRestoreAcknowledgementCannotOverridePanelRecovery(t *testing.T) {
	ctx, s, a := restoreDeleteFixture(t)
	const restoreJobID = "01ARZ3NDEKTSV4RRFFQ69G5FAW"
	addRestoreRecoveryJob(t, ctx, s, restoreJobID, "failed", "interrupted", restoreDeleteRepoID)
	args, err := json.Marshal(map[string]string{"repo_id": restoreDeleteRepoID})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.CreateJob(ctx, store.Job{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAX", Verb: "panel.backup_config", Args: args, ObjectKey: "panel", State: "failed", Code: "interrupted"}); err != nil {
		t.Fatal(err)
	}
	_, err = repoDelete(ctx, a, &repoDeleteArgs{RepoID: restoreDeleteRepoID, AckInterruptedRestoreJobs: []string{restoreJobID}})
	requireRestoreDeleteRefusal(t, err)
	if _, err = s.RepoByID(ctx, restoreDeleteRepoID); err != nil {
		t.Fatalf("repo was removed: %v", err)
	}
}

func TestRepoDeleteRefusesAmbiguousInterruptedRestoreBinding(t *testing.T) {
	ctx, s, a := restoreDeleteFixture(t)
	if err := s.CreateJob(ctx, store.Job{ID: "01ARZ3NDEKTSV4RRFFQ69G5FAW", Verb: "backup.restore", Args: json.RawMessage(`{}`), ObjectKey: "db:01ARZ3NDEKTSV4RRFFQ69G5FAZ", State: "failed", Code: "interrupted"}); err != nil {
		t.Fatal(err)
	}
	_, err := repoDelete(ctx, a, &repoDeleteArgs{RepoID: restoreDeleteRepoID})
	requireRestoreDeleteRefusal(t, err)
}
