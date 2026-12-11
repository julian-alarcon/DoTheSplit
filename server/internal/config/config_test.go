package config

import (
	"encoding/base64"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// setEnv sets a full, valid set of env vars for Load(). Any overrides passed
// in the map replace (or clear, when empty string) the defaults.
func setEnv(t *testing.T, overrides map[string]string) {
	t.Helper()
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	defaults := map[string]string{
		"DATABASE_DRIVER": "postgres",
		"DATABASE_URL":    "postgres://u:p@localhost/db?sslmode=disable",
		"EMAIL_ENC_KEY":   key,
		"EMAIL_HMAC_KEY":  key,
		"PASSWORD_PEPPER": key,
		"JWT_SIGNING_KEY": key,
	}
	maps.Copy(defaults, overrides)
	for k, v := range defaults {
		if v == "" {
			t.Setenv(k, "")
		} else {
			t.Setenv(k, v)
		}
	}
}

func TestLoadValid(t *testing.T) {
	setEnv(t, nil)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.HTTPAddr != ":8080" {
		t.Fatalf("cfg.HTTPAddr = %q, want %q", cfg.HTTPAddr, ":8080")
	}
	if cfg.CookieSecure {
		t.Fatalf("cfg.CookieSecure = true, want false")
	}
	if len(cfg.EmailEncKey) != 32 {
		t.Fatalf("len(cfg.EmailEncKey) = %d, want %d", len(cfg.EmailEncKey), 32)
	}
	if len(cfg.EmailHMACKey) != 32 {
		t.Fatalf("len(cfg.EmailHMACKey) = %d, want %d", len(cfg.EmailHMACKey), 32)
	}
	if len(cfg.PasswordPepper) != 32 {
		t.Fatalf("len(cfg.PasswordPepper) = %d, want %d", len(cfg.PasswordPepper), 32)
	}
	if len(cfg.JWTSigningKey) != 32 {
		t.Fatalf("len(cfg.JWTSigningKey) = %d, want %d", len(cfg.JWTSigningKey), 32)
	}
	if cfg.AccessTokenTTLMin != 15 {
		t.Fatalf("cfg.AccessTokenTTLMin = %v, want %v", cfg.AccessTokenTTLMin, 15)
	}
	if cfg.RefreshTokenTTLDay != 30 {
		t.Fatalf("cfg.RefreshTokenTTLDay = %v, want %v", cfg.RefreshTokenTTLDay, 30)
	}
	if cfg.AuthRateLimitPerMin != 10 {
		t.Fatalf("cfg.AuthRateLimitPerMin = %v, want %v", cfg.AuthRateLimitPerMin, 10)
	}
	if want := []string{"capacitor://localhost", "https://localhost"}; !reflect.DeepEqual(cfg.CapacitorOrigins, want) {
		t.Fatalf("cfg.CapacitorOrigins = %v, want %v", cfg.CapacitorOrigins, want)
	}
}

func TestLoadTrustedProxies(t *testing.T) {
	setEnv(t, nil)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.TrustedProxies) != 0 {
		t.Fatalf("cfg.TrustedProxies = %v, want empty", cfg.TrustedProxies)
	}

	setEnv(t, map[string]string{"TRUSTED_PROXIES": "10.0.0.0/8, 192.168.1.1 ,"})
	cfg, err = Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := []string{"10.0.0.0/8", "192.168.1.1"}; !reflect.DeepEqual(cfg.TrustedProxies, want) {
		t.Fatalf("cfg.TrustedProxies = %v, want %v", cfg.TrustedProxies, want)
	}
}

func TestLoadMissingDatabaseURL(t *testing.T) {
	// Postgres requires an explicit DATABASE_URL.
	setEnv(t, map[string]string{"DATABASE_DRIVER": "postgres", "DATABASE_URL": ""})
	_, err := Load()
	if err == nil {
		t.Fatalf("err: expected an error, got nil")
	}
}

func TestLoadMissingDriverErrors(t *testing.T) {
	// DATABASE_DRIVER is required: unset must fail loudly rather than defaulting.
	setEnv(t, map[string]string{"DATABASE_DRIVER": ""})
	_, err := Load()
	if err == nil {
		t.Fatalf("err: expected an error, got nil")
	}
	if got := err.Error(); !strings.Contains(got, "DATABASE_DRIVER") {
		t.Fatalf("err.Error() = %q, want it to contain %v", got, "DATABASE_DRIVER")
	}
}

