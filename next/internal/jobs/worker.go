package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/md-riaz/NovaPanel/next/internal/control"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
)

// Run reconciles committed operations on startup and periodically, independent of wake delivery.
func (s *Store) Run(ctx context.Context, executor control.Executor) error {
	if executor == nil {
		return control.ErrUnavailable
	}
	if !s.running.CompareAndSwap(false, true) {
		return errors.New("jobs: worker already running")
	}
	defer s.running.Store(false)
	path, err := db.SelectOne[string](ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`)
	if err != nil {
		return err
	}
	if path != "" {
		lock, err := db.Open(db.Config{URL: "sqlite:" + path + ".worker-lock"}, sqlite.Driver)
		if err != nil {
			return err
		}
		defer lock.Close()
		lockCtx := context.WithoutCancel(ctx)
		tx, err := lock.Begin(lockCtx)
		if err != nil {
			return errors.New("jobs: could not acquire the SQLite worker lock")
		}
		defer tx.Rollback(lockCtx)
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	repair := time.NewTicker(5 * time.Second)
	defer repair.Stop()
	if err := s.reconcile(ctx, executor, true); err != nil {
		return err
	}
	for ctx.Err() == nil {
		var all bool
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-repair.C:
			all = true
		case <-tick.C:
		}
		if err := s.reconcile(ctx, executor, all); err != nil && ctx.Err() == nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *Store) reconcile(ctx context.Context, executor control.Executor, all bool) error {
	query := `SELECT id FROM starter_jobs WHERE status = 'queued'`
	if !all {
		query += ` AND notified = 1`
	}
	ids, err := db.Select[string](ctx, query+` ORDER BY rowid`)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.deliver(ctx, executor, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) deliver(ctx context.Context, executor control.Executor, id string) error {
	var intent control.Intent
	err := db.Transaction(ctx, func(ctx context.Context) error {
		queued, err := db.SelectOne[struct {
			SiteID  string
			Kind    control.Kind
			Payload []byte
		}](ctx, `SELECT site_id, kind, payload FROM starter_jobs WHERE id = ? AND status = 'queued'`, id)
		if db.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if json.Unmarshal(queued.Payload, &intent) != nil || intent.SiteID != queued.SiteID || intent.Kind != queued.Kind || !validIntent(intent) {
			intent = control.Intent{}
			return finish(ctx, id, "failed", "Stored operation is invalid.", "")
		}
		site, err := s.site(ctx, intent.SiteID)
		if err == nil && site.LatestJobID != id {
			err = control.ErrConflict
		}
		if err == nil {
			err = checkPreconditions(ctx, site, intent, true)
		}
		if errors.Is(err, control.ErrConflict) || errors.Is(err, control.ErrNotFound) {
			intent = control.Intent{}
			return finish(ctx, id, "failed", "Site, backup or domain no longer matches the operation.", "")
		}
		return err
	})
	if err != nil || intent.Kind == "" {
		return err
	}
	result, applyErr := executor.Apply(ctx, id, intent)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(applyErr, control.ErrUnavailable) || errors.Is(applyErr, context.DeadlineExceeded) || errors.Is(applyErr, context.Canceled) {
		return nil
	}
	return db.Transaction(ctx, func(ctx context.Context) error {
		job, err := s.Job(ctx, id)
		if err != nil || job.Status != "queued" {
			return err
		}
		if applyErr != nil {
			message := "Host operation failed. Check the runtime service before retrying."
			switch {
			case errors.Is(applyErr, control.ErrConflict):
				message = "A host resource conflicts or an operation prerequisite is not met."
			case errors.Is(applyErr, control.ErrNotFound):
				message = "The runtime could not find the managed resource."
			case errors.Is(applyErr, control.ErrInvalid):
				message = "The runtime rejected the stored operation."
			}
			if intent.Kind == control.ChangeDomain {
				if _, err := db.Exec(ctx, `DELETE FROM starter_domain_claims WHERE site_id = ? AND domain = ? AND domain != (SELECT domain FROM starter_sites WHERE id = ?)`, intent.SiteID, intent.Domain, intent.SiteID); err != nil {
					return err
				}
			}
			return finish(ctx, id, "failed", message, "")
		}
		if err := applyResult(ctx, intent, result); err != nil {
			return err
		}
		var output string
		if intent.Kind == control.ReadLogs {
			output = logOutput(result.Output)
		}
		message := "Operation completed."
		if intent.Kind == control.CheckDNS {
			switch safeDNS(result.DNS) {
			case "ready":
				message = "DNS points to this server. You can request an HTTPS certificate."
			case "missing", "pending", "mismatch":
				message = "Point the domain's DNS records at this server, then check again."
			default:
				message = "DNS readiness is unavailable. Verify the resolver and expected public IP, then check again."
			}
		}
		if intent.Kind == control.CheckDNS && result.TLS == "unavailable" {
			message += " HTTPS did not verify. Check Nginx health and renew the configured certificate."
		}
		return finish(ctx, id, "succeeded", message, output)
	})
}

func finish(ctx context.Context, id, status, message, output string) error {
	_, err := db.Exec(ctx, `UPDATE starter_jobs SET status = ?, message = ?, output = ?, payload = NULL WHERE id = ?`, status, message, output, id)
	return err
}

func applyResult(ctx context.Context, intent control.Intent, result control.Outcome) error {
	var err error
	switch intent.Kind {
	case control.CreateSite:
		_, err = db.Exec(ctx, `UPDATE starter_sites SET status = 'active' WHERE id = ?`, intent.SiteID)
	case control.ChangeDomain:
		if _, err = db.Exec(ctx, `DELETE FROM starter_domain_claims WHERE site_id = ? AND domain = (SELECT domain FROM starter_sites WHERE id = ?) AND domain != ?`, intent.SiteID, intent.SiteID, intent.Domain); err == nil {
			_, err = db.Exec(ctx, `UPDATE starter_sites SET domain = ?, dns = 'unknown', tls = 'none' WHERE id = ? AND domain != ?`, intent.Domain, intent.SiteID, intent.Domain)
		}
	case control.RemoveSite:
		if _, err = db.Exec(ctx, `UPDATE starter_sites SET status = 'removed' WHERE id = ?`, intent.SiteID); err == nil {
			_, err = db.Exec(ctx, `DELETE FROM starter_domain_claims WHERE site_id = ?`, intent.SiteID)
		}
	case control.CheckDNS:
		_, err = db.Exec(ctx, `UPDATE starter_sites SET dns = ?, tls = CASE WHEN ? THEN 'active' ELSE tls END WHERE id = ?`, safeDNS(result.DNS), result.TLS == "active", intent.SiteID)
	case control.IssueTLS, control.RenewTLS:
		if result.TLS == "active" {
			_, err = db.Exec(ctx, `UPDATE starter_sites SET tls = 'active' WHERE id = ?`, intent.SiteID)
		}
	}
	return err
}

func safeDNS(value string) string {
	switch value {
	case "ready", "pending", "mismatch", "missing", "unavailable":
		return value
	default:
		return "unknown"
	}
}

const maxLogOutput = 16 << 10

func logOutput(output string) string {
	if len(output) > maxLogOutput {
		output = output[len(output)-maxLogOutput:]
		for len(output) > 0 && !utf8.RuneStart(output[0]) {
			output = output[1:]
		}
	}
	return strings.Map(func(char rune) rune {
		if char == utf8.RuneError || (unicode.IsControl(char) && char != '\n' && char != '\t') {
			return -1
		}
		return char
	}, output)
}
