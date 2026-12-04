package bootstrap

import (
	"net/http"
	"net/url"
	"testing"
	"testing/fstest"

	"github.com/md-riaz/NovaPanel/next/internal/shell"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func TestSignedOutBoundaries(t *testing.T) {
	client := laraveltest.New(t, Options(false))
	client.Get("/up").AssertOK()
	client.Post("/storage/example", nil).AssertNotFound()
	client.Post("/storage/private/local/example", nil).AssertNotFound()
	client.Get("/").AssertRedirect("/sites")
	for _, path := range []string{"/sites", "/sites/create", "/sites/atlas", "/jobs", "/jobs/job-atlas"} {
		client.Get(path).AssertUnauthorized().AssertHeader("Cache-Control", "no-store").
			AssertSee("Sign-in is unavailable in this release.").AssertDontSee("atlas.example").AssertDontSee("studio.example")
	}
	client.Get("/v1/sites").AssertNotFound().
		AssertHeaderContains("Content-Type", "application/json").
		AssertHeaderMissing("Set-Cookie")
	client.Get("/api/v1/sites").AssertNotFound().
		AssertHeaderContains("Content-Type", "text/html")
}

func TestBrowserWritesRequireSessionToken(t *testing.T) {
	for _, token := range []string{"", "wrong-token"} {
		client := laraveltest.New(t, Options(false))
		form := url.Values{"_token": {token}}
		client.Post("/sites/create", form).AssertStatus(419)
		client.WithHeader("Sec-Fetch-Site", "same-origin").
			Post("/sites/create", form).AssertStatus(419)
	}

	client := laraveltest.New(t, Options(false, inventory{}))
	// The test page returns the native request session token for a positive
	// control. A valid token still cannot bypass the identity boundary.
	token := client.Get("/inventory/token").AssertOK().Body
	client.Post("/sites/create", url.Values{"_token": {string(token)}}).AssertUnauthorized()
}

type inventory struct{}

func (inventory) Navigation() shell.Link {
	return shell.Link{Label: "Inventory", Href: "/inventory"}
}

func (inventory) Register(app *laravel.Registrar) error {
	app.Views("inventory", fstest.MapFS{"index.html": {
		Data: []byte(`{{template "layout" .}}{{define "title"}}Inventory{{end}}{{define "content"}}<h1>Inventory module</h1>{{end}}`),
	}})
	app.Web(func(route *routing.Router, _ *config.Config) {
		route.Get("/inventory", func(*web.Request) *web.Response {
			return web.View("inventory::index", nil)
		}).Name("inventory.index")
		route.Get("/inventory/token", func(r *web.Request) *web.Response {
			return web.Text(r.Session().Token())
		})
	})
	app.API(func(route *routing.Router, _ *config.Config) {
		route.Get("/inventory", func(*web.Request) *web.Response {
			return web.JSON(map[string]string{"source": "inventory"})
		}).Name("inventory.api")
	})
	return nil
}

func TestFeatureAddsRoutesAndNavigation(t *testing.T) {
	client := laraveltest.New(t, Options(false, inventory{}))
	client.Get("/inventory").AssertOK().
		AssertSee("Inventory module").
		AssertSeeHTML(`href="/inventory"`).
		AssertSeeHTML(`href="/sites"`).
		AssertSeeHTML(`href="/jobs"`).
		AssertSeeHTML(`aria-current="page"`).
		AssertHeaderContains("Content-Security-Policy", "script-src 'self'")

	client.WithHeader("Origin", "https://other.example").
		Get("/v1/inventory").AssertOK().
		AssertHeaderContains("Content-Type", "application/json").
		AssertHeaderMissing("Access-Control-Allow-Origin").
		AssertHeaderMissing("Set-Cookie").
		AssertSee("inventory")
	client.Get("/api/v1/inventory").AssertStatus(http.StatusNotFound)
}
