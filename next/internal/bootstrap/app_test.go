package bootstrap

import (
	"net/url"
	"regexp"
	"testing"
	"testing/fstest"

	"github.com/md-riaz/NovaPanel/next/internal/jobs"
	"github.com/md-riaz/NovaPanel/next/internal/shell"
	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/hash"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

func testClient(t *testing.T, extra ...laravel.Package) *laraveltest.Client {
	t.Helper()
	client := laraveltest.New(t, Options(new(jobs.Store), extra...), laraveltest.Env(map[string]string{
		"PANEL_DB_PATH": ":memory:",
	}))
	client.Command("migrate --force").AssertSuccessful()
	return client
}

func TestStarterHTTPBoundaries(t *testing.T) {
	client := testClient(t)
	client.Get("/up").AssertOK()
	client.Get("/").AssertRedirect("/sites")
	client.Get("/sites").AssertRedirect("/login")
	for _, path := range []string{"/v1/sites", "/v1/jobs"} {
		client.Get(path).AssertUnauthorized().
			AssertHeaderContains("Content-Type", "application/json").
			AssertHeaderMissing("Set-Cookie")
	}
	client.Get("/api/v1/sites").AssertNotFound()
	client.Get("/preview").AssertNotFound()
	client.Post("/bootstrap", nil).AssertNotFound()
	client.Post("/storage/example", nil).AssertNotFound()

	for _, path := range []string{"/login", "/logout"} {
		for _, token := range []string{"", "invalid"} {
			client.WithHeader("Sec-Fetch-Site", "same-origin").
				Post(path, url.Values{"_token": {token}}).AssertStatus(419).
				AssertHeader("Cache-Control", "no-store")
		}
	}
}

type inventory struct{}

func (inventory) Navigation() shell.Link {
	return shell.Link{Label: "Inventory", Href: "/inventory"}
}

func (inventory) Register(app *laravel.Registrar) error {
	app.Views("inventory", fstest.MapFS{"index.html": {
		Data: []byte(`{{range shared "navigation"}}{{if .Active}}<h1>{{.Label}}</h1>{{end}}{{end}}`),
	}})
	app.Web(func(route *routing.Router, _ *config.Config) {
		route.Get("/inventory", func(*web.Request) *web.Response {
			return web.View("inventory::index", nil)
		}).Name("inventory.index")
	})
	app.API(func(route *routing.Router, _ *config.Config) {
		route.Get("/inventory", func(*web.Request) *web.Response {
			return web.JSON(map[string]string{"source": "inventory"})
		}).Name("inventory.api")
	})
	return nil
}

func TestFeatureRegistration(t *testing.T) {
	client := testClient(t, inventory{})
	client.Get("/inventory").AssertOK().AssertSeeHTML("<h1>Inventory</h1>").
		AssertHeaderContains("Content-Security-Policy", "script-src 'self'")
	client.WithHeader("Origin", "https://other.example").
		Get("/v1/inventory").AssertOK().
		AssertHeaderContains("Content-Type", "application/json").
		AssertHeaderMissing("Access-Control-Allow-Origin").
		AssertHeaderMissing("Set-Cookie")
}

func TestOwnerReviewsAndQueuesSiteInBrowser(t *testing.T) {
	client := testClient(t)
	ctx := client.Context()
	password := "test-only-owner-password"
	digest, err := hash.Make(ctx, password)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "INSERT INTO identity_owners (id, email, password) VALUES (?, ?, ?)", "owner", "owner@example.test", digest); err != nil {
		t.Fatal(err)
	}
	tokenPattern := regexp.MustCompile(`name="_token" value="([^"]+)"`)
	tokenFrom := func(body string) string {
		t.Helper()
		parts := tokenPattern.FindStringSubmatch(body)
		if len(parts) != 2 {
			t.Fatal("browser form is missing its CSRF token")
		}
		return parts[1]
	}
	token := tokenFrom(client.Get("/login").AssertOK().Body)
	client.Post("/login", url.Values{
		"_token": {token}, "email": {"owner@example.test"}, "password": {password},
	}).AssertRedirect("/")
	token = tokenFrom(client.Get("/sites/create").AssertOK().Body)
	form := url.Values{
		"_token": {token}, "domain": {"bad/domain.test"}, "workload": {"static"}, "key": {"test-site-create"},
	}
	client.Post("/sites/review", form).AssertUnprocessable().AssertSee("domain must be a DNS hostname")
	form.Set("domain", "browser.example.test")
	client.Post("/sites/review", form).AssertOK().AssertSee("Review site")
	client.Post("/sites", form).AssertOK().AssertSee("queued").AssertSee("create_site")
	client.Post("/sites", form).AssertOK().AssertSee("queued")
	client.Get("/sites").AssertOK().AssertSee("browser.example.test")
	client.Post("/logout", url.Values{"_token": {token}}).AssertRedirect("/login")
	client.Get("/sites").AssertRedirect("/login")
}