func TestLoadSQLiteDefaultsURL(t *testing.T) {
	// With the driver explicitly sqlite and no DATABASE_URL, the URL defaults to
	// a local file.
	setEnv(t, map[string]string{"DATABASE_DRIVER": "sqlite", "DATABASE_URL": ""})
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.DatabaseDriver != "sqlite" {
		t.Fatalf("cfg.DatabaseDriver = %q, want %q", cfg.DatabaseDriver, "sqlite")
	}
	if cfg.DatabaseURL != "file:./dts.db" {
		t.Fatalf("cfg.DatabaseURL = %q, want %q", cfg.DatabaseURL, "file:./dts.db")
	}
}

func TestLoadPostgresRequiresExplicitDriver(t *testing.T) {
	setEnv(t, map[string]string{"DATABASE_DRIVER": "postgres"})
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.DatabaseDriver != "postgres" {
		t.Fatalf("cfg.DatabaseDriver = %q, want %q", cfg.DatabaseDriver, "postgres")
	}
}

func TestLoadMissingKey(t *testing.T) {
	setEnv(t, nil)
	t.Setenv("EMAIL_ENC_KEY", "")
	_, err := Load()
	if err == nil {
		t.Fatalf("err: expected an error, got nil")
	}
}

func TestLoadRejectsWrongSizedKey(t *testing.T) {
	setEnv(t, map[string]string{
		// 16 random bytes base64 -> decodes to 16 bytes, not 32.
		"EMAIL_ENC_KEY": base64.StdEncoding.EncodeToString(make([]byte, 16)),
	})
	_, err := Load()
	if err == nil {
		t.Fatalf("err: expected an error, got nil")
	}
}

func TestLoadRejectsNonBase64Key(t *testing.T) {
	setEnv(t, map[string]string{"PASSWORD_PEPPER": "not-base64!!"})
	_, err := Load()
	if err == nil {
		t.Fatalf("err: expected an error, got nil")
	}
}

// TestLoadReadsSecretFromFile covers the `*_FILE` Docker-secrets convention:
// when EMAIL_ENC_KEY_FILE points at a readable file, its contents replace the
// EMAIL_ENC_KEY env var (whose value is intentionally cleared here to prove
// the file path is what wins).
func TestLoadReadsSecretFromFile(t *testing.T) {
	setEnv(t, nil)
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "enc.key")
	keyB64 := base64.StdEncoding.EncodeToString(make([]byte, 32))
	if err := os.WriteFile(keyPath, []byte(keyB64+"\n"), 0o600); err != nil {
		t.Fatalf("os.WriteFile(keyPath, []byte(keyB64+\"\\n\"), 0o600): %v", err)
	}
	t.Setenv("EMAIL_ENC_KEY", "")
	t.Setenv("EMAIL_ENC_KEY_FILE", keyPath)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.EmailEncKey) != 32 {
		t.Fatalf("len(cfg.EmailEncKey) = %d, want %d", len(cfg.EmailEncKey), 32)
	}
}

// TestLoadFilePrefersOverEnv ensures that when both EMAIL_HMAC_KEY and
// EMAIL_HMAC_KEY_FILE are set, the file content wins (Docker secrets must
// override any inherited env var).
func TestLoadFilePrefersOverEnv(t *testing.T) {
	setEnv(t, nil)
	bad := base64.StdEncoding.EncodeToString(make([]byte, 16)) // not 32 bytes
	good := base64.StdEncoding.EncodeToString(make([]byte, 32))
	t.Setenv("EMAIL_HMAC_KEY", bad)
	dir := t.TempDir()
	p := filepath.Join(dir, "hmac.key")
	if err := os.WriteFile(p, []byte(good), 0o600); err != nil {
		t.Fatalf("os.WriteFile(p, []byte(good), 0o600): %v", err)
	}
	t.Setenv("EMAIL_HMAC_KEY_FILE", p)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.EmailHMACKey) != 32 {
		t.Fatalf("len(cfg.EmailHMACKey) = %d, want %d", len(cfg.EmailHMACKey), 32)
	}
}
