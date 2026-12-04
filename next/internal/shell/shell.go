package shell

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"

	"github.com/md-riaz/NovaPanel/next/assets"
	laravel "go.laravel.com"
	"go.laravel.com/view"
	"go.laravel.com/web"
)

//go:embed views
var templates embed.FS

func Views() fs.FS {
	files, _ := fs.Sub(templates, "views")
	return files
}

type Assets struct{}

func (Assets) Register(app *laravel.Registrar) error {
	app.Assets("panel", assets.Files)
	return nil
}

type Link struct {
	Label, Href string
	Active      bool
}

func Share(preview bool, features []laravel.Package) func(*web.Request, web.Next) *web.Response {
	links := make([]Link, 0, len(features))
	for _, feature := range features {
		if contributor, ok := feature.(interface{ Navigation() Link }); ok {
			links = append(links, contributor.Navigation())
		}
	}

	return func(r *web.Request, next web.Next) *web.Response {
		path := r.URL.Path
		navigation := make([]Link, len(links))
		for i, link := range links {
			link.Active = path == link.Href || strings.HasPrefix(path, link.Href+"/")
			navigation[i] = link
		}
		r = view.Share(r, "navigation", navigation)
		return next(view.Share(r, "preview", preview))
	}
}

// RequireIdentity closes the browser surface until an identity provider is installed.
type RequireIdentity struct{}

func (RequireIdentity) Handle(*web.Request, web.Next) *web.Response {
	return web.Abortf(http.StatusUnauthorized, "Sign-in is unavailable in this release.")
}
