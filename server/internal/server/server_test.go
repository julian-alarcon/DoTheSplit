package server_test

import (
	"bytes"
	"context"
	"encoding/base64"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/julian-alarcon/dothesplit/server/internal/config"
	"github.com/julian-alarcon/dothesplit/server/internal/crypto"
	"github.com/julian-alarcon/dothesplit/server/internal/handlers"
	"github.com/julian-alarcon/dothesplit/server/internal/realtime"
	"github.com/julian-alarcon/dothesplit/server/internal/repo"
	pgstore "github.com/julian-alarcon/dothesplit/server/internal/repo/postgres"
	litestore "github.com/julian-alarcon/dothesplit/server/internal/repo/sqlite"
	"github.com/julian-alarcon/dothesplit/server/internal/server"
	"github.com/julian-alarcon/dothesplit/server/internal/service"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcpg "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

// testHTTPClient is a per-package client with an explicit timeout and a
// fresh transport. Using http.DefaultClient across many tests pools TCP
// connections to httptest servers that get torn down by t.Cleanup; a
// goroutine that picks a stale conn from the pool can hang inside Do() for
// the full kernel TCP retransmit window (15+ minutes), which masquerades
// as a test deadlock under -race on slow CI runners.
var testHTTPClient = &http.Client{
	// Generous timeout because under -race + 2 vCPU CI, Argon2id hashes
	// (~250ms each, 64 MiB) can stack on top of pgxpool conn-acquire and
	// SELECT … FOR UPDATE waits. 90s caps a hung test without flaking on
	// the heavy concurrent paths (TestAdminBootstrapRace).
	Timeout: 90 * time.Second,
	// Every exchange is checked against docs/openapi.yaml (contract_test.go).
	Transport: contractTransport{next: &http.Transport{
		DisableKeepAlives:   true,
		MaxIdleConnsPerHost: -1,
	}},
}

// readPostgresMigrations concatenates every *.up.sql file in migrations/ in
// filename order. (SQLite applies its own embedded migrations via litestore.Open.)
func readPostgresMigrations(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatalf("ok = false, want true")
	}
	dir := filepath.Join(filepath.Dir(file), "..", "..", "migrations")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var out bytes.Buffer
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".up.sql") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		out.Write(b)
		out.WriteString("\n")
	}
	return out.String()
}

type testStack struct {
	srv        *httptest.Server
	store      repo.Store
	setupToken string // cleartext install token captured from EnsureToken
	// Service handles exposed for tests that need to drive background paths
	// (e.g. the recurring-expense worker tick) directly.
	recurringSvc *service.RecurringService
	mailerSvc    *service.MailerService
}

// testRawStore is the engine-agnostic test-support surface both concrete stores
// implement (see repo/{postgres,sqlite}/testsupport.go). It lets a single test
// seed/inspect rows without writing dialect-specific SQL in the test itself.
type testRawStore interface {
	SeedSMTPConfig(ctx context.Context) error
	SeedSMTPConfigAt(ctx context.Context, host string, port int) error
	PinLatestCodeHash(ctx context.Context, purpose string, codeHash []byte) (int64, error)
	ExpireActiveTokens(ctx context.Context, purpose string) error
	CountVerificationTokens(ctx context.Context, purpose, userID string, activeOnly bool) (int, error)
	CountActiveUsers(ctx context.Context) (int, error)
	UserDisplayName(ctx context.Context, userID string) (string, error)
	RecurringNextRun(ctx context.Context, id string) (time.Time, error)
	BreakRecurringTemplate(ctx context.Context, id string) error
	DeadLetterOutbox(ctx context.Context, lastErr string) error
	OutboxBodies(ctx context.Context, template string) ([]string, error)
	OutboxRows(ctx context.Context, template string) ([]repo.OutboxRow, error)
	MakeOutboxDue(ctx context.Context) error
	SetExpenseDescription(ctx context.Context, id, desc string) error
}

// raw exposes the engine-specific test-support helpers on the active store.
func (ts *testStack) raw() testRawStore { return ts.store.(testRawStore) }

// testEngine is the per-engine store plus realtime wiring the harness needs.
type testEngine struct {
	store        repo.Store
	usesListener bool
	listenerPool *pgxpool.Pool // Postgres only
	cleanup      func()
}

// testDBDriver selects the engine under test: TEST_DB_DRIVER=postgres (default)
// or sqlite. CI runs the suite once per value.
func testDBDriver() string {
	if d := strings.ToLower(strings.TrimSpace(os.Getenv("TEST_DB_DRIVER"))); d != "" {
		return d
	}
	return "postgres"
}

// newTestStore builds the store for the engine under test, applying migrations
// and returning the realtime wiring. For SQLite it wires the hub publisher so
// committed activity events reach SSE subscribers.
func newTestStore(t *testing.T, hub *realtime.Hub) *testEngine {
	t.Helper()
	if testDBDriver() == "sqlite" {
		return newSQLiteTestStore(t, hub)
	}
	return newPostgresTestStore(t)
}

func newPostgresTestStore(t *testing.T) *testEngine {
	t.Helper()
	ctx := t.Context()
	pgc, err := tcpg.Run(ctx,
		"postgres:18.7-alpine", // keep in sync with docker-compose.postgres.yml (Renovate groups them)
		tcpg.WithDatabase("dts"),
		tcpg.WithUsername("dts"),
		tcpg.WithPassword("dts"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).WithStartupTimeout(60*time.Second),
		),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	dsn, err := pgc.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Bump pool size well above the highest concurrency the suite issues
	// (TestAdminBootstrapRace fires 8 in parallel; we add headroom for
	// pgxpool keepalive checks and other background queries that compete
	// for conns under -race on small CI runners).
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	poolCfg.MaxConns = 16
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	_, err = pool.Exec(ctx, readPostgresMigrations(t))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// A dedicated single-connection pool for the LISTEN goroutine, mirroring cmd/server.
	listenerPool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	return &testEngine{
		store:        pgstore.NewStore(pool),
		usesListener: true,
		listenerPool: listenerPool,
		cleanup: func() {
			listenerPool.Close()
			pool.Close()
			_ = pgc.Terminate(context.Background())
		},
	}
}

func newSQLiteTestStore(t *testing.T, hub *realtime.Hub) *testEngine {
	t.Helper()
	// A shared-cache in-memory database, unique per test, so the api goroutines
	// and the test share one DB and it lives until every connection closes.
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", sanitizeName(t.Name()))
	store, err := litestore.Open(t.Context(), dsn, hubPublisher{hub})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return &testEngine{
		store:        store,
		usesListener: false,
		cleanup:      store.Close,
	}
}

// hubPublisher adapts the hub to repo.ActivityPublisher for the SQLite path
// (matches storefactory.hubPublisher; duplicated here to keep the test package
// independent of that internal type).
type hubPublisher struct{ hub *realtime.Hub }

