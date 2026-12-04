package bootstrap

import (
	"github.com/md-riaz/NovaPanel/next/internal/jobs"
	"github.com/md-riaz/NovaPanel/next/internal/shell"
	"github.com/md-riaz/NovaPanel/next/internal/sites"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func Options(preview bool, extra ...laravel.Package) laravel.Options {
	preview = preview && PreviewAvailable
	features := append([]laravel.Package{
		sites.Package{Preview: preview},
		jobs.Package{Preview: preview},
	}, extra...)

	return laravel.Options{
		Packages: append(features, shell.Assets{}),
		Views:    shell.Views(),
		Configure: func(cfg *config.Config, _ *config.Env) {
			cfg.App.Debug = false
			cfg.Filesystems = config.Filesystems{
				Default: "local",
				Disks: map[string]config.Disk{
					"local": config.LocalDisk{Root: "storage/app/private"},
				},
			}
		},
		Routes: laravel.Routes{
			Health:    "/up",
			APIPrefix: "/v1",
			// Reserve Laravel's JSON fallback under /v1 until a real API is served.
			API: func(*routing.Router, *config.Config) {},
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/", func(*web.Request) *web.Response {
					return web.Redirect("/sites")
				}).Name("home")
			},
		},
		Middleware: func(m *laravel.Middleware, _ *config.Config) {
			m.Remove(middleware.HandleCORS{}, middleware.ValidateCSRFToken{})
			m.Global.Append(web.MiddlewareFunc(shell.BrowserSecurity))
			m.Web.Prepend(web.MiddlewareFunc(shell.NoStore))
			m.Web.Append(shell.StrictCSRF{}, web.MiddlewareFunc(shell.Share(preview, features)))
		},
	}
}
