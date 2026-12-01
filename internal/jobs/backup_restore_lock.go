package jobs

import (
	"encoding/json"
	"errors"

	"novapanel/internal/id"
)

func backupRestoreKeys(j Job) ([]string, bool, error) {
	if j.Verb != "backup.restore" {
		return nil, false, nil
	}
	var v struct {
		RepoID     string `json:"repo_id"`
		TargetKind string `json:"target_kind"`
		TargetRef  string `json:"target_ref"`
	}
	if json.Unmarshal(j.Args, &v) != nil || !id.Valid(v.RepoID) || !id.Valid(v.TargetRef) || (v.TargetKind != "site" && v.TargetKind != "db") || j.ObjectKey != v.TargetKind+":"+v.TargetRef {
		return nil, true, errors.New("jobs: invalid backup restore lock identity")
	}
	return []string{j.ObjectKey, "repo:" + v.RepoID}, true, nil
}
