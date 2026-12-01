package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
)

// ProvenanceIdentity is trusted SQLite evidence for one external marker.
// DatabaseID identifies the lock shared with the owning job.
type ProvenanceIdentity struct {
	Known, Resource, Live, Success bool
	DatabaseID                     string
}

var restoreScratchName = regexp.MustCompile(`^([A-Za-z0-9_]{1,49})__r[0-9]{12}$`)

func (s *Store) ProvenanceIdentity(ctx context.Context, kind, name, objID string) (ProvenanceIdentity, error) {
	var out ProvenanceIdentity
	var dbID string
	var err error
	switch kind {
	case "schema":
		err = s.db.QueryRowContext(ctx, `SELECT id FROM databases WHERE id=? AND name=?`, objID, name).Scan(&dbID)
		if errors.Is(err, sql.ErrNoRows) {
			var liveName string
			if e := s.db.QueryRowContext(ctx, `SELECT name FROM databases WHERE id=?`, objID).Scan(&liveName); e == nil {
				oldName := liveName
				if len(oldName) > 57 {
					oldName = oldName[:57]
				}
				oldName += "__old"
				m := restoreScratchName.FindStringSubmatch(name)
				if name == oldName || (m != nil && strings.HasPrefix(liveName, m[1])) {
					out.Known, out.Resource, out.DatabaseID = true, false, objID
					var active int
					if e := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE verb='backup.restore' AND object_key=? AND (state IN ('queued','running') OR code='interrupted')`, "db:"+objID).Scan(&active); e != nil {
						return out, e
					}
					out.Live = active > 0
					return out, nil
				}
			} else if !errors.Is(e, sql.ErrNoRows) {
				return out, e
			}
		}
	case "user":
		err = s.db.QueryRowContext(ctx, `SELECT db_id FROM db_users WHERE id=? AND username=? AND host='127.0.0.1'`, objID, name).Scan(&dbID)
	default:
		return out, errors.New("invalid provenance kind")
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	if err == nil {
		out.Known, out.Resource, out.DatabaseID = true, true, dbID
	}
	// Invalid JSON or a mismatched object key is not valid proof. Match both
	// resource ID and name, not merely a substring of arbitrary job arguments.
	rows, err := s.db.QueryContext(ctx, `SELECT verb, state, coalesce(code,''), json_extract(args_json,'$.db_id') FROM jobs WHERE json_valid(args_json) AND object_key = 'db:' || json_extract(args_json,'$.db_id') AND ((?='schema' AND verb IN ('database.create','database.delete') AND json_extract(args_json,'$.db_id')=? AND json_extract(args_json,'$.name')=?) OR (?='user' AND ((json_extract(args_json,'$.username')=? AND ((verb IN ('database.create','dbuser.create') AND json_extract(args_json,'$.user_id')=?) OR (verb='dbuser.delete' AND json_extract(args_json,'$.dbuser_id')=?))) OR (verb='database.delete' AND EXISTS (SELECT 1 FROM json_each(args_json,'$.users') WHERE json_extract(value,'$.id')=? AND json_extract(value,'$.username')=?)))))`, kind, objID, name, kind, name, objID, objID, objID, name)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var verb, state, code, jobDB string
		if err = rows.Scan(&verb, &state, &code, &jobDB); err != nil {
			return out, err
		}
		if out.DatabaseID != "" && out.DatabaseID != jobDB {
			return ProvenanceIdentity{}, errors.New("conflicting provenance identities")
		}
		out.Known, out.DatabaseID = true, jobDB
		if state == "done" {
			out.Success = out.Success || verb == "database.create" || verb == "dbuser.create"
		} else if state != "failed" || code == "interrupted" {
			out.Live = true
		}
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	if err = rows.Close(); err != nil {
		return out, err
	}
	if out.Known {
		// Deletion and rotation share the parent key even when their args do not
		// carry the child ID. Leave all live parent operations to the worker.
		var count int
		if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE object_key=? AND state IN ('queued','running')`, "db:"+out.DatabaseID).Scan(&count); err != nil {
			return out, err
		}
		out.Live = out.Live || count != 0
	}
	return out, nil
}