func (p hubPublisher) PublishCommitted(ev repo.ActivityEventSignal) {
	p.hub.Publish(realtime.Event{
		ID: ev.ID, GroupID: ev.GroupID, ActorID: ev.ActorID, Action: ev.Action,
		ExpenseID: ev.ExpenseID, SettlementID: ev.SettlementID, CreatedAt: ev.CreatedAt,
	})
}

// sanitizeName makes a test name safe for a SQLite shared-cache identifier.
func sanitizeName(s string) string {
	return strings.NewReplacer("/", "_", " ", "_", "#", "_").Replace(s)
}

// setupTokens maps test-server URL → install-token cleartext, so the
// registerUser helper can transparently consume it for the very first
// registration without changing the helper's signature (used by ~34 sites).
var setupTokens sync.Map

// setupOpt mutates the test config before the server is built.
type setupOpt func(*config.Config)

// withAuthRateLimit pins the auth limiter to the given per-minute value (the
// harness default is generous; the hardening test uses this to assert the
// production limit trips).
func withAuthRateLimit(perMin int) setupOpt {
	return func(c *config.Config) { c.AuthRateLimitPerMin = perMin }
}

func setup(t *testing.T, opts ...setupOpt) *testStack {
	t.Helper()

	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	cfg := &config.Config{
		AccessTokenTTLMin:  15,
		RefreshTokenTTLDay: 30,
		// Generous so the suite (each registerUser now does register + token
		// login, two auth-limited calls) doesn't trip the limiter. The
		// hardening test pins the production value explicitly.
		AuthRateLimitPerMin: 1000,
		EmailEncKey:         key,
		EmailHMACKey:        key,
		PasswordPepper:      key,
		JWTSigningKey:       key,
	}
	for _, opt := range opts {
		opt(cfg)
	}
	email, err := crypto.NewEmailCipher(cfg.EmailEncKey, cfg.EmailHMACKey)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Real-time hub, mirroring cmd/server. The SQLite store publishes committed
	// activity events straight to it; the Postgres path feeds it via RunListener.
	hub := realtime.NewHub()
	eng := newTestStore(t, hub)

	store := eng.store
	users := store.Users()
	groups := store.Groups()
	expenses := store.Expenses()
	settlements := store.Settlements()
	balances := store.Balances()
	recurring := store.Recurring()
	categories := store.Categories()
	categorySvc := service.NewCategoryService(categories)
	transactionRepo := store.Transactions()
	auditRepo := store.Audit()
	smtpRepo := store.Smtp()
	setupRepo := store.Setup()
	verificationRepo := store.Verification()
	outboxRepo := store.EmailOutbox()

	groupSvc := service.NewGroupService(groups, users, balances, email)
	mailerSvc := service.NewMailerService(smtpRepo, outboxRepo, email, cfg.WebOrigin, nil)
	authSvc := service.NewAuthService(store, users, auditRepo, verificationRepo, mailerSvc, setupRepo, email, cfg.PasswordPepper)
	authSvc.SetTokenAuth(store.RefreshTokens(), cfg.JWTSigningKey,
		time.Duration(cfg.AccessTokenTTLMin)*time.Minute,
		time.Duration(cfg.RefreshTokenTTLDay)*24*time.Hour)
	setupSvc := service.NewSetupService(store, setupRepo, authSvc, auditRepo)
	notificationSvc := service.NewNotificationService(users, mailerSvc, email)
	// Mirror the production startup hook so the test instance starts in
	// the same state cmd/server/main.go produces. Capture the cleartext token
	// for tests that exercise the install ceremony directly.
	setupTok, _, _, err := setupSvc.EnsureToken(t.Context())
	if err != nil {
		t.Fatalf("setup ensure token: %v", err)
	}
	settlementSvc := service.NewSettlementService(settlements, groups)
	recurringSvc := service.NewRecurringService(recurring, expenses, groups, categorySvc)
	groupSvc.SetNotifications(notificationSvc)
	settlementSvc.SetNotifications(users, notificationSvc)
	recurringSvc.SetNotifications(users, notificationSvc)
	expenseSvc := service.NewExpenseService(expenses, groups, categorySvc)
	importSvc := service.NewSplitwiseImporter(store, users, groups, expenseSvc, categorySvc, settlements, authSvc, email)
	groupExpenseImporterSvc := service.NewGroupExpenseImporter(groups, groupSvc, expenseSvc, categorySvc)
	exporterSvc := service.NewGroupCSVExporter(groupSvc, groups, expenseSvc, settlements, categorySvc, users, store.Activity())

	// Postgres feeds the hub via a LISTEN goroutine (mirroring cmd/server); SQLite
	// publishes to the hub directly from the store, so no listener runs.
	listenerCtx, cancelListener := context.WithCancel(context.Background())
	if eng.usesListener {
		go realtime.RunListener(listenerCtx, eng.listenerPool, hub, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}

	h := server.New(&handlers.Server{
		Cfg:              cfg,
		Store:            store,
		Auth:             authSvc,
		MeSvc:            newMeSvcWithAuth(users, email, cfg.PasswordPepper, authSvc),
		Groups:           groupSvc,
		Categories:       categorySvc,
		Expenses:         expenseSvc,
		Balances:         service.NewBalanceService(balances, groups),
		Settlements:      settlementSvc,
		Recurring:        recurringSvc,
		Transactions:     service.NewTransactionService(groupSvc, transactionRepo, expenses, settlements, recurring),
		Activity:         service.NewActivityService(groupSvc, store.Activity()),
		SearchSvc:        service.NewSearchService(groupSvc, groups, store.Search(), expenses, settlements),
		Imports:          importSvc,
		GroupExpenseImps: groupExpenseImporterSvc,
		Exporter:         exporterSvc,
		Admin:            service.NewAdminService(store, users, groups, auditRepo, authSvc, email, cfg.PasswordPepper),
		Smtp:             service.NewSmtpService(smtpRepo, email),
		Setup:            setupSvc,
		Mailer:           mailerSvc,
		Notifications:    notificationSvc,
		Users:            users,
		Audit:            auditRepo,
		Hub:              hub,
	})
	srv := httptest.NewServer(h)
	setupTokens.Store(srv.URL, setupTok)

	ts := &testStack{srv: srv, store: store, setupToken: setupTok, recurringSvc: recurringSvc, mailerSvc: mailerSvc}
	t.Cleanup(func() {
		cancelListener()
		srv.Close()
		eng.cleanup()
	})
	return ts
}

func newMeSvcWithAuth(users repo.UserRepo, email *crypto.EmailCipher, pepper []byte, auth *service.AuthService) *service.MeService {
	m := service.NewMeService(users, email, pepper)
	m.SetAuth(auth)
	return m
}

// applyAuth attaches the test credential to a request. The cross-test helpers
// thread a *http.Cookie as the credential carrier: the real dts_refresh cookie
// (used by the refresh/revoke flow tests) is sent as a cookie, while any other
// non-nil value carries a bearer access token in its Value and is sent as an
// Authorization header. This lets the whole suite stay on the bearer flow while
// keeping the existing cookieA/cookieB call-site shape.
func applyAuth(req *http.Request, cred *http.Cookie) {
	if cred == nil {
		return
	}
	if cred.Name == refreshCookieNameTest {
		req.AddCookie(cred)
		return
	}
	req.Header.Set("Authorization", "Bearer "+cred.Value)
}

// bearerCred wraps an access token in the *http.Cookie carrier the test helpers
// thread around. Name is a sentinel so applyAuth sends it as a header.
func bearerCred(accessToken string) *http.Cookie {
	return &http.Cookie{Name: "bearer", Value: accessToken}
}

// request is a tiny helper used throughout the test.
func request(t *testing.T, method, url string, body any, cred *http.Cookie) (*http.Response, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := jsonv2.MarshalWrite(&buf, body); err != nil {
			t.Fatalf("jsonv2.MarshalWrite(&buf, body): %v", err)
		}
	}
	req, err := http.NewRequest(method, url, &buf)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	applyAuth(req, cred)
	resp, err := testHTTPClient.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var out map[string]any
	if resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
		_ = jsonv2.UnmarshalRead(resp.Body, &out)
	}
	return resp, out
}

