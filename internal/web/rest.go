package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/go-chi/chi/v5"

	apidoc "novapanel/docs/api"
	"novapanel/internal/id"
	"novapanel/internal/rpc"
)

var restRoutes = []route{
	{"GET", "/v1/jobs", "bearer", "job.list"},
	{"GET", "/v1/jobs/{id}", "bearer", "job.status"},
	{"GET", "/v1/sites", "bearer", "site.list"},
	{"GET", "/v1/sites/{id}", "bearer", "site.get"},
	{"POST", "/v1/sites", "bearer", "site.create"},
	{"PATCH", "/v1/sites/{id}", "bearer", "site.update"},
	{"DELETE", "/v1/sites/{id}", "bearer", "site.delete"},
}

var patWire = regexp.MustCompile(`^npat_[0-7][0-9A-HJKMNP-TV-Z]{25}_[0-9a-f]{64}$`)

type restAPI struct {
	options Options
	quotas  transportLimiter
	preauth transportLimiter
	verify  chan struct{}
}

func newREST(o Options) (http.Handler, error) {
	doc, err := openapi3.NewLoader().LoadFromData(apidoc.OpenAPI)
	if err != nil {
		return nil, err
	}
	if err = doc.Validate(context.Background()); err != nil {
		return nil, err
	}
	bindings, err := restBindings(doc, restRoutes)
	if err != nil {
		return nil, err
	}
	api := &restAPI{
		options: o,
		quotas: transportLimiter{
			buckets: make(map[[32]byte]transportBucket),
			rps:     float64(o.RateLimitRPS), burst: float64(o.RateLimitBurst),
		},
		preauth: transportLimiter{
			buckets: make(map[[32]byte]transportBucket),
			rps:     4 * float64(o.RateLimitRPS), burst: 4 * float64(o.RateLimitBurst),
		},
		verify: make(chan struct{}, 4),
	}
	router := chi.NewRouter()
	deny := func(w http.ResponseWriter, _ *http.Request) { restError(w, "not_found") }
	router.NotFound(deny)
	router.MethodNotAllowed(deny)
	for _, rt := range restRoutes {
		binding := bindings[rt]
		router.MethodFunc(rt.method, strings.TrimPrefix(rt.path, "/v1"), func(w http.ResponseWriter, r *http.Request) {
			api.serve(w, r, rt, binding)
		})
	}
	return router, nil
}

func restBindings(doc *openapi3.T, routes []route) (map[route]*routers.Route, error) {
	bindings := make(map[route]*routers.Route, len(routes))
	seen := make(map[[2]string]bool, len(routes))
	security := openapi3.SecurityRequirements{{"bearerAuth": []string{}}}
	for _, rt := range routes {
		key := [2]string{rt.method, rt.path}
		item := doc.Paths.Find(rt.path)
		if rt.auth != "bearer" || !strings.HasPrefix(rt.path, "/v1/") || seen[key] || item == nil {
			return nil, fmt.Errorf("invalid REST binding for %s %s", rt.method, rt.path)
		}
		operation := item.GetOperation(rt.method)
		if operation == nil || operation.OperationID != rt.verb || operation.Security != nil || !reflect.DeepEqual(doc.Security, security) {
			return nil, fmt.Errorf("invalid OpenAPI operation for %s %s", rt.method, rt.path)
		}
		seen[key] = true
		bindings[rt] = &routers.Route{Spec: doc, Path: rt.path, PathItem: item, Method: rt.method, Operation: operation}
	}
	for path, item := range doc.Paths.Map() {
		for method := range item.Operations() {
			if !seen[[2]string{method, path}] {
				return nil, fmt.Errorf("unbound OpenAPI operation %s %s", method, path)
			}
		}
	}
	return bindings, nil
}

type keyedRESTClient interface {
	CallWithIdempotency(context.Context, string, any, string, string) (rpc.Reply, error)
}

