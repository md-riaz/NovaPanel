package dashboard

import (
	"embed"
	"errors"
	"io/fs"
	"net/http"

	"github.com/md-riaz/NovaPanel/next/internal/control"
	"github.com/md-riaz/NovaPanel/next/internal/identity"
	"github.com/md-riaz/NovaPanel/next/internal/shell"
	"github.com/md-riaz/NovaPanel/next/internal/sites"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

//go:embed views/*.html
var templates embed.FS

type Package struct{ Service *sites.Service }

func (Package) Navigation() shell.Link {
	return shell.Link{Label: "Sites", Href: "/sites"}
}

func (p Package) Register(app *laravel.Registrar) error {
	if p.Service == nil {
		return errors.New("dashboard requires the sites service")
	}
	files, err := fs.Sub(templates, "views")
	if err != nil {
		return err
	}
	app.Views("dashboard", files)
	app.Web(func(route *routing.Router, _ *config.Config) {
		route.Middleware(identity.RequireOwner{}).Group(func(owner *routing.Router) {
			owner.Get("/sites", p.list).Name("dashboard.sites")
			owner.Get("/sites/create", p.create).Name("dashboard.create")
			owner.Post("/sites/review", p.review).Name("dashboard.review")
			owner.Post("/sites", p.submit).Name("dashboard.store")
			owner.Get("/sites/{site}", p.detail).Name("dashboard.site")
			for _, action := range []string{"domain", "publish", "dns", "issue", "renew", "logs", "backup", "restore", "remove"} {
				owner.Post("/sites/{site}/"+action, func(r *web.Request) *web.Response {
					return p.mutate(r, action)
				}).Name("dashboard." + action)
			}
			owner.Get("/jobs", p.jobs).Name("dashboard.jobs")
			owner.Get("/jobs/{job}", p.job).Name("dashboard.job")
		})
	})
	return nil
}

func (p Package) list(r *web.Request) *web.Response {
	records, err := p.Service.List(r, identity.Actor(r))
	if err != nil {
		return respond(err)
	}
	return web.View("dashboard::sites", records)
}

type createForm struct {
	Key      string `json:"key"`
	Domain   string `json:"domain"`
	Workload string `json:"workload"`
	Error    string `json:"-"`
	Reviewed bool   `json:"-"`
}

func (p Package) create(*web.Request) *web.Response {
	return web.View("dashboard::create", createForm{Key: control.NewID(), Workload: "static"})
}

func (p Package) review(r *web.Request) *web.Response {
	var form createForm
	if err := r.BindInto(&form); err != nil {
		return web.Fail(err)
	}
	if err := sites.ValidateCreate(form.Domain, form.Workload); err != nil {
		form.Error = err.Error()
		return web.View("dashboard::create", form).WithStatus(http.StatusUnprocessableEntity)
	}
	form.Reviewed = true
	return web.View("dashboard::create", form)
}

func (p Package) submit(r *web.Request) *web.Response {
	var form createForm
	if err := r.BindInto(&form); err != nil {
		return web.Fail(err)
	}
	job, err := p.Service.Create(r, identity.Actor(r), form.Key, form.Domain, form.Workload)
	return admitted(job, err)
}

type detailPage struct {
	Site control.Site
	Jobs []control.Job
	Key  string
}

func (p Package) detail(r *web.Request) *web.Response {
	actor := identity.Actor(r)
	record, err := p.Service.Get(r, actor, r.PathValue("site"))
	if err != nil {
		return respond(err)
	}
	jobs, err := p.Service.Jobs(r, actor, record.ID)
	if err != nil {
		return respond(err)
	}
	return web.View("dashboard::site", detailPage{Site: record, Jobs: jobs, Key: control.NewID()})
}

type actionForm struct {
	Key     string `json:"key"`
	Domain  string `json:"domain"`
	Path    string `json:"path"`
	Content string `json:"content"`
	Backup  string `json:"backup"`
	Confirm string `json:"confirm"`
}

func (p Package) mutate(r *web.Request, action string) *web.Response {
	var form actionForm
	if err := r.BindInto(&form); err != nil {
		return web.Fail(err)
	}
	actor := identity.Actor(r)
	id := r.PathValue("site")
	form.Key += ":" + action
	var job control.Job
	var err error
	switch action {
	case "domain":
		job, err = p.Service.ChangeDomain(r, actor, form.Key, id, form.Domain)
	case "publish":
		job, err = p.Service.Publish(r, actor, form.Key, id, form.Path, []byte(form.Content))
	case "dns":
		job, err = p.Service.CheckDNS(r, actor, form.Key, id)
	case "issue":
		job, err = p.Service.IssueTLS(r, actor, form.Key, id)
	case "renew":
		job, err = p.Service.RenewTLS(r, actor, form.Key, id)
	case "logs":
		job, err = p.Service.ReadLogs(r, actor, form.Key, id)
	case "backup":
		job, err = p.Service.Backup(r, actor, form.Key, id)
	case "restore":
		job, err = p.Service.Restore(r, actor, form.Key, id, form.Backup)
	case "remove":
		if form.Confirm != "remove" {
			return web.Abort(http.StatusUnprocessableEntity)
		}
		job, err = p.Service.Remove(r, actor, form.Key, id)
	default:
		return web.Abort(http.StatusNotFound)
	}
	return admitted(job, err)
}

func (p Package) jobs(r *web.Request) *web.Response {
	records, err := p.Service.Jobs(r, identity.Actor(r), "")
	if err != nil {
		return respond(err)
	}
	return web.View("dashboard::jobs", records)
}

func (p Package) job(r *web.Request) *web.Response {
	record, err := p.Service.Job(r, identity.Actor(r), r.PathValue("job"))
	if err != nil {
		return respond(err)
	}
	res := web.View("dashboard::job", record).WithHeader("Vary", "HX-Request")
	if r.Header.Get("HX-Request") == "true" {
		return res.Fragment("job-status")
	}
	return res
}

func admitted(job control.Job, err error) *web.Response {
	if err != nil {
		return respond(err)
	}
	return web.Redirect("/jobs/" + job.ID).WithStatus(http.StatusSeeOther)
}

func respond(err error) *web.Response {
	switch {
	case errors.Is(err, control.ErrUnauthorized):
		return web.Abort(http.StatusUnauthorized)
	case errors.Is(err, control.ErrNotFound):
		return web.Abort(http.StatusNotFound)
	case errors.Is(err, control.ErrConflict):
		return web.Abort(http.StatusConflict)
	case errors.Is(err, control.ErrInvalid):
		return web.View("dashboard::invalid", err.Error()).WithStatus(http.StatusUnprocessableEntity)
	default:
		return web.Fail(err)
	}
}