// stepUpDelete issues a DELETE carrying the step-up password in the
// X-Step-Up-Password header (base64 of the UTF-8 password), as the account and
// admin deletes require.
func stepUpDelete(t *testing.T, url, password string, cred *http.Cookie) (*http.Response, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodDelete, url, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	req.Header.Set("X-Step-Up-Password", base64.StdEncoding.EncodeToString([]byte(password)))
	applyAuth(req, cred)
	resp, err := testHTTPClient.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = jsonv2.UnmarshalRead(resp.Body, &out)
	return resp, out
}

// rawRequest issues the same kind of authenticated call as request(), but
// returns the live response so callers can read headers / non-JSON bodies.
// Useful for the avatar download (image/png) and Set-Cookie inspection.
func rawRequest(t *testing.T, method, url string, body any, cred *http.Cookie) (*http.Response, []byte) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := jsonv2.MarshalWrite(&buf, body); err != nil {
			t.Fatalf("jsonv2.MarshalWrite(&buf, body): %v", err)
		}
	}
	req, err := http.NewRequest(method, url, &buf)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	applyAuth(req, cred)
	resp, err := testHTTPClient.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var data []byte
	if resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
		data, _ = io.ReadAll(resp.Body)
	}
	return resp, data
}

// requestList is like request but decodes the body as a JSON array.
func requestList(t *testing.T, method, url string, body any, cred *http.Cookie) (*http.Response, []map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := jsonv2.MarshalWrite(&buf, body); err != nil {
			t.Fatalf("jsonv2.MarshalWrite(&buf, body): %v", err)
		}
	}
	req, err := http.NewRequest(method, url, &buf)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	applyAuth(req, cred)
	resp, err := testHTTPClient.Do(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var out []map[string]any
	if resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
		_ = jsonv2.UnmarshalRead(resp.Body, &out)
	}
	return resp, out
}

// refreshCookieNameTest is the httpOnly refresh cookie the bearer flow sets.
// Kept in sync with handlers.refreshCookieName.
const refreshCookieNameTest = "dts_refresh"

// tokenLogin exchanges credentials for a bearer access token via /v1/auth/token
// and returns the credential carrier the test helpers thread around.
func tokenLogin(t *testing.T, base, email, pw string) *http.Cookie {
	t.Helper()
	resp, out := request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": email, "password": pw,
	}, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusOK)
	}
	access, _ := out["accessToken"].(string)
	if access == "" {
		t.Fatalf("token login returned no access_token: access is empty, want non-empty")
	}
	return bearerCred(access)
}

func registerUser(t *testing.T, base, email, pw, name string) (map[string]any, *http.Cookie) {
	t.Helper()
	body := map[string]any{
		"email":       email,
		"password":    pw,
		"displayName": name,
	}
	resp, out := request(t, "POST", base+"/v1/auth/register", body, nil)
	if resp.StatusCode == http.StatusForbidden {
		// Instance is in first-run setup mode - route this caller through
		// the install ceremony instead. Subsequent calls hit /register.
		tokAny, _ := setupTokens.Load(base)
		tok, _ := tokAny.(string)
		body["token"] = tok
		resp, out = request(t, "POST", base+"/v1/setup/admin", body, nil)
		// Setup endpoint returns the bare User, not a RegisterResponse.
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusCreated)
		}
		return out, tokenLogin(t, base, email, pw)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", out, resp.StatusCode, http.StatusCreated)
	}
	// /v1/auth/register returns RegisterResponse{user, verification_required}.
	// SMTP is unconfigured in tests so verification_required is always false;
	// unwrap the inner user, then log in via the token flow for a bearer cred.
	user, _ := out["user"].(map[string]any)
	if user == nil {
		t.Fatalf("register response missing user field: user = nil, want non-nil")
	}
	return user, tokenLogin(t, base, email, pw)
}

