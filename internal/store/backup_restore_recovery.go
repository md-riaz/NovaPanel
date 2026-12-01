package store

import (
	"context"
	"encoding/json"

	"novapanel/internal/id"
)

// RestoreRepoRecovery returns running and terminal restore jobs that still bind
// to repoID. Ambiguous legacy or corrupt bindings make every repo fail closed.
func (s *Store) RestoreRepoRecovery(ctx context.Context, repoID string) ([]string, bool, bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,state,args_json FROM jobs WHERE verb='backup.restore' AND (state='running' OR (state='failed' AND code='interrupted')) ORDER BY id`)
	if err != nil {
		return nil, false, false, err
	}
	defer rows.Close()
	var ids []string
	running := false
	ambiguous := false
	for rows.Next() {
		var jobID, state string
		var raw []byte
		if err = rows.Scan(&jobID, &state, &raw); err != nil {
			return nil, false, false, err
		}
		var args struct {
			RepoID string `json:"repo_id"`
		}
		if json.Unmarshal(raw, &args) != nil || !id.Valid(jobID) || !id.Valid(args.RepoID) {
			ambiguous = true
			continue
		}
		if args.RepoID == repoID {
			if state == "running" {
				running = true
			} else {
				ids = append(ids, jobID)
			}
		}
	}
	return ids, running, ambiguous, rows.Err()
}
