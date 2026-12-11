package server_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/julian-alarcon/dothesplit/server/internal/apigen"
	"github.com/pb33f/libopenapi"
	validator "github.com/pb33f/libopenapi-validator"
	"github.com/pb33f/libopenapi-validator/config"
	verrors "github.com/pb33f/libopenapi-validator/errors"
	"github.com/pb33f/libopenapi-validator/helpers"
)

// Contract tests: every exchange through testHTTPClient is checked against
// docs/openapi.yaml, so the whole integration suite doubles as a contract suite
// on both engines.
//   - Responses are always validated: documented status, content type and body.
//   - Requests are validated only when the server accepted them (2xx): many
//     tests send invalid requests on purpose, and a 2xx for a request the spec
//     rejects means the server is more lenient than the contract.

var (
	contractOnce sync.Once
	contractV    validator.Validator
	contractErr  error
	// The validator's caches aren't documented as concurrency-safe and some
	// tests fire requests in parallel, so exchanges are validated one at a time.
	contractMu sync.Mutex
)

func loadContract() (validator.Validator, error) {
	contractOnce.Do(func() {
		doc, err := libopenapi.NewDocument(apigen.Spec)
		if err != nil {
			contractErr = err
			return
		}
		v, errs := validator.NewValidator(doc,
			config.WithFormatAssertions(),
			config.WithStrictMode(),
			// Set on every response by global middleware (security.go, the
			// request-id middleware), not part of any one operation's contract.
			config.WithStrictIgnoredHeadersExtra(globalResponseHeaders...),
			// Audit metadata is a free-form object (additionalProperties: true),
			// which strict mode doesn't honor.
			config.WithStrictIgnorePaths("$.body.items[*].metadata.*"),
		)
		if len(errs) > 0 {
			contractErr = fmt.Errorf("build validator: %v", errs)
			return
		}
		contractV = v
	})
	return contractV, contractErr
}

func TestOpenAPISpecValid(t *testing.T) {
	v, err := loadContract()
	if err != nil {
		t.Fatalf("load spec: %v", err)
	}
	if ok, errs := v.ValidateDocument(); !ok {
		t.Fatalf("docs/openapi.yaml is not a valid OpenAPI 3.0.3 document:\n%s", formatContractErrors(errs))
	}
}

var globalResponseHeaders = []string{
	"Content-Security-Policy", "Strict-Transport-Security", "X-Content-Type-Options",
	"X-Frame-Options", "Referrer-Policy", "X-Request-Id",
	// The rate limiter sets these on every response of a limited route, error
	// responses included; the spec documents them on the 2xx and 429 responses.
	"RateLimit-Limit", "RateLimit-Remaining", "RateLimit-Reset",
	// Browser fetch metadata, sent by the CSRF tests.
	"Origin", "Sec-Fetch-Site",
}

// inContract reports whether a path is served by the API contract (the SPA
// shell and its static assets are not).
func inContract(path string) bool {
	return strings.HasPrefix(path, "/v1/") || path == "/healthz" || path == "/readyz"
}

type contractTransport struct{ next http.RoundTripper }

func (c contractTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var reqBody []byte
	if req.Body != nil {
		var err error
		if reqBody, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(reqBody))
	}
	resp, err := c.next.RoundTrip(req)
	if err != nil || !inContract(req.URL.Path) {
		return resp, err
	}
	// The SSE stream never ends; its framing is pinned by stream_test.go.
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return resp, nil
	}
	respBody, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(respBody))

	v, err := loadContract()
	if err != nil {
		return nil, fmt.Errorf("openapi contract: %w", err)
	}
	// The validator consumes bodies, so it gets its own copies.
	clone := func() *http.Request {
		r := req.Clone(req.Context())
		r.Body = io.NopCloser(bytes.NewReader(reqBody))
		return r
	}
	vresp := *resp
	vresp.Body = io.NopCloser(bytes.NewReader(respBody))

	contractMu.Lock()
	var errs []*verrors.ValidationError
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if ok, e := v.ValidateHttpRequestSync(clone()); !ok {
			errs = append(errs, e...)
		}
	}
	if ok, e := v.ValidateHttpResponse(clone(), &vresp); !ok {
		errs = append(errs, e...)
	}
	contractMu.Unlock()

	// Tests that probe unknown routes get the router's 404/405, which no
	// operation documents.
	if (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed) && onlyPathErrors(errs) {
		return resp, nil
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("openapi contract violation: %s %s -> %d\n%s\nresponse body: %s",
			req.Method, req.URL.Path, resp.StatusCode, formatContractErrors(errs), truncate(respBody, 500))
	}
	return resp, nil
}

func onlyPathErrors(errs []*verrors.ValidationError) bool {
	for _, e := range errs {
		if e.ValidationType != helpers.PathValidation {
			return false
		}
	}
	return len(errs) > 0
}

func formatContractErrors(errs []*verrors.ValidationError) string {
	var b strings.Builder
	for _, e := range errs {
		fmt.Fprintf(&b, "  - %s: %s\n", e.Message, e.Reason)
		for _, s := range e.SchemaValidationErrors {
			fmt.Fprintf(&b, "      %s\n", s.Reason)
		}
	}
	return b.String()
}

func truncate(b []byte, n int) string {
	if len(b) > n {
		return string(b[:n]) + "..."
	}
	return string(b)
}