// TestGoldenPath exercises the full MVP flow end-to-end against a real Postgres:
// auth (register/login/logout), groups + membership, expenses with three split
// modes, balance computation, simplified debts, settlements, and authz negatives.
func TestGoldenPath(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	// --- Auth ---
	userA, cookieA := registerUser(t, base, "a@test.dev", "passwordpassword", "Alice")
	userB, cookieB := registerUser(t, base, "b@test.dev", "passwordpassword", "Bob")

	// /me works with session, fails without
	resp, me := request(t, "GET", base+"/v1/me", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", me, resp.StatusCode, http.StatusOK)
	}
	if me["displayName"] != "Alice" {
		t.Fatalf(`me["displayName"] = %v, want %v`, me["displayName"], "Alice")
	}
	// Defaults: week_start = 1 (Monday).
	if got, ok := me["weekStart"].(float64); !ok || got != 1 {
		t.Fatalf(`me["weekStart"] = %v, want %v`, me["weekStart"], 1)
	}

	// PATCH /v1/me: flip week_start to Sunday.
	resp, updMe := request(t, "PATCH", base+"/v1/me", map[string]any{"weekStart": 0}, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", updMe, resp.StatusCode, http.StatusOK)
	}
	if got, ok := updMe["weekStart"].(float64); !ok || got != 0 {
		t.Fatalf(`updMe["weekStart"] = %v, want %v`, updMe["weekStart"], 0)
	}
	if updMe["displayName"] != "Alice" {
		t.Fatalf(`updMe["displayName"] = %v, want %v`, updMe["displayName"], "Alice")
	} // unchanged

	// Invalid week_start (outside enum) → 400.
	resp, _ = request(t, "PATCH", base+"/v1/me", map[string]any{"weekStart": 2}, cookieA)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// Empty PATCH → 400.
	resp, _ = request(t, "PATCH", base+"/v1/me", map[string]any{}, cookieA)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// Restore for downstream tests.
	resp, _ = request(t, "PATCH", base+"/v1/me", map[string]any{"weekStart": 1}, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	resp, _ = request(t, "GET", base+"/v1/me", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}

	// Duplicate register → 409
	resp, _ = request(t, "POST", base+"/v1/auth/register", map[string]any{
		"email": "a@test.dev", "password": "passwordpassword", "displayName": "Alice2",
	}, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusConflict)
	}

	// Bad password → 401
	resp, _ = request(t, "POST", base+"/v1/auth/token", map[string]any{
		"email": "a@test.dev", "password": "wrongwrongwrong",
	}, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}

	// --- Groups ---
	resp, groupBody := request(t, "POST", base+"/v1/groups",
		map[string]any{"name": "Trip"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", groupBody, resp.StatusCode, http.StatusCreated)
	}
	groupID := groupBody["id"].(string)

	// A adds B
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/members",
		map[string]any{"email": "b@test.dev"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// A tries to invite unregistered → 404
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/members",
		map[string]any{"email": "ghost@test.dev"}, cookieA)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNotFound)
	}

	// --- Default split (2-member group) ---
	// Pin a 60/40 default; should round-trip on the GET.
	resp, _ = request(t, "PATCH", base+"/v1/groups/"+groupID, map[string]any{
		"defaultSplit": []map[string]any{
			{"userId": userA["id"], "basisPoints": 6000},
			{"userId": userB["id"], "basisPoints": 4000},
		},
	}, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	resp, listed := requestList(t, "GET", base+"/v1/groups", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	var thisGroup map[string]any
	for _, g := range listed {
		if g["id"] == groupID {
			thisGroup = g
		}
	}
	if thisGroup == nil {
		t.Fatalf("thisGroup = nil, want non-nil")
	}
	ds := thisGroup["defaultSplit"].([]any)
	if len(ds) != 2 {
		t.Fatalf("len(ds) = %d, want %d", len(ds), 2)
	}

	// Sum != 10000 → 400.
	resp, _ = request(t, "PATCH", base+"/v1/groups/"+groupID, map[string]any{
		"defaultSplit": []map[string]any{
			{"userId": userA["id"], "basisPoints": 5000},
			{"userId": userB["id"], "basisPoints": 4000},
		},
	}, cookieA)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// Adding a 3rd member auto-clears the default.
	_, cookieD := registerUser(t, base, "d@test.dev", "passwordpassword", "Dora")
	_ = cookieD
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/members",
		map[string]any{"email": "d@test.dev"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	resp, listed = requestList(t, "GET", base+"/v1/groups", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	for _, g := range listed {
		if g["id"] == groupID {
			if g["defaultSplit"] != nil {
				t.Fatalf(`default_split should auto-clear when group grows past 2: g["defaultSplit"] = %v, want nil`, g["defaultSplit"])
			}
		}
	}

	// Pinning a default on a 3-member group → 400.
	resp, _ = request(t, "PATCH", base+"/v1/groups/"+groupID, map[string]any{
		"defaultSplit": []map[string]any{
			{"userId": userA["id"], "basisPoints": 6000},
			{"userId": userB["id"], "basisPoints": 4000},
		},
	}, cookieA)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// --- Expenses: equal split ---
	resp, e1 := request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
		"description": "Hotel",
		"amountCents": 20000,
		"payerId":     userA["id"],
		"mode":        "equal",
		"splits": []map[string]any{
			{"userId": userA["id"]}, {"userId": userB["id"]},
		},
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", e1, resp.StatusCode, http.StatusCreated)
	}
	hotelID := e1["id"].(string)

	// Balances: A +100, B -100
	resp, bal := request(t, "GET", base+"/v1/groups/"+groupID+"/balances", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", bal, resp.StatusCode, http.StatusOK)
	}
	nets := netMap(bal)
	if nets[userA["id"].(string)] != 10000 {
		t.Fatalf(`nets[userA["id"].(string)] = %v, want %v`, nets[userA["id"].(string)], 10000)
	}
	if nets[userB["id"].(string)] != -10000 {
		t.Fatalf(`nets[userB["id"].(string)] = %v, want %v`, nets[userB["id"].(string)], -10000)
	}

	simp := bal["simplified"].([]any)
	if len(simp) != 1 {
		t.Fatalf("len(simp) = %d, want %d", len(simp), 1)
	}
	d := simp[0].(map[string]any)
	if !reflect.DeepEqual(d["fromUserId"], userB["id"]) {
		t.Fatalf(`d["fromUserId"] = %v, want %v`, d["fromUserId"], userB["id"])
	}
	if !reflect.DeepEqual(d["toUserId"], userA["id"]) {
		t.Fatalf(`d["toUserId"] = %v, want %v`, d["toUserId"], userA["id"])
	}
	if got, ok := d["amountCents"].(float64); !ok || got != 10000 {
		t.Fatalf(`d["amountCents"] = %v, want %v`, d["amountCents"], 10000)
	}

	// --- Expenses: exact split ---
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
		"description": "Food",
		"amountCents": 4000,
		"payerId":     userB["id"],
		"mode":        "exact",
		"splits": []map[string]any{
			{"userId": userA["id"], "value": 1000},
			{"userId": userB["id"], "value": 3000},
		},
	}, cookieB)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// A paid 200, owes 100+10 = 110, net = +90
	_, bal = request(t, "GET", base+"/v1/groups/"+groupID+"/balances", nil, cookieA)
	nets = netMap(bal)
	if nets[userA["id"].(string)] != 9000 {
		t.Fatalf(`nets[userA["id"].(string)] = %v, want %v`, nets[userA["id"].(string)], 9000)
	}
	if nets[userB["id"].(string)] != -9000 {
		t.Fatalf(`nets[userB["id"].(string)] = %v, want %v`, nets[userB["id"].(string)], -9000)
	}

	// Exact split that doesn't sum → 400
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
		"description": "Bad",
		"amountCents": 1000,
		"payerId":     userA["id"],
		"mode":        "exact",
		"splits": []map[string]any{
			{"userId": userA["id"], "value": 500},
			{"userId": userB["id"], "value": 400},
		},
	}, cookieA)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// --- Settlement: B pays A $50 ---
	resp, settlementBody := request(t, "POST", base+"/v1/groups/"+groupID+"/settlements", map[string]any{
		"toUserId":    userA["id"],
		"amountCents": 5000,
	}, cookieB)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}
	settlementID := settlementBody["id"].(string)

	_, bal = request(t, "GET", base+"/v1/groups/"+groupID+"/balances", nil, cookieA)
	nets = netMap(bal)
	if nets[userA["id"].(string)] != 4000 {
		t.Fatalf(`nets[userA["id"].(string)] = %v, want %v`, nets[userA["id"].(string)], 4000)
	}
	if nets[userB["id"].(string)] != -4000 {
		t.Fatalf(`nets[userB["id"].(string)] = %v, want %v`, nets[userB["id"].(string)], -4000)
	}

	// --- Settlement delete authz: any group member can delete; non-member cannot ---
	_, cookieStranger := registerUser(t, base, "stranger-settle@test.dev", "passwordpassword", "StrangerSettle")
	resp, _ = request(t, "DELETE", base+"/v1/settlements/"+settlementID, nil, cookieStranger)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusForbidden)
	}
	// A (the recipient, a regular member) deletes B's settlement; balance reverts.
	resp, _ = request(t, "DELETE", base+"/v1/settlements/"+settlementID, nil, cookieA)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}
	resp, _ = request(t, "DELETE", base+"/v1/settlements/"+settlementID, nil, cookieA)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNotFound)
	}
	_, bal = request(t, "GET", base+"/v1/groups/"+groupID+"/balances", nil, cookieA)
	nets = netMap(bal)
	if nets[userA["id"].(string)] != 9000 {
		t.Fatalf(`nets[userA["id"].(string)] = %v, want %v`, nets[userA["id"].(string)], 9000)
	}
	if nets[userB["id"].(string)] != -9000 {
		t.Fatalf(`nets[userB["id"].(string)] = %v, want %v`, nets[userB["id"].(string)], -9000)
	}
	// Re-create the settlement so subsequent assertions in this test still hold.
	resp, settlementBody = request(t, "POST", base+"/v1/groups/"+groupID+"/settlements", map[string]any{
		"toUserId":    userA["id"],
		"amountCents": 5000,
	}, cookieB)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}
	_ = settlementBody

	// --- Categories + expense edits ---
	resp, catsList := requestList(t, "GET", base+"/v1/categories", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if len(catsList) == 0 {
		t.Fatalf("catsList is empty, want non-empty")
	}
	var groceriesID, trainID string
	for _, c := range catsList {
		switch c["slug"] {
		case "groceries":
			groceriesID = c["id"].(string)
		case "train":
			trainID = c["id"].(string)
		}
	}
	if groceriesID == "" {
		t.Fatalf("groceriesID is empty, want non-empty")
	}
	if trainID == "" {
		t.Fatalf("trainID is empty, want non-empty")
	}

	// Expense created without a category → defaults to "other".
	resp, exp := request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
		"description": "Bus",
		"amountCents": 1000,
		"payerId":     userA["id"],
		"mode":        "equal",
		"splits":      []map[string]any{{"userId": userA["id"]}, {"userId": userB["id"]}},
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}
	busID := exp["id"].(string)
	if got, _ := exp["categoryId"].(string); got == "" {
		t.Fatalf(`exp["categoryId"] = %v, want a non-empty string`, exp["categoryId"])
	}

	// PATCH: rename + change category + change amount. 1000→2000 doubles each share.
	resp, upd := request(t, "PATCH", base+"/v1/expenses/"+busID, map[string]any{
		"description": "Train",
		"amountCents": 2000,
		"categoryId":  trainID,
	}, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", upd, resp.StatusCode, http.StatusOK)
	}
	if upd["description"] != "Train" {
		t.Fatalf(`upd["description"] = %v, want %v`, upd["description"], "Train")
	}
	if got, ok := upd["amountCents"].(float64); !ok || got != 2000 {
		t.Fatalf(`upd["amountCents"] = %v, want %v`, upd["amountCents"], 2000)
	}
	if upd["categoryId"] != trainID {
		t.Fatalf(`upd["categoryId"] = %v, want %v`, upd["categoryId"], trainID)
	}
	for _, s := range upd["splits"].([]any) {
		if got, ok := s.(map[string]any)["shareCents"].(float64); !ok || got != 1000 {
			t.Fatalf(`s.(map[string]any)["shareCents"] = %v, want %v`, s.(map[string]any)["shareCents"], 1000)
		}
	}

	// Non-payer group member CAN now edit (authz loosened; history records editor).
	resp, _ = request(t, "PATCH", base+"/v1/expenses/"+busID, map[string]any{
		"description": "Train (edited by B)",
	}, cookieB)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// Non-member cannot edit.
	_, cookieX := registerUser(t, base, "x@test.dev", "passwordpassword", "Mallory")
	resp, _ = request(t, "PATCH", base+"/v1/expenses/"+busID, map[string]any{
		"description": "Hacked",
	}, cookieX)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusForbidden)
	}

	// Revision log: description (A), amount_cents (A), category_id (A), description (B).
	resp, revs := requestList(t, "GET", base+"/v1/expenses/"+busID+"/revisions", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if len(revs) != 4 {
		t.Fatalf("len(revs) = %d, want %d", len(revs), 4)
	}

	// Change the payer to B. Actor A is still the original payer, so allowed.
	resp, updPayer := request(t, "PATCH", base+"/v1/expenses/"+busID, map[string]any{
		"payerId": userB["id"],
	}, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", updPayer, resp.StatusCode, http.StatusOK)
	}
	if !reflect.DeepEqual(updPayer["payerId"], userB["id"]) {
		t.Fatalf(`updPayer["payerId"] = %v, want %v`, updPayer["payerId"], userB["id"])
	}

	// After reassigning the payer to B, original payer A loses edit permission
	// unless A is the group creator - A *is* the creator here, so A can still edit.
	// Non-member payer change → 400.
	resp, _ = request(t, "PATCH", base+"/v1/expenses/"+busID, map[string]any{
		"payerId": "00000000-0000-0000-0000-000000000000",
	}, cookieA)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// Revision log should now have one more row (payer_id) - 5 total.
	resp, revs = requestList(t, "GET", base+"/v1/expenses/"+busID+"/revisions", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if len(revs) != 5 {
		t.Fatalf("len(revs) = %d, want %d", len(revs), 5)
	}
	last := revs[len(revs)-1]
	if last["field"] != "payerId" {
		t.Fatalf(`last["field"] = %v, want %v`, last["field"], "payerId")
	}

	// --- incurred_at on update ---
	// Set the bus expense to a specific historical date and verify the
	// revision row captures it. created_at must NOT change.
	preCreatedAt := upd["createdAt"].(string)
	newDate := "2025-01-15T12:00:00Z"
	resp, withDate := request(t, "PATCH", base+"/v1/expenses/"+busID, map[string]any{
		"incurredAt": newDate,
	}, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", withDate, resp.StatusCode, http.StatusOK)
	}
	if withDate["incurredAt"] != newDate {
		t.Fatalf(`withDate["incurredAt"] = %v, want %v`, withDate["incurredAt"], newDate)
	}
	if withDate["createdAt"] != preCreatedAt {
		t.Fatalf(`created_at must remain immutable: withDate["createdAt"] = %v, want %v`, withDate["createdAt"], preCreatedAt)
	}

	// Revision log gets a new 'incurred_at' row.
	resp, revs = requestList(t, "GET", base+"/v1/expenses/"+busID+"/revisions", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	foundDate := false
	for _, rv := range revs {
		if rv["field"] == "incurredAt" {
			foundDate = true
			if got, _ := rv["newValue"].(string); !strings.Contains(got, "2025-01-15") {
				t.Fatalf(`rv["newValue"] = %q, want it to contain %v`, got, "2025-01-15")
			}
		}
	}
	if !foundDate {
		t.Fatalf("expected an 'incurred_at' revision row: foundDate = false, want true")
	}

	// Re-PATCH with the same value → no new revision row.
	preLen := len(revs)
	resp, _ = request(t, "PATCH", base+"/v1/expenses/"+busID, map[string]any{
		"incurredAt": newDate,
	}, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	resp, revs = requestList(t, "GET", base+"/v1/expenses/"+busID+"/revisions", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	if got := len(revs); got != preLen {
		t.Fatalf("no-op date PATCH should not append a revision: len(revs) = %v, want %v", got, preLen)
	}

	// --- Non-equal splits on update ---
	// Switch to explicit percent mode: 70/30 on a 2000-cent expense.
	resp, updSplits := request(t, "PATCH", base+"/v1/expenses/"+busID, map[string]any{
		"mode": "percent",
		"splits": []map[string]any{
			{"userId": userA["id"], "value": 7000},
			{"userId": userB["id"], "value": 3000},
		},
	}, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", updSplits, resp.StatusCode, http.StatusOK)
	}
	shareByUser := map[string]int64{}
	for _, s := range updSplits["splits"].([]any) {
		m := s.(map[string]any)
		shareByUser[m["userId"].(string)] = int64(m["shareCents"].(float64))
	}
	if shareByUser[userA["id"].(string)] != 1400 {
		t.Fatalf(`shareByUser[userA["id"].(string)] = %v, want %v`, shareByUser[userA["id"].(string)], 1400)
	}
	if shareByUser[userB["id"].(string)] != 600 {
		t.Fatalf(`shareByUser[userB["id"].(string)] = %v, want %v`, shareByUser[userB["id"].(string)], 600)
	}

	// Revision log now has a 'splits' row.
	resp, revs = requestList(t, "GET", base+"/v1/expenses/"+busID+"/revisions", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	foundSplits := false
	for _, rv := range revs {
		if rv["field"] == "splits" {
			foundSplits = true
			var parsed []map[string]any
			if err := jsonv2.Unmarshal([]byte(rv["newValue"].(string)), &parsed); err != nil {
				t.Fatalf(`jsonv2.Unmarshal([]byte(rv["newValue"].(string)), &parsed): %v`, err)
			}
			if len(parsed) != 2 {
				t.Fatalf("len(parsed) = %d, want %d", len(parsed), 2)
			}
		}
	}
	if !foundSplits {
		t.Fatalf("expected a 'splits' revision row: foundSplits = false, want true")
	}

	// Percent that doesn't sum to 100 → 400.
	resp, _ = request(t, "PATCH", base+"/v1/expenses/"+busID, map[string]any{
		"mode": "percent",
		"splits": []map[string]any{
			{"userId": userA["id"], "value": 5000},
			{"userId": userB["id"], "value": 4000},
		},
	}, cookieA)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// Mode without splits → 400.
	resp, _ = request(t, "PATCH", base+"/v1/expenses/"+busID, map[string]any{
		"mode": "exact",
	}, cookieA)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// Unknown category → 400.
	resp, _ = request(t, "PATCH", base+"/v1/expenses/"+busID, map[string]any{
		"categoryId": "00000000-0000-0000-0000-000000000000",
	}, cookieA)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// Create expense with an explicit category_id.
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
		"description": "Market",
		"amountCents": 500,
		"payerId":     userA["id"],
		"categoryId":  groceriesID,
		"mode":        "equal",
		"splits":      []map[string]any{{"userId": userA["id"]}},
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// --- Authz on delete ---
	_, cookieC := registerUser(t, base, "c@test.dev", "passwordpassword", "Carol")
	// Non-member authenticated user cannot delete
	resp, _ = request(t, "DELETE", base+"/v1/expenses/"+hotelID, nil, cookieC)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusForbidden)
	}
	// Any group member (here B - neither creator nor payer of this expense) can delete.
	resp, snack := request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
		"description": "Snacks",
		"amountCents": 200,
		"payerId":     userA["id"],
		"mode":        "equal",
		"splits":      []map[string]any{{"userId": userA["id"]}, {"userId": userB["id"]}},
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}
	snackID := snack["id"].(string)
	resp, _ = request(t, "DELETE", base+"/v1/expenses/"+snackID, nil, cookieB)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}
	// Payer can delete; also soft-delete reflected in balances
	resp, _ = request(t, "DELETE", base+"/v1/expenses/"+hotelID, nil, cookieA)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}
	// Second delete → 404
	resp, _ = request(t, "DELETE", base+"/v1/expenses/"+hotelID, nil, cookieA)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNotFound)
	}

	// --- Transfer ownership ---
	// Fresh group: A is creator, B is a member.
	resp, transferGroupBody := request(t, "POST", base+"/v1/groups",
		map[string]any{"name": "TransferTest"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}
	tgID := transferGroupBody["id"].(string)
	resp, _ = request(t, "POST", base+"/v1/groups/"+tgID+"/members",
		map[string]any{"email": "b@test.dev"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// Non-creator cannot transfer ownership.
	resp, _ = request(t, "PATCH", base+"/v1/groups/"+tgID, map[string]any{
		"createdBy": userB["id"],
	}, cookieB)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusForbidden)
	}

	// Creator cannot hand the group to a non-member.
	stranger, _ := registerUser(t, base, "stranger@test.dev", "passwordpassword", "Stranger")
	resp, _ = request(t, "PATCH", base+"/v1/groups/"+tgID, map[string]any{
		"createdBy": stranger["id"],
	}, cookieA)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// Happy path: A transfers to B.
	resp, transferred := request(t, "PATCH", base+"/v1/groups/"+tgID, map[string]any{
		"createdBy": userB["id"],
	}, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", transferred, resp.StatusCode, http.StatusOK)
	}
	if !reflect.DeepEqual(transferred["createdBy"], userB["id"]) {
		t.Fatalf(`transferred["createdBy"] = %v, want %v`, transferred["createdBy"], userB["id"])
	}

	// Now A (former creator) is just a regular member; can no longer transfer.
	resp, _ = request(t, "PATCH", base+"/v1/groups/"+tgID, map[string]any{
		"createdBy": userA["id"],
	}, cookieA)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusForbidden)
	}

	// B (the new creator) can transfer back to A.
	resp, _ = request(t, "PATCH", base+"/v1/groups/"+tgID, map[string]any{
		"createdBy": userA["id"],
	}, cookieB)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// --- Remove members / leave group ---
	// Fresh group: A is creator, B and Carol are members.
	resp, removeGroupBody := request(t, "POST", base+"/v1/groups",
		map[string]any{"name": "RemoveTest"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("%+v: resp.StatusCode = %v, want %v", removeGroupBody, resp.StatusCode, http.StatusCreated)
	}
	rgID := removeGroupBody["id"].(string)
	resp, _ = request(t, "POST", base+"/v1/groups/"+rgID+"/members",
		map[string]any{"email": "b@test.dev"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}
	resp, _ = request(t, "POST", base+"/v1/groups/"+rgID+"/members",
		map[string]any{"email": "c@test.dev"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// Creator cannot leave or be removed.
	resp, _ = request(t, "DELETE", base+"/v1/groups/"+rgID+"/members/"+userA["id"].(string), nil, cookieA)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// Non-creator cannot remove someone else.
	resp, _ = request(t, "DELETE", base+"/v1/groups/"+rgID+"/members/"+userB["id"].(string), nil, cookieC)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusForbidden)
	}

	// Carol leaves herself (zero balance) → 204; group drops to 2 members.
	resp, carolMe := request(t, "GET", base+"/v1/me", nil, cookieC)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	carolID := carolMe["id"].(string)
	resp, _ = request(t, "DELETE", base+"/v1/groups/"+rgID+"/members/"+carolID, nil, cookieC)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}

	// Carol can no longer access the group.
	resp, _ = request(t, "GET", base+"/v1/groups/"+rgID+"/balances", nil, cookieC)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusForbidden)
	}

	// Add an expense so B has a non-zero balance.
	resp, _ = request(t, "POST", base+"/v1/groups/"+rgID+"/expenses", map[string]any{
		"description": "Snack",
		"amountCents": 1000,
		"payerId":     userA["id"],
		"mode":        "equal",
		"splits": []map[string]any{
			{"userId": userA["id"]}, {"userId": userB["id"]},
		},
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// Creator cannot remove B while B has a non-zero balance - silently
	// writing off another member's debt is too high a blast radius.
	resp, _ = request(t, "DELETE", base+"/v1/groups/"+rgID+"/members/"+userB["id"].(string), nil, cookieA)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}

	// But B *can* leave themselves even with a non-zero balance - UI surfaces
	// a warning, the user owns the consequence.
	resp, _ = request(t, "DELETE", base+"/v1/groups/"+rgID+"/members/"+userB["id"].(string), nil, cookieB)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}

	// Re-add B and settle up so the rest of the lifecycle still has a target.
	resp, _ = request(t, "POST", base+"/v1/groups/"+rgID+"/members",
		map[string]any{"email": "b@test.dev"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// B settles their share → balance back to zero.
	resp, _ = request(t, "POST", base+"/v1/groups/"+rgID+"/settlements", map[string]any{
		"toUserId":    userA["id"],
		"amountCents": 500,
	}, cookieB)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// Now creator can remove B.
	resp, _ = request(t, "DELETE", base+"/v1/groups/"+rgID+"/members/"+userB["id"].(string), nil, cookieA)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNoContent)
	}

	// Removing a non-member → 404.
	resp, _ = request(t, "DELETE", base+"/v1/groups/"+rgID+"/members/"+userB["id"].(string), nil, cookieA)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusNotFound)
	}

	// Logout is client-side for stateless bearer tokens: dropping the token
	// (no credential) leaves /me unauthenticated. (Refresh-token revocation is
	// covered in token_auth_test.go.)
	resp, _ = request(t, "GET", base+"/v1/me", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusUnauthorized)
	}

	// /healthz always open
	resp, _ = request(t, "GET", base+"/healthz", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
}

