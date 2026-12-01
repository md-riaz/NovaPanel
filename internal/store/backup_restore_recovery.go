package store

import (
	"context"
	"encoding/json"

	"novapanel/internal/id"
)

// InterruptedRestoreJobs returns terminal restore jobs that still bind to repoID.
// Ambiguous legacy or corrupt bindings make every repository fail closed.
func (s *Store) InterruptedRestoreJobs(ctx context.Context, repoID string) ([]string, bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,args_json FROM jobs WHERE verb='backup.restore' AND state='failed' AND code='interrupted' ORDER BY id`)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var ids []string
	ambiguous := false
	for rows.Next() {
		var jobID string
		var raw []byte
		if err = rows.Scan(&jobID, &raw); err != nil {
			return nil, false, err
		}
		var args struct {
			RepoID string `json:"repo_id"`
		}
		if json.Unmarshal(raw, &args) != nil || !id.Valid(jobID) || !id.Valid(args.RepoID) {
			ambiguous = true
			continue
		}
		if args.RepoID == repoID {
			ids = append(ids, jobID)
		}
	}
	return ids, ambiguous, rows.Err()
}
