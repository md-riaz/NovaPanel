package bootstrap

import (
	"net/http"
	"strings"

	"github.com/md-riaz/NovaPanel/next/internal/dashboard"
	"github.com/md-riaz/NovaPanel/next/internal/identity"
	"github.com/md-riaz/NovaPanel/next/internal/jobs"
	"github.com/md-riaz/NovaPanel/next/internal/shell"
	"github.com/md-riaz/NovaPanel/next/internal/sites"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/session"
	"go.laravel.com/view"
	"go.laravel.com/web"
)

func Options(store *jobs.Store, extra ...laravel.Package) laravel.Options {
	service := &sites.Service{Store: store}
	features := append([]laravel.Package{
		identity.Package{},
		jobs.Package{Store: store},
		sites.Package{Service: service},
		dashboard.Package{Service: service},
	}, extra...)
	navigation := shell.Share(features)

	return laravel.Options{
		Packages: append(features, shell.Assets{}),
		Views:    shell.Views(),
		Drivers:  []db.Driver{sqlite.Driver},
		Migrations: []db.Migration{
			{Name: "2026_12_04_000000_create_panel_sessions", Run: session.CreateTable},
		},
		Configure: func(cfg *config.Config, env *config.Env) {
			cfg.App.Debug = false
			cfg.App.Cloud = false
			cfg.Database = config.Database{Connection: config.Connection{
				URL: "sqlite:" + env.String("PANEL_DB_PATH", "storage/panel.sqlite"),
			}}
			cfg.Session.Driver = "database"
			cfg.Session.Connection = ""
			cfg.Session.Table = "sessions"
			cfg.Session.Encrypt = true
			cfg.Session.Cookie = "novapanel_session"
			cfg.Session.Path = "/"
			cfg.Session.Domain = ""
			cfg.Session.HTTPOnly = true
			cfg.Session.SameSite = http.SameSiteLaxMode
			if strings.HasPrefix(cfg.App.URL, "https://") {
				cfg.Session.Secure = config.SecureAlways
			}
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
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/", func(*web.Request) *web.Response {
					return web.Redirect("/sites")
				}).Name("home")
			},
		},
		Middleware: func(m *laravel.Middleware, _ *config.Config) {
			m.Remove(middleware.HandleCORS{}, middleware.ValidateCSRFToken{})
			m.Replace(middleware.TrimStrings{Except: []string{"content"}})
			m.Replace(middleware.ConvertEmptyStrings{Except: []string{"content"}})
			m.Global.Append(web.MiddlewareFunc(shell.BrowserSecurity))
			m.Web.Prepend(web.MiddlewareFunc(shell.NoStore))
			m.Web.Append(shell.StrictCSRF{}, web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
				return navigation(view.Share(r, "signedIn", identity.Actor(r).ID != ""), next)
			}))
		},
	}
}
