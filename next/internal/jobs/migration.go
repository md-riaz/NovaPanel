package jobs

import (
	"context"

	"go.laravel.com/db"
)

var migration = db.Migration{
	Name: "2026_12_04_180000_jobs_create_starter_operation_store",
	Run: func(ctx context.Context) error {
		for _, query := range []string{
			`CREATE TABLE starter_sites (
				id TEXT PRIMARY KEY NOT NULL,
				domain TEXT NOT NULL,
				workload TEXT NOT NULL CHECK(workload IN ('static', 'php')),
				status TEXT NOT NULL CHECK(status IN ('provisioning', 'active', 'removed')),
				dns TEXT NOT NULL DEFAULT 'unknown',
				tls TEXT NOT NULL DEFAULT 'off',
				latest_job_id TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE TABLE starter_domain_claims (
				domain TEXT PRIMARY KEY NOT NULL,
				site_id TEXT NOT NULL REFERENCES starter_sites(id)
			)`,
			`CREATE INDEX starter_domain_claims_site ON starter_domain_claims(site_id)`,
			`CREATE TABLE starter_jobs (
				id TEXT PRIMARY KEY NOT NULL,
				site_id TEXT NOT NULL REFERENCES starter_sites(id),
				kind TEXT NOT NULL,
				status TEXT NOT NULL CHECK(status IN ('queued', 'succeeded', 'failed')),
				created_at DATETIME NOT NULL,
				actor_id TEXT NOT NULL,
				idempotency_key TEXT NOT NULL,
				digest BLOB NOT NULL,
				payload BLOB,
				notified INTEGER NOT NULL DEFAULT 0 CHECK(notified IN (0, 1)),
				message TEXT NOT NULL DEFAULT '',
				output TEXT NOT NULL DEFAULT '',
				UNIQUE(actor_id, idempotency_key)
			)`,
			`CREATE UNIQUE INDEX starter_jobs_exclusive ON starter_jobs(site_id) WHERE status = 'queued'`,
			`CREATE INDEX starter_jobs_site ON starter_jobs(site_id)`,
			`CREATE INDEX starter_jobs_notifications ON starter_jobs(notified) WHERE status = 'queued'`,
		} {
			if _, err := db.Exec(ctx, query); err != nil {
				return err
			}
		}
		return nil
	},
}
