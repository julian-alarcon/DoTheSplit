// Package handlers implements the HTTP surface using net/http.
package handlers

import (
	"encoding/base64"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/julian-alarcon/dothesplit/server/internal/apigen"
	"github.com/julian-alarcon/dothesplit/server/internal/config"
	"github.com/julian-alarcon/dothesplit/server/internal/middleware"
	"github.com/julian-alarcon/dothesplit/server/internal/realtime"
	"github.com/julian-alarcon/dothesplit/server/internal/repo"
	"github.com/julian-alarcon/dothesplit/server/internal/service"
)

// Server bundles dependencies for all handlers.
type Server struct {
	Cfg              *config.Config
	Store            repo.Store
	Auth             *service.AuthService
	MeSvc            *service.MeService
	Groups           *service.GroupService
	Categories       *service.CategoryService
	Expenses         *service.ExpenseService
	Balances         *service.BalanceService
	Settlements      *service.SettlementService
	Recurring        *service.RecurringService
	Transactions     *service.TransactionService
	Activity         *service.ActivityService
	SearchSvc        *service.SearchService
	Imports          *service.SplitwiseImporter
	GroupExpenseImps *service.GroupExpenseImporter
	Exporter         *service.GroupCSVExporter
	Admin            *service.AdminService
	Smtp             *service.SmtpService
	Setup            *service.SetupService
	Mailer           *service.MailerService
	Notifications    *service.NotificationService
	Users            repo.UserRepo
	Audit            repo.AuditRepo

	// Hub fans out activity events to SSE clients. Optional: when nil, the
	// stream endpoint reports 503 (used by unit tests that don't wire realtime).
	Hub *realtime.Hub

	// IP resolves the originating client IP under the configured trusted-proxy
	// policy. Populated by server.New; used by audit logging and step-up.
	IP *middleware.TrustedProxies

	// Version and Commit are stamped into the binary at build time and
	// reported by /healthz so deployments can self-identify.
	Version string
	Commit  string
}

// clientIP resolves the request's client IP via the configured trusted-proxy
// policy, tolerating a nil IP (e.g. a Server built directly in a unit test).
func (s *Server) clientIP(r *http.Request) string {
	if s.IP == nil {
		return ""
	}
	return s.IP.ClientIP(r)
}

// writeJSON encodes v as the response body with the given status. Replaces
// gin's c.JSON.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	// Sorted map keys (stable output, as with encoding/json v1); invalid UTF-8
	// in legacy rows becomes U+FFFD instead of failing the whole response.
	_ = jsonv2.MarshalWrite(w, v, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true))
}

func writeErr(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, apigen.Error{Code: code, Message: message})
}

// bindStrictJSON decodes the request body into dst with encoding/json/v2,
// matching additionalProperties: false in the spec. Rejected with a 400:
//   - unknown fields, including case variants ("Email" for "email")
//   - duplicate keys (no last-one-wins smuggling past other parsers)
//   - invalid UTF-8 and trailing data after the JSON value
//
// Callers should return early when it returns false.
func bindStrictJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := jsonv2.UnmarshalRead(r.Body, dst, jsonv2.RejectUnknownMembers(true)); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+strictJSONError(err))
		return false
	}
	return true
}

// strictJSONError turns a json/v2 error into a stable client message that
// names the offending field or position but never leaks Go type names.
func strictJSONError(err error) string {
	if serr, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
		ptr := serr.JSONPointer
		if serr.Err == jsonv2.ErrUnknownName {
			if parent := ptr.Parent(); parent != "" {
				return fmt.Sprintf("unknown field %q at %q", ptr.LastToken(), parent)
			}
			return fmt.Sprintf("unknown field %q", ptr.LastToken())
		}
		msg := fmt.Sprintf("invalid value at %q", ptr)
		if serr.Err != nil {
			msg += ": " + serr.Err.Error()
		}
		return msg
	}
	// Checked before SyntacticError, which wraps EOF for an empty body.
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return "empty or truncated body"
	}
	if serr, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		return strings.TrimPrefix(serr.Error(), "jsontext: ")
	}
	return err.Error()
}

// stepUpHeader carries the re-entered password of the destructive DELETEs
// (DELETE has no defined body semantics). The value is standard base64 of the
// UTF-8 password, since header values must be ASCII.
const stepUpHeader = "X-Step-Up-Password"

// stepUpPassword decodes the step-up header, writing a 400 when it is missing
// or malformed. The request validator has already checked its shape.
func stepUpPassword(w http.ResponseWriter, r *http.Request) (string, bool) {
	raw, err := base64.StdEncoding.DecodeString(r.Header.Get(stepUpHeader))
	if err != nil || len(raw) == 0 || !utf8.Valid(raw) {
		writeErr(w, http.StatusBadRequest, "bad_request", stepUpHeader+" must be the base64 of the UTF-8 password")
		return "", false
	}
	return string(raw), true
}

// refreshCookieName is the httpOnly cookie carrying the rotating refresh token
// for web SPA clients. Scoped to /v1/auth so only the refresh + revoke
// endpoints ever receive it, minimizing its exposure surface.
const refreshCookieName = "dts_refresh"
const refreshCookiePath = "/v1/auth"

func (s *Server) setRefreshCookie(w http.ResponseWriter, token string, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     refreshCookieName,
		Value:    token,
		Path:     refreshCookiePath,
		Domain:   s.Cfg.CookieDomain,
		MaxAge:   int(ttl / time.Second),
		Secure:   s.Cfg.CookieSecure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearRefreshCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     refreshCookieName,
		Value:    "",
		Path:     refreshCookiePath,
		Domain:   s.Cfg.CookieDomain,
		MaxAge:   -1,
		Secure:   s.Cfg.CookieSecure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}
