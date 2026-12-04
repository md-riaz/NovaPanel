package identity

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/http"
	"slices"
	"strings"

	"github.com/md-riaz/NovaPanel/next/internal/control"
	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/hash"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

//go:embed views/*.html
var views embed.FS

const ownerID = "owner"

type owner struct {
	ID, Email, Password, RememberToken string
}

func (owner) TableName() string { return "identity_owners" }

type Package struct{}

func (Package) Register(app *laravel.Registrar) error {
	files, err := fs.Sub(views, "views")
	if err != nil {
		return err
	}
	app.Views("identity", files)
	app.Migrations(db.Migration{Name: "2026_12_04_000001_identity_create_owners_and_tokens", Run: migrate})
	app.Commands(bootstrapOwner{}, createToken{}, revokeToken{})
	app.Middleware(func(m *laravel.Middleware) {
		m.Web.Append(auth.Session[owner]{})
	})
	app.Web(func(route *routing.Router, _ *config.Config) {
		route.Get("/login", func(r *web.Request) *web.Response {
			if Actor(r).ID == ownerID {
				return web.Redirect("/")
			}
			return web.View("identity::login", false)
		}).Name("login")
		route.Post("/login", login).Name("login.store").Middleware(middleware.ThrottlePerMinute(5).WithBucket("identity-login"))
		route.Post("/logout", logout).Name("logout").Middleware(RequireOwner{})
	})
	return nil
}

func migrate(ctx context.Context) error {
	if _, err := db.Exec(ctx, `CREATE TABLE identity_owners (
		id TEXT NOT NULL PRIMARY KEY CHECK (id = 'owner'),
		email TEXT NOT NULL,
		password TEXT NOT NULL,
		remember_token TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		return err
	}
	_, err := db.Exec(ctx, `CREATE TABLE identity_tokens (
		id TEXT NOT NULL PRIMARY KEY,
		name TEXT NOT NULL,
		token_hash TEXT NOT NULL UNIQUE,
		scopes TEXT NOT NULL
	)`)
	return err
}

func login(r *web.Request) *web.Response {
	if Actor(r).ID == ownerID {
		return web.Redirect("/").WithStatus(http.StatusSeeOther)
	}
	if err := r.ParseForm(); err != nil {
		return web.Abort(http.StatusBadRequest)
	}
	email := normalizeEmail(r.PostForm.Get("email"))
	password := r.PostForm.Get("password")
	if len(email) > 254 || len(password) > hash.MaxBytes {
		return web.View("identity::login", true).WithStatus(http.StatusUnauthorized)
	}
	if err := auth.Attempt(r, email, password, false); err != nil {
		var invalid *web.InputError
		if errors.As(err, &invalid) {
			return web.View("identity::login", true).WithStatus(http.StatusUnauthorized)
		}
		return web.Fail(err)
	}
	return web.Redirect("/").WithStatus(http.StatusSeeOther)
}

func logout(r *web.Request) *web.Response {
	if err := auth.Logout(r); err != nil {
		return web.Fail(err)
	}
	return web.Redirect("/login").WithStatus(http.StatusSeeOther)
}

func normalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

func Actor(r *web.Request) control.Actor {
	return control.Actor{ID: auth.ID(r)}
}

type RequireOwner struct{}

func (RequireOwner) Handle(r *web.Request, next web.Next) *web.Response {
	if Actor(r).ID == ownerID {
		return next(r)
	}
	if r.Method == http.MethodGet && !r.ExpectsJSON() {
		return web.Redirect("/login")
	}
	return web.Abort(http.StatusUnauthorized)
}

type Bearer struct{ Scope string }

type tokenActor struct{ ID string }

func (m Bearer) Handle(r *web.Request, next web.Next) *web.Response {
	secret := r.BearerToken()
	if len(r.Header.Values("Authorization")) != 1 || len(secret) != 64 {
		return bearerUnauthorized()
	}
	var token struct{ ID, Scopes string }
	if err := db.SelectOneInto(r, &token, "SELECT id, scopes FROM identity_tokens WHERE token_hash = ?", tokenHash(secret)); err != nil {
		if db.IsNotFound(err) {
			return bearerUnauthorized()
		}
		return web.Fail(err)
	}
	if !validScope(m.Scope) || !slices.Contains(strings.Split(token.Scopes, ","), m.Scope) {
		return web.Abort(http.StatusForbidden)
	}
	return auth.Via(func(*web.Request) (*tokenActor, error) {
		return &tokenActor{ID: token.ID}, nil
	}).Handle(r, next)
}

func bearerUnauthorized() *web.Response {
	return web.Abort(http.StatusUnauthorized).WithHeader("WWW-Authenticate", `Bearer realm="NovaPanel"`)
}

func validScope(scope string) bool {
	return scope == "sites:read" || scope == "sites:write" || scope == "jobs:read"
}

func tokenHash(secret string) string {
	digest := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(digest[:])
}
