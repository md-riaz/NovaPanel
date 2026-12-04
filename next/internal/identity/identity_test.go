package identity

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/session"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

const testPassword = "  hidden-sparrows  "

func identityApp(t *testing.T) (*laravel.App, *webtest.Client) {
	t.Helper()
	cfg := laraveltest.Config()
	cfg.Database.URL = "sqlite::memory:"
	cfg.Session.Driver = "database"
	signedIn := func(r *web.Request) *web.Response { return web.Text(Actor(r).ID) }
	app, err := laravel.New(laravel.Options{
		Config:     cfg,
		Packages:   []laravel.Package{Package{}},
		Drivers:    []db.Driver{sqlite.Driver},
		Migrations: []db.Migration{{Name: "2026_12_04_000000_create_sessions", Run: session.CreateTable}},
		Views:      fstest.MapFS{"layout.html": {Data: []byte(`{{define "layout"}}{{template "content" .}}{{end}}`)}},
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/private", signedIn).Middleware(RequireOwner{})
				route.Post("/private", signedIn).Middleware(RequireOwner{})
			},
			API: func(route *routing.Router, _ *config.Config) {
				route.Get("/sites", signedIn).Middleware(Bearer{Scope: "sites:read"})
				route.Post("/sites", signedIn).Middleware(Bearer{Scope: "sites:write"})
				route.Get("/jobs", signedIn).Middleware(Bearer{Scope: "jobs:read"})
			},
			APIPrefix: "/v1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	if output, err := command(t.Context(), app, "", "migrate", "--force"); err != nil {
		t.Fatalf("migrate: %v (%s)", err, output)
	}
	return app, webtest.New(t, app)
}

func command(ctx context.Context, app *laravel.App, input string, args ...string) (string, error) {
	var output bytes.Buffer
	err := app.Call(ctx, console.New(strings.NewReader(input), &output, io.Discard), args...)
	return output.String(), err
}

func bootstrap(t *testing.T, app *laravel.App) {
	t.Helper()
	if output, err := command(t.Context(), app, testPassword+"\r\n", "owner:bootstrap", "OWNER@example.test"); err != nil || strings.Contains(output, testPassword) {
		t.Fatalf("owner bootstrap failed or exposed the password: %v", err)
	}
}

func credentials(email, password string) url.Values {
	return url.Values{"email": {email}, "password": {password}}
}

func TestOwnerBootstrapAndBrowserSessions(t *testing.T) {
	app, browser := identityApp(t)
	if _, err := command(t.Context(), app, strings.Repeat(" ", 12)+"\n", "owner:bootstrap", "owner@example.test"); err == nil {
		t.Fatal("created an owner with a blank password")
	}
	bootstrap(t, app)
	if _, err := command(t.Context(), app, "another-password\n", "owner:bootstrap", "second@example.test"); err == nil || !strings.Contains(err.Error(), "already configured") {
		t.Fatalf("second bootstrap: %v", err)
	}
	ctx := app.Context(t.Context())
	if count, err := db.Table("identity_owners").Count(ctx); err != nil || count != 1 {
		t.Fatalf("owners: %d, %v", count, err)
	}
	browser.Get("/private").AssertRedirect("/login")
	browser.Post("/private", nil).AssertUnauthorized()
	browser.Get("/login").AssertOK().AssertSeeHTML(`name="_token"`)
	browser.Post("/login", credentials("second@example.test", "another-password")).AssertUnauthorized()
	browser.Post("/login", credentials("owner@example.test", strings.TrimSpace(testPassword))).AssertUnauthorized()

	sessionID := func() string {
		id, err := db.SelectOne[string](ctx, "SELECT id FROM sessions")
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	guestID := sessionID()
	login := browser.Post("/login", credentials("owner@example.test", testPassword)).AssertRedirect("/")
	ownerSessionID := sessionID()
	if guestID == ownerSessionID {
		t.Fatal("session ID did not rotate on login")
	}
	browser.Get("/private").AssertOK().AssertSee(ownerID)
	browser.Post("/logout", nil).AssertRedirect("/login")
	if sessionID() == ownerSessionID {
		t.Fatal("session ID did not rotate on logout")
	}
	ownerCookie := login.Cookie(app.Config().Session.Cookie)
	if ownerCookie == nil {
		t.Fatal("login did not set a session cookie")
	}
	browser.NewBrowser().WithCookie(ownerCookie.Name, ownerCookie.Value).Get("/private").AssertRedirect("/login")
	browser.Get("/private").AssertRedirect("/login")
}

func TestLoginRateLimit(t *testing.T) {
	_, browser := identityApp(t)
	for range 5 {
		browser.Post("/login", credentials("owner@example.test", "incorrect-password")).AssertUnauthorized()
	}
	browser.WithHeader("X-Forwarded-For", "203.0.113.3").
		Post("/login", credentials("another@example.test", "incorrect-password")).
		AssertStatus(http.StatusTooManyRequests).AssertHeaderPresent("Retry-After")
}

func TestBearerRequiresMatchingScopeAndRejectsRevokedToken(t *testing.T) {
	app, browser := identityApp(t)
	if _, err := command(t.Context(), app, "", "token:create", "test", "sites:read"); err == nil {
		t.Fatal("issued a token without an owner")
	}
	bootstrap(t, app)
	for _, scopes := range []string{"*", "sites:read,", "sites:read,sites:read"} {
		if _, err := command(t.Context(), app, "", "token:create", "test", scopes); err == nil {
			t.Fatalf("accepted invalid scopes %q", scopes)
		}
	}
	output, err := command(t.Context(), app, "", "token:create", "test", "sites:read,jobs:read")
	parts := strings.Fields(output)
	if err != nil || len(parts) != 2 {
		t.Fatalf("token creation failed: %v", err)
	}
	id, secret := parts[0], parts[1]
	stored, err := db.SelectOne[string](app.Context(t.Context()), "SELECT token_hash FROM identity_tokens WHERE id = ?", id)
	if err != nil || stored == secret || stored != tokenHash(secret) {
		t.Fatal("only the token digest should be stored")
	}
	browser.Post("/login", credentials("owner@example.test", testPassword)).AssertRedirect("/")
	browser.Get("/v1/sites").AssertUnauthorized().AssertHeaderContains("WWW-Authenticate", "Bearer")
	browser.WithHeader("Authorization", "Bearer "+strings.Repeat("a", 64)).Get("/v1/sites").AssertUnauthorized()
	api := browser.WithHeader("Authorization", "Bearer "+secret)
	api.Get("/v1/sites").AssertOK().AssertSee(id)
	api.Get("/v1/jobs").AssertOK().AssertSee(id)
	api.Post("/v1/sites", nil).AssertForbidden()
	if _, err := command(t.Context(), app, "", "token:revoke", id); err != nil {
		t.Fatalf("token revoke: %v", err)
	}
	api.Get("/v1/sites").AssertUnauthorized()
}
