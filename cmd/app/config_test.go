package main

import (
	"bytes"
	"encoding/base64"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/softsrv/chorus/internal/app"
)

func requiredEnv() map[string]string {
	return map[string]string{
		"APP_BASE_URL":    "http://localhost:8080",
		"DATABASE_URL":    "postgres://x",
		"JWT_SECRET":      strings.Repeat("s", 32),
		"SMTP_HOST":       "localhost",
		"SMTP_PORT":       "25",
		"SMTP_FROM_EMAIL": "no-reply@example.com",
	}
}

func load(t *testing.T, env map[string]string) (config, string, error) {
	t.Helper()
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	cfg, err := loadConfig(func(k string) string { return env[k] }, logger)
	return cfg, buf.String(), err
}

func TestLoadConfig_PasswordMinLength(t *testing.T) {
	for _, tc := range []struct {
		name, setting string
		want          int
	}{
		{"absent", "", app.PasswordMinBytesFloor},
		{"invalid", "not-a-number", app.PasswordMinBytesFloor},
		{"below floor", strconv.Itoa(app.PasswordMinBytesFloor - 1), app.PasswordMinBytesFloor},
		{"raised", "15", 15},
		{"above bcrypt maximum", "100", 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := requiredEnv()
			if tc.setting != "" {
				env["PASSWORD_MIN_LENGTH"] = tc.setting
			}
			cfg, _, err := load(t, env)
			if err != nil {
				t.Fatalf("loadConfig: %v", err)
			}
			if cfg.PasswordMinLen != tc.want {
				t.Errorf("password minimum = %d, want %d", cfg.PasswordMinLen, tc.want)
			}
		})
	}
}

func TestLoadConfig_GoogleUnsetIsDisabled(t *testing.T) {
	cfg, logs, err := load(t, requiredEnv())
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Google.Enabled {
		t.Fatal("Google enabled with no GOOGLE_* set")
	}
	if cfg.Google.CalendarEnabled {
		t.Fatal("Google Calendar enabled with no GOOGLE_* set")
	}
	if logs != "" {
		t.Fatalf("unexpected log output: %s", logs)
	}
}

func TestLoadConfig_GoogleOnlyOneOfIDSecretStaysDisabledAndWarns(t *testing.T) {
	for _, key := range []string{"GOOGLE_CLIENT_ID", "GOOGLE_CLIENT_SECRET"} {
		env := requiredEnv()
		env[key] = "x"
		cfg, logs, err := load(t, env)
		if err != nil {
			t.Fatalf("%s: loadConfig: %v", key, err)
		}
		if cfg.Google.Enabled {
			t.Fatalf("%s only: Google enabled", key)
		}
		if !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "GOOGLE_CLIENT_ID") {
			t.Fatalf("%s only: expected warning, got %q", key, logs)
		}
	}
}

func TestLoadConfig_GoogleBothSetIsEnabled(t *testing.T) {
	env := requiredEnv()
	env["GOOGLE_CLIENT_ID"] = "id"
	env["GOOGLE_CLIENT_SECRET"] = "secret"
	cfg, logs, err := load(t, env)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if !cfg.Google.Enabled || cfg.Google.ClientID != "id" || cfg.Google.ClientSecret != "secret" {
		t.Fatalf("unexpected Google config: %+v", cfg.Google)
	}
	if logs != "" {
		t.Fatalf("unexpected log output: %s", logs)
	}
}

func TestLoadConfig_GoogleAudienceList(t *testing.T) {
	cases := []struct {
		name         string
		ios, android string
		want         []string
	}{
		{"neither", "", "", []string{"web-id"}},
		{"ios only", "ios-id", "", []string{"web-id", "ios-id"}},
		{"android only", "", "android-id", []string{"web-id", "android-id"}},
		{"both", "ios-id", "android-id", []string{"web-id", "ios-id", "android-id"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := requiredEnv()
			env["GOOGLE_CLIENT_ID"] = "web-id"
			env["GOOGLE_CLIENT_SECRET"] = "secret"
			env["GOOGLE_IOS_CLIENT_ID"] = tc.ios
			env["GOOGLE_ANDROID_CLIENT_ID"] = tc.android
			cfg, logs, err := load(t, env)
			if err != nil {
				t.Fatalf("loadConfig: %v", err)
			}
			if strings.Join(cfg.Google.ClientIDs, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("audiences = %v, want %v", cfg.Google.ClientIDs, tc.want)
			}
			if logs != "" {
				t.Fatalf("unexpected log output: %s", logs)
			}
		})
	}
}

func TestLoadConfig_RequiredVarsStillRequired(t *testing.T) {
	env := requiredEnv()
	delete(env, "SMTP_HOST")
	if _, _, err := load(t, env); err == nil {
		t.Fatal("expected error for missing SMTP_HOST")
	}
	env = requiredEnv()
	env["JWT_SECRET"] = "short"
	if _, _, err := load(t, env); err == nil {
		t.Fatal("expected error for short JWT_SECRET")
	}
}

func TestLoadConfig_GoogleTokenKeyValidation(t *testing.T) {
	// Wrong decoded length (16 bytes base64)
	env := requiredEnv()
	env["GOOGLE_TOKEN_KEY"] = base64.StdEncoding.EncodeToString(make([]byte, 16))
	if _, _, err := load(t, env); err == nil || !strings.Contains(err.Error(), "GOOGLE_TOKEN_KEY must be standard base64 of 32 bytes") {
		t.Fatalf("expected 32-byte error for 16-byte key, got %v", err)
	}

	// Undecodable base64
	env = requiredEnv()
	env["GOOGLE_TOKEN_KEY"] = "not base64!!"
	if _, _, err := load(t, env); err == nil || !strings.Contains(err.Error(), "GOOGLE_TOKEN_KEY must be standard base64 of 32 bytes") {
		t.Fatalf("expected base64 error for invalid key, got %v", err)
	}

	// Valid 32-byte key with id + secret -> CalendarEnabled true
	env = requiredEnv()
	key32 := base64.StdEncoding.EncodeToString([]byte("01234567890123456789012345678901"))
	env["GOOGLE_CLIENT_ID"] = "id"
	env["GOOGLE_CLIENT_SECRET"] = "secret"
	env["GOOGLE_TOKEN_KEY"] = key32
	cfg, logs, err := load(t, env)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if !cfg.Google.CalendarEnabled {
		t.Fatal("expected Google.CalendarEnabled to be true")
	}
	if len(cfg.Google.TokenKeyBytes) != 32 {
		t.Fatalf("expected 32 TokenKeyBytes, got %d", len(cfg.Google.TokenKeyBytes))
	}
	if logs != "" {
		t.Fatalf("unexpected log output: %s", logs)
	}

	// Valid 32-byte key without id / secret -> CalendarDisabled, no error
	env = requiredEnv()
	env["GOOGLE_TOKEN_KEY"] = key32
	cfg, logs, err = load(t, env)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Google.CalendarEnabled {
		t.Fatal("expected Google.CalendarEnabled to be false when client id/secret unset")
	}
	if len(cfg.Google.TokenKeyBytes) != 32 {
		t.Fatalf("expected 32 TokenKeyBytes, got %d", len(cfg.Google.TokenKeyBytes))
	}
	if logs != "" {
		t.Fatalf("unexpected log output: %s", logs)
	}
}
