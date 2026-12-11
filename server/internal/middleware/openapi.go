package middleware

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/pb33f/libopenapi"
	validator "github.com/pb33f/libopenapi-validator"
	"github.com/pb33f/libopenapi-validator/config"
	verrors "github.com/pb33f/libopenapi-validator/errors"
	"github.com/pb33f/libopenapi-validator/helpers"
)

// RequestValidator enforces the OpenAPI contract on incoming requests: path,
// query and cookie parameters and JSON bodies must match docs/openapi.yaml
// (lengths, ranges, formats, patterns, array sizes). It runs innermost on each
// route, after authentication and rate limiting, so an anonymous request still
// gets 401 before any 400.
//
// Empty and malformed bodies are left to the handler's strict decoder
// (bindStrictJSON), so those keep its messages; this only adds the schema rules.
func RequestValidator(spec []byte) (Middleware, error) {
	doc, err := libopenapi.NewDocument(spec)
	if err != nil {
		return nil, fmt.Errorf("openapi: parse spec: %w", err)
	}
	v, errs := validator.NewValidator(doc, config.WithFormatAssertions())
	if len(errs) > 0 {
		return nil, fmt.Errorf("openapi: build validator: %v", errs)
	}
	// The validator's schema caches aren't documented as concurrency-safe.
	var mu sync.Mutex
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body []byte
			vr := r
			if r.Body != nil {
				// Already capped by MaxBodyBytes; an over-limit read fails here.
				var err error
				if body, err = io.ReadAll(r.Body); err != nil {
					writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid request body")
					return
				}
				_ = r.Body.Close()
				// The validator consumes its own copy; the handler gets a fresh one.
				r.Body = io.NopCloser(bytes.NewReader(body))
				vr = r.Clone(r.Context())
				vr.Body = io.NopCloser(bytes.NewReader(body))
			}
			empty := len(bytes.TrimSpace(body)) == 0
			// Duplicate keys, invalid UTF-8, trailing data: the handler's error.
			if !empty && !jsontext.Value(body).IsValid() {
				next.ServeHTTP(w, r)
				return
			}
			mu.Lock()
			_, verrs := v.ValidateHttpRequestSync(vr)
			mu.Unlock()
			if empty {
				verrs = dropBodyErrors(verrs)
			}
			if len(verrs) > 0 {
				writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid request: "+validationMessage(verrs))
				return
			}
			next.ServeHTTP(w, r)
		})
	}, nil
}

func dropBodyErrors(errs []*verrors.ValidationError) []*verrors.ValidationError {
	var out []*verrors.ValidationError
	for _, e := range errs {
		if e.ValidationType != helpers.RequestBodyValidation {
			out = append(out, e)
		}
	}
	return out
}

var additionalProps = regexp.MustCompile(`^additional properties? (.+) not allowed$`)

// validationMessage reports one failure in the same style as the handlers'
// strict decoder: unknown fields first (they usually explain the rest, e.g. a
// wrong-case key also shows up as a missing required one), with JSON pointers.
func validationMessage(errs []*verrors.ValidationError) string {
	var first string
	for _, e := range errs {
		// Parameter errors carry the parameter name in the message.
		if e.ValidationType == helpers.ParameterValidation {
			if first == "" {
				first = e.Message
				if len(e.SchemaValidationErrors) > 0 {
					first += ": " + e.SchemaValidationErrors[0].Reason
				}
			}
			continue
		}
		for _, s := range e.SchemaValidationErrors {
			ptr := jsonPointer(s.FieldPath)
			if m := additionalProps.FindStringSubmatch(s.Reason); m != nil {
				name := strings.Trim(strings.SplitN(m[1], ",", 2)[0], "' ")
				if ptr == "" {
					return fmt.Sprintf("unknown field %q", name)
				}
				return fmt.Sprintf("unknown field %q at %q", name, ptr)
			}
			if first == "" {
				if ptr == "" {
					ptr = "/"
				}
				first = fmt.Sprintf("invalid value at %q: %s", ptr, s.Reason)
			}
		}
		if first == "" && len(e.SchemaValidationErrors) == 0 {
			first = e.Message
		}
	}
	if first == "" {
		return "request does not match the API contract"
	}
	return first
}

// jsonPointer turns the validator's "$.a.b[0]" path into "/a/b/0" ("" = root).
func jsonPointer(path string) string {
	p := strings.TrimPrefix(path, "$")
	p = strings.NewReplacer("[", ".", "]", "").Replace(p)
	return strings.ReplaceAll(p, ".", "/")
}
