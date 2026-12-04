package sites

import (
	"embed"
	"errors"
	"io/fs"
	"net/http"
	"strings"

	"github.com/md-riaz/NovaPanel/next/internal/shell"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
)

//go:embed views/*.html
var views embed.FS

type Package struct {
	Preview bool
}

func (Package) Navigation() shell.Link {
	return shell.Link{Label: "Sites", Href: "/sites"}
}

func (p Package) Register(app *laravel.Registrar) error {
	files, err := fs.Sub(views, "views")
	if err != nil {
		return err
	}
	app.Views("sites", files)
	var inventory []site
	if p.Preview {
		inventory = previewSites()
	}
	app.Web(func(route *routing.Router, _ *config.Config) {
		index := route.Get("/sites", func(_ *web.Request) *web.Response {
			return web.View("sites::index", inventory)
		}).Name("sites.index")
		create := route.Get("/sites/create", func(_ *web.Request) *web.Response {
			return web.View("sites::create", createPage{Form: createForm{Workload: "static", TLS: "automatic"}})
		}).Name("sites.create")
		review := route.Post("/sites/create", reviewSite).Name("sites.review")
		show := route.Get("/sites/{site}", func(r *web.Request) *web.Response {
			for _, record := range inventory {
				if record.ID == r.PathValue("site") {
					return web.View("sites::show", record)
				}
			}
			return web.Abort(http.StatusNotFound)
		}).Name("sites.show")
		if !p.Preview {
			for _, protected := range []*routing.Route{index, create, review, show} {
				protected.Middleware(shell.RequireIdentity{})
			}
		}
	})
	return nil
}

type site struct {
	ID, Domain, Workload, Status, DNS, TLS, LatestJob, LatestJobStatus, NextStep string
}

type createForm struct {
	Workload string `json:"workload"`
	Domain   string `json:"domain"`
	TLS      string `json:"tls"`
}

func (f *createForm) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Workload, rule.Required, rule.In("static", "php").Message("Choose Static / HTML or PHP.")),
		rule.Field(&f.Domain, rule.Required, rule.Max(253),
			rule.Regex(`(?i)^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z](?:[a-z0-9-]{0,61}[a-z0-9])?$`).
				Message("Enter a domain such as example.com without a scheme, port or path.")),
		rule.Field(&f.TLS, rule.In("automatic", "later").Message("Choose automatic HTTPS or set it up later.")),
	)
}

type createPage struct {
	Form     createForm
	Reviewed bool
}

func reviewSite(r *web.Request) *web.Response {
	form, err := r.Validate[createForm]()
	if form.TLS == "" {
		form.TLS = "automatic"
	}
	if err == nil {
		form.Domain = strings.ToLower(form.Domain)
	}
	response := web.View("sites::create", createPage{Form: form, Reviewed: err == nil}).
		WithHeader("Vary", "HX-Request")
	hx := r.Header.Get("HX-Request") == "true"
	if hx {
		response.Fragment("site-create-content")
	}
	if err != nil {
		invalid, ok := errors.AsType[*web.InputError](err)
		if !ok {
			return web.Fail(err)
		}
		response.WithErrors(invalid)
		// HTMX swaps successful responses by default, including this form with inline errors.
		if !hx {
			response.WithStatus(http.StatusUnprocessableEntity)
		}
	}
	return response
}
