CREATE TABLE backups (
  id          TEXT PRIMARY KEY,
  repo_id     TEXT NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  target_kind TEXT NOT NULL CHECK (target_kind IN ('site','db','panel')),
  target_ref  TEXT NOT NULL,
  snapshot_id TEXT,
  bytes       INTEGER,
  state       TEXT NOT NULL,
  created     INTEGER NOT NULL
);
CREATE INDEX idx_backups_repo_created ON backups(repo_id, created DESC, id);
CREATE INDEX idx_backups_target ON backups(target_ref, created DESC, id);
