package sites

import (
	"context"
	"encoding/base64"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/md-riaz/NovaPanel/next/internal/control"
	"github.com/md-riaz/NovaPanel/next/internal/identity"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

const encodedContentLimit = (maxContent + 2) / 3 * 4

type Package struct {
	Service *Service
}

func (p Package) Register(app *laravel.Registrar) error {
	s := p.Service
	app.API(func(route *routing.Router, _ *config.Config) {
		read := route.Middleware(identity.Bearer{Scope: "sites:read"})
		read.Get("/sites", func(r *web.Request) *web.Response {
			return resource(s.List(r, identity.Actor(r)))
		}).Name("api.sites.index")
		read.Get("/sites/{site}", func(r *web.Request) *web.Response {
			return resource(s.Get(r, identity.Actor(r), r.PathValue("site")))
		}).Name("api.sites.show")

		jobs := route.Middleware(identity.Bearer{Scope: "jobs:read"})
		jobs.Get("/jobs", func(r *web.Request) *web.Response {
			query, err := url.ParseQuery(r.URL.RawQuery)
			filter := query["site_id"]
			if err != nil || (filter != nil && (len(filter) != 1 || !validID(filter[0]))) {
				return web.Abortf(http.StatusBadRequest, "Supply one valid site_id filter.")
			}
			return resource(s.Jobs(r, identity.Actor(r), query.Get("site_id")))
		}).Name("api.jobs.index")
		jobs.Get("/jobs/{job}", func(r *web.Request) *web.Response {
			return resource(s.Job(r, identity.Actor(r), r.PathValue("job")))
		}).Name("api.jobs.show")

		write := route.Middleware(identity.Bearer{Scope: "sites:write"}).Limits(web.Limits{Body: 4 << 10})
		write.Post("/sites", admission(func(r *web.Request, actor control.Actor, key string) (control.Job, error) {
			input, err := jsonInput[createInput](r)
			if err != nil {
				return control.Job{}, err
			}
			return s.Create(r, actor, key, input.Domain, input.Workload)
		})).Name("api.sites.create")
		write.Patch("/sites/{site}/domain", admission(func(r *web.Request, actor control.Actor, key string) (control.Job, error) {
			input, err := jsonInput[domainInput](r)
			if err != nil {
				return control.Job{}, err
			}
			return s.ChangeDomain(r, actor, key, r.PathValue("site"), input.Domain)
		})).Name("api.sites.domain")
		write.Put("/sites/{site}/files", admission(func(r *web.Request, actor control.Actor, key string) (control.Job, error) {
			if err := requireJSON(r); err != nil {
				return control.Job{}, err
			}
			input, err := r.JSON[publishInput]()
			if err != nil {
				return control.Job{}, err
			}
			if input.Content == nil || len(*input.Content) > encodedContentLimit || strings.ContainsAny(*input.Content, "\r\n") {
				return control.Job{}, invalid("content must be a base64 string")
			}
			content, err := base64.StdEncoding.Strict().DecodeString(*input.Content)
			if err != nil {
				return control.Job{}, invalid("content must be a base64 string")
			}
			return s.Publish(r, actor, key, r.PathValue("site"), input.Path, content)
		})).Limits(web.Limits{Body: encodedContentLimit + 4096}).Name("api.sites.publish")
		write.Delete("/sites/{site}", siteAdmission(s.Remove)).Name("api.sites.remove")
		write.Post("/sites/{site}/dns/check", siteAdmission(s.CheckDNS)).Name("api.sites.dns.check")
		write.Post("/sites/{site}/tls/issue", siteAdmission(s.IssueTLS)).Name("api.sites.tls.issue")
		write.Post("/sites/{site}/tls/renew", siteAdmission(s.RenewTLS)).Name("api.sites.tls.renew")
		write.Post("/sites/{site}/backups", siteAdmission(s.Backup)).Name("api.sites.backup")
		write.Post("/sites/{site}/restore", admission(func(r *web.Request, actor control.Actor, key string) (control.Job, error) {
			input, err := jsonInput[restoreInput](r)
			if err != nil {
				return control.Job{}, err
			}
			return s.Restore(r, actor, key, r.PathValue("site"), input.BackupID)
		})).Name("api.sites.restore")
		write.Post("/sites/{site}/logs", siteAdmission(s.ReadLogs)).Name("api.sites.logs")
	})
	return nil
}

type createInput struct {
	Domain   string `json:"domain"`
	Workload string `json:"workload"`
}

func (f *createInput) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Domain, rule.Required, rule.Max(maxDomain), rule.Regex(domainPattern)),
		rule.Field(&f.Workload, rule.Required, rule.In("static", "php")),
	)
}

type domainInput struct {
	Domain string `json:"domain"`
}

func (f *domainInput) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.Domain, rule.Required, rule.Max(maxDomain), rule.Regex(domainPattern)))
}

type publishInput struct {
	Path    string  `json:"path"`
	Content *string `json:"content"`
}

type restoreInput struct {
	BackupID string `json:"backup_id"`
}

func (f *restoreInput) Rules() validation.Rules {
	return validation.For(f, rule.Field(&f.BackupID, rule.Required, rule.Regex(idPattern)))
}

func jsonInput[T any](r *web.Request) (T, error) {
	if err := requireJSON(r); err != nil {
		var empty T
		return empty, err
	}
	return r.Validate[T]()
}

func requireJSON(r *web.Request) error {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return web.Errorf(http.StatusUnsupportedMediaType, "Content-Type must be application/json.")
	}
	return nil
}

func siteAdmission(operation func(context.Context, control.Actor, string, string) (control.Job, error)) web.Handler {
	return admission(func(r *web.Request, actor control.Actor, key string) (control.Job, error) {
		return operation(r, actor, key, r.PathValue("site"))
	})
}

func admission(operation func(*web.Request, control.Actor, string) (control.Job, error)) web.Handler {
	return func(r *web.Request) *web.Response {
		keys := r.Header.Values("Idempotency-Key")
		if len(keys) != 1 || !validKey(keys[0]) {
			return web.Abortf(http.StatusUnprocessableEntity, "Supply one valid Idempotency-Key header.")
		}
		job, err := operation(r, identity.Actor(r), keys[0])
		if err != nil {
			return apiError(err)
		}
		return web.JSON(job).WithStatus(http.StatusAccepted).
			WithHeader("Location", "/v1/jobs/"+job.ID).
			WithHeader("Cache-Control", "no-store")
	}
}

func resource(value any, err error) *web.Response {
	if err != nil {
		return apiError(err)
	}
	return web.JSON(value).WithHeader("Cache-Control", "no-store")
}

func apiError(err error) *web.Response {
	switch {
	case errors.Is(err, control.ErrInvalid):
		return web.Abort(http.StatusUnprocessableEntity)
	case errors.Is(err, control.ErrUnauthorized):
		return web.Abort(http.StatusUnauthorized).WithHeader("WWW-Authenticate", `Bearer realm="NovaPanel"`)
	case errors.Is(err, control.ErrNotFound):
		return web.Abort(http.StatusNotFound)
	case errors.Is(err, control.ErrConflict):
		return web.Abort(http.StatusConflict)
	case errors.Is(err, control.ErrUnavailable):
		return web.Abort(http.StatusServiceUnavailable)
	}
	return web.Fail(err)
}
