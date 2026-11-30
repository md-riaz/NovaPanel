CREATE TABLE repos (
  id        TEXT PRIMARY KEY,
  name      TEXT NOT NULL UNIQUE,
  kind      TEXT NOT NULL CHECK (kind IN ('local','sftp','s3')),
  role      TEXT NOT NULL DEFAULT 'site' CHECK (role IN ('site','panel')),
  location  TEXT NOT NULL,
  retention_json TEXT NOT NULL DEFAULT '{"keep_daily":7,"keep_weekly":4,"keep_monthly":6}',
  created   INTEGER NOT NULL
);
CREATE UNIQUE INDEX idx_repos_single_panel ON repos(role) WHERE role='panel';