func (a *restAPI) serve(w http.ResponseWriter, r *http.Request, rt route, binding *routers.Route) {
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 {
		restError(w, "unauthenticated")
		return
	}
	scheme, bearer, ok := strings.Cut(headers[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || !patWire.MatchString(bearer) {
		restError(w, "unauthenticated")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	client, tokenID, code := a.verifyToken(ctx, bearer)
	if code != "" {
		restError(w, code)
		return
	}
	defer client.Close()
	if !a.quotas.allow("rest:token:"+tokenID, a.options.Now()) {
		restError(w, "rate_limited")
		return
	}
	args, key, err := restArgs(w, r.WithContext(ctx), binding)
	if err != nil {
		restError(w, "bad_request")
		return
	}
	var reply rpc.Reply
	if r.Method == http.MethodGet {
		reply, err = client.Call(ctx, rt.verb, args, bearer)
	} else {
		keyed, ok := client.(keyedRESTClient)
		if !ok {
			restError(w, "agent_unavailable")
			return
		}
		reply, err = keyed.CallWithIdempotency(ctx, rt.verb, args, bearer, key)
	}
	if code = restRPCCode(reply, err); code != "" {
		restError(w, code)
		return
	}
	status, result, err := restResult(rt.verb, reply.Data)
	if err != nil {
		restError(w, "agent_error")
		return
	}
	restJSON(w, status, result)
}

func (a *restAPI) verifyToken(ctx context.Context, bearer string) (RPCClient, string, string) {
	// Bound Argon2 work across claimed IDs and connections before calling the agent.
	select {
	case a.verify <- struct{}{}:
		defer func() { <-a.verify }()
	default:
		return nil, "", "rate_limited"
	}
	if !a.preauth.allow("rest:verify", a.options.Now()) {
		return nil, "", "rate_limited"
	}
	client, err := a.options.Dial()
	if err != nil {
		return nil, "", "agent_unavailable"
	}
	reply, err := client.Call(ctx, "tokens.verify", map[string]string{"token": bearer}, "")
	code := restRPCCode(reply, err)
	var result struct {
		TokenID string `json:"token_id"`
	}
	if code == "" && (decodeRESTReply(reply.Data, &result) != nil || !id.Valid(result.TokenID)) {
		code = "agent_error"
	}
	if code != "" {
		_ = client.Close()
		return nil, "", code
	}
	return client, result.TokenID, ""
}

var restStatuses = map[string]int{
	"bad_request": 400, "invalid_argument": 400, "unauthenticated": 401, "forbidden": 403,
	"not_found": 404, "unknown_verb": 404, "conflict": 409, "interrupted": 409,
	"precondition_failed": 412, "locked": 423, "rate_limited": 429,
	"agent_error": 500, "unsupported": 501, "agent_unavailable": 503, "deadline_exceeded": 504,
}

func restRPCCode(reply rpc.Reply, err error) string {
	if reply.OK && err == nil {
		return ""
	}
	if !reply.OK && restStatuses[reply.Code] != 0 {
		return reply.Code
	}
	return "agent_unavailable"
}

func restError(w http.ResponseWriter, code string) {
	status := restStatuses[code]
	switch status {
	case http.StatusUnauthorized:
		w.Header().Set("WWW-Authenticate", "Bearer")
	case http.StatusTooManyRequests:
		w.Header().Set("Retry-After", "1")
	}
	details := map[string]string{}
	if code == "bad_request" {
		details["reason"] = "invalid_request"
	}
	restJSON(w, status, map[string]any{"error": map[string]any{
		"code": code, "message": http.StatusText(status), "details": details,
	}})
}

func restJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

var restValidation = openapi3filter.Options{
	// Authentication already succeeded through the agent. No OpenAPI callback grants scope.
	AuthenticationFunc:  openapi3filter.NoopAuthenticationFunc,
	SkipSettingDefaults: true,
}