// TestTransactionFeed exercises the merged /v1/groups/{id}/transactions endpoint:
// page size, ordering invariant (newest first), cursor continuation across
// multiple pages, no-overlap guarantee, and 403 for non-members.
func TestTransactionFeed(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: needs Docker/testcontainers")
	}
	ts := setup(t)
	base := ts.srv.URL

	userA, cookieA := registerUser(t, base, "feed-a@test.dev", "passwordpassword", "FeedA")
	userB, cookieB := registerUser(t, base, "feed-b@test.dev", "passwordpassword", "FeedB")

	resp, gBody := request(t, "POST", base+"/v1/groups",
		map[string]any{"name": "FeedTest"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}
	groupID := gBody["id"].(string)
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/members",
		map[string]any{"email": "feed-b@test.dev"}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// Seed: 60 expenses + 20 settlements with strictly increasing incurred_at /
	// settled_at, so the newest-first contract is verifiable. Interleave kinds
	// so the merged feed actually merges (not just concatenates).
	const expenseCount = 60
	const settlementCount = 20
	totalCount := expenseCount + settlementCount
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	expIdx, setIdx := 0, 0
	for i := range totalCount {
		at := t0.Add(time.Duration(i) * time.Minute)
		atStr := at.Format(time.RFC3339Nano)
		if (i%4 == 3) && setIdx < settlementCount {
			resp, _ := request(t, "POST", base+"/v1/groups/"+groupID+"/settlements", map[string]any{
				"toUserId":    userA["id"],
				"amountCents": 100 + i,
				"settledAt":   atStr,
			}, cookieB)
			if resp.StatusCode != http.StatusCreated {
				t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
			}
			setIdx++
			continue
		}
		if expIdx < expenseCount {
			resp, _ := request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
				"description": fmt.Sprintf("E%d", expIdx),
				"amountCents": 200 + i,
				"payerId":     userA["id"],
				"mode":        "equal",
				"incurredAt":  atStr,
				"splits": []map[string]any{
					{"userId": userA["id"]}, {"userId": userB["id"]},
				},
			}, cookieA)
			if resp.StatusCode != http.StatusCreated {
				t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
			}
			expIdx++
			continue
		}
		resp, _ := request(t, "POST", base+"/v1/groups/"+groupID+"/settlements", map[string]any{
			"toUserId":    userA["id"],
			"amountCents": 100 + i,
			"settledAt":   atStr,
		}, cookieB)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
		}
		setIdx++
	}
	if expIdx != expenseCount {
		t.Fatalf("expIdx = %v, want %v", expIdx, expenseCount)
	}
	if setIdx != settlementCount {
		t.Fatalf("setIdx = %v, want %v", setIdx, settlementCount)
	}

	// Page 1: default limit 50.
	collected := map[string]bool{}
	var lastAt string
	resp, p1 := request(t, "GET", base+"/v1/groups/"+groupID+"/transactions", nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	items1 := p1["items"].([]any)
	if len(items1) != 50 {
		t.Fatalf("len(items1) = %d, want %d", len(items1), 50)
	}
	if p1["nextCursor"] == nil {
		t.Fatalf(`p1["nextCursor"] = nil, want non-nil`)
	}
	for _, raw := range items1 {
		item := raw.(map[string]any)
		at := item["occurredAt"].(string)
		if lastAt != "" {
			if at > lastAt {
				t.Fatalf("items must be newest first; got %s after %s: at <= lastAt = false, want true", at, lastAt)
			}
		}
		lastAt = at
		key := item["kind"].(string) + ":"
		if e, ok := item["expense"].(map[string]any); ok {
			key += e["id"].(string)
		} else if s, ok := item["settlement"].(map[string]any); ok {
			key += s["id"].(string)
		}
		if collected[key] {
			t.Fatalf("duplicate item across pages: %s: collected[key] = true, want false", key)
		}
		collected[key] = true
	}

	// Page 2: cursor + limit 25.
	cursor := p1["nextCursor"].(string)
	resp, p2 := request(t, "GET", base+"/v1/groups/"+groupID+"/transactions?limit=25&cursor="+cursor, nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	items2 := p2["items"].([]any)
	if len(items2) != 25 {
		t.Fatalf("len(items2) = %d, want %d", len(items2), 25)
	}
	if p2["nextCursor"] == nil {
		t.Fatalf(`p2["nextCursor"] = nil, want non-nil`)
	}
	for _, raw := range items2 {
		item := raw.(map[string]any)
		at := item["occurredAt"].(string)
		if at > lastAt {
			t.Fatalf("page-2 items must continue strictly newest-first; got %s after %s: at <= lastAt = false, want true", at, lastAt)
		}
		lastAt = at
		key := item["kind"].(string) + ":"
		if e, ok := item["expense"].(map[string]any); ok {
			key += e["id"].(string)
		} else if s, ok := item["settlement"].(map[string]any); ok {
			key += s["id"].(string)
		}
		if collected[key] {
			t.Fatalf("duplicate item across pages: %s: collected[key] = true, want false", key)
		}
		collected[key] = true
	}

	// Page 3: drains the remaining 5 items, no next_cursor.
	cursor = p2["nextCursor"].(string)
	resp, p3 := request(t, "GET", base+"/v1/groups/"+groupID+"/transactions?limit=25&cursor="+cursor, nil, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
	items3 := p3["items"].([]any)
	if len(items3) != totalCount-50-25 {
		t.Fatalf("len(items3) = %d, want %d", len(items3), totalCount-50-25)
	}
	if p3["nextCursor"] != nil {
		t.Fatalf(`p3["nextCursor"] = %v, want nil`, p3["nextCursor"])
	}
	for _, raw := range items3 {
		item := raw.(map[string]any)
		at := item["occurredAt"].(string)
		if at > lastAt {
			t.Fatalf("at <= lastAt = false, want true")
		}
		lastAt = at
		key := item["kind"].(string) + ":"
		if e, ok := item["expense"].(map[string]any); ok {
			key += e["id"].(string)
		} else if s, ok := item["settlement"].(map[string]any); ok {
			key += s["id"].(string)
		}
		if collected[key] {
			t.Fatalf("duplicate item across pages: %s: collected[key] = true, want false", key)
		}
		collected[key] = true
	}
	if len(collected) != totalCount {
		t.Fatalf("len(collected) = %d, want %d", len(collected), totalCount)
	}

	// Authz: a non-member gets 403.
	_, cookieC := registerUser(t, base, "feed-c@test.dev", "passwordpassword", "FeedC")
	resp, _ = request(t, "GET", base+"/v1/groups/"+groupID+"/transactions", nil, cookieC)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusForbidden)
	}

	// Bad cursor → 400.
	resp, _ = request(t, "GET", base+"/v1/groups/"+groupID+"/transactions?cursor=not-a-real-cursor", nil, cookieA)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusBadRequest)
	}
}

