// Package jobs persists starter panel site operations and reconciles pending work.
package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/md-riaz/NovaPanel/next/internal/control"
	laravel "go.laravel.com"
	"go.laravel.com/db"
)

type Package struct {
	Store *Store
}

func (p Package) Register(app *laravel.Registrar) error {
	if p.Store == nil {
		return errors.New("jobs: store is required")
	}
	app.Migrations(migration)
	return nil
}

type Store struct {
	failWake atomic.Bool
	running  atomic.Bool
}

var _ control.Store = (*Store)(nil)

// FailNextNotificationForTest skips one notification after a real commit.
func (s *Store) FailNextNotificationForTest() { s.failWake.Store(true) }

func (s *Store) notify(ctx context.Context, id string) error {
	if s.failWake.Swap(false) {
		return errors.New("jobs: injected post-commit notification failure")
	}
	_, err := db.Exec(ctx, `UPDATE starter_jobs SET notified = 1 WHERE id = ? AND status = 'queued'`, id)
	return err
}

const jobFields = `id, site_id, kind, status, message, output, created_at`
const siteFields = `id, domain, workload, status, dns, tls, latest_job_id`

func (s *Store) Admit(ctx context.Context, actor control.Actor, key string, intent control.Intent) (control.Job, error) {
	if strings.TrimSpace(actor.ID) == "" || len(actor.ID) > 255 {
		return control.Job{}, control.ErrUnauthorized
	}
	if !idempotencyKey.MatchString(key) {
		return control.Job{}, control.ErrInvalid
	}
	intent.Domain = strings.ToLower(intent.Domain)
	if !validIntent(intent) {
		return control.Job{}, control.ErrInvalid
	}
	canonical, err := json.Marshal(intent)
	if err != nil {
		return control.Job{}, err
	}
	digest := sha256.Sum256(canonical)
	var job control.Job
	err = db.Transaction(ctx, func(ctx context.Context) error {
		prior, err := db.SelectOne[struct {
			ID     string
			Digest []byte
		}](ctx, `SELECT id, digest FROM starter_jobs WHERE actor_id = ? AND idempotency_key = ?`, actor.ID, key)
		if err == nil {
			if !bytes.Equal(prior.Digest, digest[:]) {
				return control.ErrConflict
			}
			job, err = s.Job(ctx, prior.ID)
			job.Output = ""
			return err
		}
		if !db.IsNotFound(err) {
			return err
		}
		if intent.Kind == control.CreateSite && intent.SiteID == "" {
			intent.SiteID = control.NewID()
		}
		if err := s.checkAdmission(ctx, intent); err != nil {
			return err
		}
		job = control.Job{ID: control.NewID(), SiteID: intent.SiteID, Kind: intent.Kind, Status: "queued", CreatedAt: time.Now().UTC().Truncate(time.Microsecond)}
		if intent.Kind == control.CreateSite {
			if _, err := db.Exec(ctx, `INSERT INTO starter_sites(id, domain, workload, status) VALUES (?, ?, ?, 'provisioning')`, intent.SiteID, intent.Domain, intent.Workload); err != nil {
				return err
			}
		}
		if intent.Kind == control.CreateSite || intent.Kind == control.ChangeDomain {
			if _, err := db.Exec(ctx, `INSERT INTO starter_domain_claims(domain, site_id) VALUES (?, ?) ON CONFLICT(domain) DO NOTHING`, intent.Domain, intent.SiteID); err != nil {
				return err
			}
		}
		payload, err := json.Marshal(intent)
		if err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `INSERT INTO starter_jobs(id, site_id, kind, status, created_at, actor_id, idempotency_key, digest, payload) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, job.ID, job.SiteID, job.Kind, job.Status, job.CreatedAt, actor.ID, key, digest[:], payload); err != nil {
			return err
		}
		if _, err := db.Exec(ctx, `UPDATE starter_sites SET latest_job_id = ? WHERE id = ?`, job.ID, job.SiteID); err != nil {
			return err
		}
		return db.AfterCommit(ctx, func(ctx context.Context) error { return s.notify(ctx, job.ID) })
	})
	var committed *db.AfterCommitError
	if errors.As(err, &committed) {
		return job, nil
	}
	if err != nil {
		return control.Job{}, err
	}
	return job, nil
}

func (s *Store) checkAdmission(ctx context.Context, intent control.Intent) error {
	site, err := s.site(ctx, intent.SiteID)
	if intent.Kind == control.CreateSite {
		if err == nil {
			return control.ErrConflict
		}
		if !errors.Is(err, control.ErrNotFound) {
			return err
		}
		return checkClaim(ctx, intent, false)
	}
	if err != nil {
		return err
	}
	if site.LatestJobID != "" {
		latest, err := s.Job(ctx, site.LatestJobID)
		if err != nil {
			return err
		}
		if latest.Status == "queued" || (latest.Kind == control.RemoveSite && latest.Status == "failed" && intent.Kind != control.RemoveSite) {
			return control.ErrConflict
		}
	}
	return checkPreconditions(ctx, site, intent, false)
}

func checkPreconditions(ctx context.Context, site control.Site, intent control.Intent, executing bool) error {
	if site.Status == "removed" {
		return control.ErrNotFound
	}
	if intent.Kind == control.CreateSite {
		if site.Status != "provisioning" || site.Domain != intent.Domain || site.Workload != intent.Workload {
			return control.ErrConflict
		}
	} else if site.Status != "active" && intent.Kind != control.RemoveSite {
		return control.ErrConflict
	}
	if intent.Kind != control.CreateSite {
		if err := checkClaim(ctx, control.Intent{SiteID: site.ID, Domain: site.Domain}, true); err != nil {
			return err
		}
	}
	if intent.Kind == control.RestoreSite {
		_, err := db.SelectOne[string](ctx, `SELECT id FROM starter_jobs WHERE id = ? AND site_id = ? AND kind = ? AND status = 'succeeded'`, intent.BackupID, intent.SiteID, control.BackupSite)
		return notFound(err)
	}
	if intent.Kind == control.CreateSite || intent.Kind == control.ChangeDomain {
		return checkClaim(ctx, intent, executing)
	}
	return nil
}

func checkClaim(ctx context.Context, intent control.Intent, required bool) error {
	owner, err := db.SelectOne[string](ctx, `SELECT site_id FROM starter_domain_claims WHERE domain = ?`, intent.Domain)
	if db.IsNotFound(err) {
		if required {
			return control.ErrConflict
		}
		return nil
	}
	if err == nil && owner != intent.SiteID {
		return control.ErrConflict
	}
	return err
}

func (s *Store) Sites(ctx context.Context) ([]control.Site, error) {
	return db.Select[control.Site](ctx, `SELECT `+siteFields+` FROM starter_sites WHERE status != 'removed' ORDER BY domain, id`)
}

func (s *Store) site(ctx context.Context, id string) (control.Site, error) {
	site, err := db.SelectOne[control.Site](ctx, `SELECT `+siteFields+` FROM starter_sites WHERE id = ?`, id)
	return site, notFound(err)
}

func (s *Store) Site(ctx context.Context, id string) (control.Site, error) {
	site, err := s.site(ctx, id)
	if site.Status == "removed" {
		return control.Site{}, control.ErrNotFound
	}
	return site, err
}

func (s *Store) Jobs(ctx context.Context, siteID string) ([]control.Job, error) {
	const summary = `id, site_id, kind, status, message, '' AS output, created_at`
	if siteID != "" {
		return db.Select[control.Job](ctx, `SELECT `+summary+` FROM starter_jobs WHERE site_id = ? ORDER BY rowid DESC`, siteID)
	}
	return db.Select[control.Job](ctx, `SELECT `+summary+` FROM starter_jobs ORDER BY rowid DESC`)
}

func (s *Store) Job(ctx context.Context, id string) (control.Job, error) {
	job, err := db.SelectOne[control.Job](ctx, `SELECT `+jobFields+` FROM starter_jobs WHERE id = ?`, id)
	return job, notFound(err)
}

func notFound(err error) error {
	if db.IsNotFound(err) {
		return control.ErrNotFound
	}
	return err
}
