package jobs

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/md-riaz/NovaPanel/next/internal/shell"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

//go:embed views/*.html
var views embed.FS

type Package struct {
	Preview bool
}

type job struct {
	ID        string
	SiteID    string
	Domain    string
	Operation string
	Status    string
	Summary   string
	NextStep  string
}

func (Package) Navigation() shell.Link {
	return shell.Link{Label: "Jobs", Href: "/jobs"}
}

func (p Package) Register(app *laravel.Registrar) error {
	files, err := fs.Sub(views, "views")
	if err != nil {
		return err
	}
	app.Views("jobs", files)
	var records []job
	if p.Preview {
		records = previewJobs()
	}
	app.Web(func(route *routing.Router, _ *config.Config) {
		index := route.Get("/jobs", func(_ *web.Request) *web.Response {
			return web.View("jobs::index", records)
		}).Name("jobs.index")
		show := route.Get("/jobs/{job}", func(r *web.Request) *web.Response {
			id := r.PathValue("job")
			for _, record := range records {
				if record.ID == id {
					return web.View("jobs::show", record)
				}
			}
			return web.Abort(http.StatusNotFound)
		}).Name("jobs.show")
		if !p.Preview {
			index.Middleware(shell.RequireIdentity{})
			show.Middleware(shell.RequireIdentity{})
		}
	})
	return nil
}