// TestCurrencyLock verifies that default_currency can be changed freely on an
// empty group, but locks (409 currency_locked) once any expense or settlement
// exists. Same-value PATCHes always pass through.
func TestCurrencyLock(t *testing.T) {
	ts := setup(t)
	base := ts.srv.URL

	userA, cookieA := registerUser(t, base, "lock-a@test.dev", "passwordpassword", "Alice")
	_, cookieB := registerUser(t, base, "lock-b@test.dev", "passwordpassword", "Bob")
	_ = cookieB

	// Create the group with EUR.
	_, gBody := request(t, "POST", base+"/v1/groups",
		map[string]any{"name": "FX", "defaultCurrency": "EUR"}, cookieA)
	groupID := gBody["id"].(string)

	// Empty group: switching EUR → USD is allowed.
	resp, _ := request(t, "PATCH", base+"/v1/groups/"+groupID,
		map[string]any{"defaultCurrency": "USD"}, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// Add an expense that anchors the ledger to USD.
	resp, _ = request(t, "POST", base+"/v1/groups/"+groupID+"/expenses", map[string]any{
		"description": "Anchor",
		"amountCents": 1000,
		"payerId":     userA["id"],
		"mode":        "equal",
		"splits":      []map[string]any{{"userId": userA["id"]}},
	}, cookieA)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusCreated)
	}

	// Now switching USD → GBP must 409.
	resp, body := request(t, "PATCH", base+"/v1/groups/"+groupID,
		map[string]any{"defaultCurrency": "GBP"}, cookieA)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusConflict)
	}
	if body["code"] != "currency_locked" {
		t.Fatalf(`body["code"] = %v, want %v`, body["code"], "currency_locked")
	}

	// Same-value PATCH (no change) must still succeed.
	resp, _ = request(t, "PATCH", base+"/v1/groups/"+groupID,
		map[string]any{"defaultCurrency": "USD"}, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}

	// Renaming alongside still works (the lock only triggers on real changes).
	resp, _ = request(t, "PATCH", base+"/v1/groups/"+groupID,
		map[string]any{"name": "FX (renamed)"}, cookieA)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resp.StatusCode = %v, want %v", resp.StatusCode, http.StatusOK)
	}
}

func netMap(balBody map[string]any) map[string]float64 {
	out := map[string]float64{}
	for _, n := range balBody["net"].([]any) {
		m := n.(map[string]any)
		out[m["userId"].(string)] = m["netCents"].(float64)
	}
	return out
}
