package shell

import (
	"net/http"

	"go.laravel.com/middleware"
	"go.laravel.com/web"
)

type StrictCSRF struct{}

func (StrictCSRF) Handle(r *web.Request, next web.Next) *web.Response {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
	default:
		// Force Laravel's session-token check even for same-origin browser writes.
		request := r.Request.WithContext(r.Context())
		request.Header = r.Header.Clone()
		request.Header.Del("Sec-Fetch-Site")
		r = r.WithHTTP(request)
	}
	return (middleware.ValidateCSRFToken{}).Handle(r, next)
}

func BrowserSecurity(r *web.Request, next web.Next) *web.Response {
	return next(r).
		WithHeader("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'").
		WithHeader("Referrer-Policy", "no-referrer")
}

func NoStore(r *web.Request, next web.Next) *web.Response {
	return next(r).WithHeader("Cache-Control", "no-store")
}
