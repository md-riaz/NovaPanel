package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/go-chi/chi/v5"
)

var (
	errRESTArgs = errors.New("invalid REST request")
	keyWire     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

func restArgs(w http.ResponseWriter, r *http.Request, binding *routers.Route) (map[string]any, string, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, "", errRESTArgs
	}
	for name, values := range query {
		if len(values) != 1 || binding.Operation.Parameters.GetByInAndName(openapi3.ParameterInQuery, name) == nil {
			return nil, "", errRESTArgs
		}
	}
	var key string
	if r.Method != http.MethodGet {
		values := r.Header.Values("Idempotency-Key")
		if len(values) != 1 || !keyWire.MatchString(values[0]) {
			return nil, "", errRESTArgs
		}
		key = strings.ToLower(values[0])
	}
	var raw []byte
	if r.Body != nil && r.Body != http.NoBody {
		body := http.MaxBytesReader(w, r.Body, 16<<10)
		defer body.Close()
		raw, err = io.ReadAll(body)
		if err != nil {
			return nil, "", errRESTArgs
		}
	}
	args := map[string]any{}
	if len(raw) > 0 {
		contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if binding.Operation.RequestBody == nil || len(r.Header.Values("Content-Type")) != 1 || err != nil || contentType != "application/json" || !utf8.Valid(raw) {
			return nil, "", errRESTArgs
		}
		args, err = decodeRESTObject(raw)
		if err != nil {
			return nil, "", err
		}
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.GetBody = nil
	pathID := chi.URLParam(r, "id")
	input := &openapi3filter.RequestValidationInput{
		Request: r, PathParams: map[string]string{"id": pathID}, QueryParams: query,
		Route: binding, Options: &restValidation,
	}
	if err := openapi3filter.ValidateRequest(r.Context(), input); err != nil {
		return nil, "", errRESTArgs
	}
	switch binding.Operation.OperationID {
	case "job.list":
		if query.Has("status") {
			state := query.Get("status")
			if state == "succeeded" {
				state = "done"
			}
			args["state"] = state
		}
		if query.Has("limit") {
			limit, err := strconv.Atoi(query.Get("limit"))
			if err != nil {
				return nil, "", errRESTArgs
			}
			args["limit"] = limit
		}
		if query.Has("before") {
			args["before"] = query.Get("before")
		}
	case "job.status":
		args["id"] = pathID
	case "site.get", "site.update", "site.delete":
		if bodyID, present := args["site_id"]; present && bodyID != pathID {
			return nil, "", errRESTArgs
		}
		args["site_id"] = pathID
	}
	if binding.Operation.OperationID == "site.delete" {
		for _, flag := range []string{"purge_files", "purge_databases"} {
			if args[flag] == false {
				delete(args, flag)
			}
		}
	}
	return args, key, nil
}

// Each mutation has a flat JSON object. Reject duplicate keys and trailing data before schema validation.
func decodeRESTObject(raw []byte) (map[string]any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, errRESTArgs
	}
	args := map[string]any{}
	for d.More() {
		token, err := d.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return nil, errRESTArgs
		}
		if _, exists := args[name]; exists {
			return nil, errRESTArgs
		}
		var value any
		if err := d.Decode(&value); err != nil {
			return nil, errRESTArgs
		}
		if number, ok := value.(json.Number); ok {
			n, err := number.Int64()
			if err != nil {
				return nil, errRESTArgs
			}
			value = n
		}
		args[name] = value
	}
	if _, err := d.Token(); err != nil {
		return nil, errRESTArgs
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errRESTArgs
	}
	return args, nil
}
