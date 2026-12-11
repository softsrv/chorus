package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
	"github.com/softsrv/chorus/internal/email"
	internalhttp "github.com/softsrv/chorus/internal/http"
	"github.com/softsrv/chorus/internal/http/handlers"
	"github.com/softsrv/chorus/internal/http/middleware"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == migrateCommand {
		os.Exit(runMigrate(context.Background(), os.LookupEnv, os.Stdout)) //nolint:forbidigo // The migrate command's exit code is the deploy step's result.
	}

	cfg := mustLoadConfig()
	setupLogger(cfg.AppEnv, os.Stdout)
	ctx := context.Background()

	slog.LogAttrs(ctx, slog.LevelInfo, "starting", slog.String("env", cfg.AppEnv), slog.String("port", cfg.Port))

	// ── Database ──────────────────────────────────────────────────────────────
	if cfg.DBMinConns > cfg.DBMaxConns {
		slog.LogAttrs(ctx, slog.LevelError, "DB_MIN_CONNS must not exceed DB_MAX_CONNS",
			slog.Int("min", cfg.DBMinConns),
			slog.Int("max", cfg.DBMaxConns),
		)
		os.Exit(1) //nolint:forbidigo // Invalid connection limits prevent startup.
	}

	poolCfg, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "parse database url", slog.Any("error", err))
		os.Exit(1) //nolint:forbidigo // Invalid database configuration prevents startup.
	}
	poolCfg.MaxConns = int32(cfg.DBMaxConns)
	poolCfg.MinConns = int32(cfg.DBMinConns)
	poolCfg.MaxConnLifetime = time.Hour
	poolCfg.MaxConnIdleTime = 10 * time.Minute
	poolCfg.HealthCheckPeriod = time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "connect to database", slog.Any("error", err))
		os.Exit(1) //nolint:forbidigo // Database pool initialization failed before serving requests.
	}

	queries := db.New(pool)

	// ── Email ─────────────────────────────────────────────────────────────────
	mailer := email.NewSMTPMailer(
		cfg.SMTPHost, cfg.SMTPPort,
		cfg.SMTPUsername, cfg.SMTPPassword,
		cfg.SMTPFromEmail, cfg.SMTPFromName,
	)

	// ── Services ──────────────────────────────────────────────────────────────
	authSvc := app.NewAuthService(queries, pool, mailer, app.AuthServiceConfig{
		JWTSecret:      cfg.JWTSecret,
		AccessExpiry:   cfg.JWTAccessExpiry,
		RefreshExpiry:  cfg.RefreshTokenExpiry,
		BCryptCost:     cfg.BCryptCost,
		PasswordMinLen: cfg.PasswordMinLen,
		AppBaseURL:     cfg.AppBaseURL,
		AppName:        cfg.SMTPFromName,
	})
	userSvc := app.NewUserService(queries)
	householdSvc := app.NewHouseholdService(queries, pool)
	familySvc := app.NewFamilyService(queries, pool, cfg.BCryptCost)
	questSvc := app.NewQuestService(queries, pool)
	rewardSvc := app.NewRewardService(queries, pool)
	comboSvc := app.NewComboService(queries, pool)

	// Google sign-in is optional: it is enabled only when both the client id
	// and secret are set, and the app runs normally without them.
	var googleSignIn *app.GoogleSignIn
	if cfg.Google.Enabled {
		googleSignIn = app.NewGoogleSignIn(queries, authSvc, app.GoogleSignInConfig{
			ClientIDs: cfg.Google.ClientIDs,
		})
	}

	// Google Calendar is optional too: it needs Google configured and a
	// GOOGLE_TOKEN_KEY (standard base64 of 32 bytes) to encrypt stored tokens.
	// Without either the calendar status reports "unavailable".
	var googleCalendar *app.GoogleCalendar
	if cfg.Google.CalendarEnabled {
		cipher, err := app.NewTokenCipher(cfg.Google.TokenKeyBytes)
		if err != nil {
			slog.LogAttrs(ctx, slog.LevelError, "failed to initialize token cipher", slog.Any("error", err))
			os.Exit(1) //nolint:forbidigo // Calendar encryption configuration is unusable at startup.
		}
		googleCalendar = app.NewGoogleCalendar(queries, cipher, app.GoogleCalendarConfig{
			ClientID:     cfg.Google.ClientID,
			ClientSecret: cfg.Google.ClientSecret,
		})
	} else if cfg.Google.Enabled && cfg.Google.TokenKey == "" {
		slog.LogAttrs(ctx, slog.LevelWarn, "Google Calendar is disabled: GOOGLE_TOKEN_KEY is not set")
	}

	// The family calendar reads a household's chosen Google calendar; with
	// Google Calendar unavailable it reports "unavailable".
	familyCalendar := app.NewFamilyCalendar(queries, googleCalendar)

	// ── Background context (token cleanup + rate-limiter sweepers) ────────────
	// cleanupCtx is cancelled after the HTTP server drains, giving background
	// goroutines a clean signal to stop without racing active requests.
	cleanupCtx, stopCleanup := context.WithCancel(context.Background())

	// ── Router ────────────────────────────────────────────────────────────────
	handler := internalhttp.NewRouter(cleanupCtx, internalhttp.RouterConfig{
		Queries:           queries,
		Pool:              pool,
		AuthSvc:           authSvc,
		UserSvc:           userSvc,
		HouseholdSvc:      householdSvc,
		FamilySvc:         familySvc,
		QuestSvc:          questSvc,
		RewardSvc:         rewardSvc,
		ComboSvc:          comboSvc,
		FamilyCalendar:    familyCalendar,
		GoogleSignIn:      googleSignIn,
		GoogleCalendar:    googleCalendar,
		JWTSecret:         cfg.JWTSecret,
		Secure:            cfg.AppEnv == "production",
		TrustedProxyCount: cfg.TrustedProxyCount,
	})

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           handler,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
	}

	// ── Token cleanup background worker ───────────────────────────────────────
	go app.RunTokenCleanup(cleanupCtx, queries)

	// ── Quest expiry background worker ────────────────────────────────────────
	go app.RunQuestExpiry(cleanupCtx, questSvc)

	// ── Quest rollover background worker ──────────────────────────────────────
	// At each household's local midnight: end-of-day expiry, then the day's
	// quest schedules are assigned.
	go app.RunQuestRollover(cleanupCtx, queries, pool)

	// ── Graceful shutdown ─────────────────────────────────────────────────────
	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		slog.LogAttrs(cleanupCtx, slog.LevelInfo, "listening", slog.String("addr", srv.Addr))
		if listenErr := srv.ListenAndServe(); listenErr != nil && !errors.Is(listenErr, http.ErrServerClosed) {
			slog.LogAttrs(cleanupCtx, slog.LevelError, "listen", slog.Any("error", listenErr))
			os.Exit(1) //nolint:forbidigo // An unexpected listener failure leaves the process unable to serve.
		}
	}()

	<-sigCtx.Done()
	slog.LogAttrs(sigCtx, slog.LevelInfo, "shutdown signal received")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.LogAttrs(shutdownCtx, slog.LevelError, "graceful shutdown", slog.Any("error", err))
	}

	// Stop background goroutines (token cleanup, rate-limiter sweepers).
	stopCleanup()

	// Use what remains of the HTTP shutdown budget to drain email deliveries.
	if err := authSvc.Shutdown(shutdownCtx); err != nil {
		slog.LogAttrs(shutdownCtx, slog.LevelError, "auth email drain", slog.Any("error", err))
	}

	// A verification worker that outlasted the drain may still try to use the pool.
	pool.Close()
	slog.LogAttrs(sigCtx, slog.LevelInfo, "shutdown complete")
}

// ── Config ────────────────────────────────────────────────────────────────────

type GoogleConfig struct {
	ClientID        string
	IOSClientID     string
	AndroidClientID string
	ClientIDs       []string
	ClientSecret    string
	TokenKey        string
	TokenKeyBytes   []byte
	Enabled         bool
	CalendarEnabled bool
}

type config struct {
	AppEnv             string
	Port               string
	AppBaseURL         string
	DatabaseURL        string
	DBMaxConns         int
	DBMinConns         int
	TrustedProxyCount  int
	JWTSecret          string
	JWTAccessExpiry    time.Duration
	RefreshTokenExpiry time.Duration
	BCryptCost         int
	PasswordMinLen     int
	SMTPHost           string
	SMTPPort           string
	SMTPUsername       string
	SMTPPassword       string
	SMTPFromEmail      string
	SMTPFromName       string
	Google             GoogleConfig
}

func mustLoadConfig() config {
	getenv, err := withEnvFile(os.LookupEnv)
	if err != nil {
		slog.LogAttrs(context.Background(), slog.LevelError, "configuration error", slog.Any("error", err))
		os.Exit(1) //nolint:forbidigo // The process cannot start without its environment file.
	}
	cfg, err := loadConfig(getenv, slog.Default())
	if err != nil {
		slog.LogAttrs(context.Background(), slog.LevelError, "configuration error", slog.Any("error", err))
		os.Exit(1) //nolint:forbidigo // The process cannot start with invalid application configuration.
	}
	return cfg
}

func loadConfig(getenv func(string) string, logger *slog.Logger) (config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if logger == nil {
		logger = slog.Default()
	}

	getEnvOrDefault := func(key, def string) string {
		if v := getenv(key); v != "" {
			return v
		}
		return def
	}

	requireEnv := func(key string) (string, error) {
		v := getenv(key)
		if v == "" {
			return "", fmt.Errorf("required environment variable %s is not set", key)
		}
		return v, nil
	}

	appBaseURL, err := requireEnv("APP_BASE_URL")
	if err != nil {
		return config{}, err
	}
	databaseURL, err := requireEnv("DATABASE_URL")
	if err != nil {
		return config{}, err
	}
	jwtSecret, err := requireEnv("JWT_SECRET")
	if err != nil {
		return config{}, err
	}
	smtpHost, err := requireEnv("SMTP_HOST")
	if err != nil {
		return config{}, err
	}
	smtpPort, err := requireEnv("SMTP_PORT")
	if err != nil {
		return config{}, err
	}
	smtpFromEmail, err := requireEnv("SMTP_FROM_EMAIL")
	if err != nil {
		return config{}, err
	}

	if len(jwtSecret) < 32 {
		return config{}, errors.New("JWT_SECRET must be at least 32 bytes")
	}

	cfg := config{
		AppEnv:        getEnvOrDefault("APP_ENV", "development"),
		Port:          getEnvOrDefault("PORT", "8080"),
		AppBaseURL:    appBaseURL,
		DatabaseURL:   databaseURL,
		JWTSecret:     jwtSecret,
		SMTPHost:      smtpHost,
		SMTPPort:      smtpPort,
		SMTPUsername:  getenv("SMTP_USERNAME"),
		SMTPPassword:  getenv("SMTP_PASSWORD"),
		SMTPFromEmail: smtpFromEmail,
		SMTPFromName:  getEnvOrDefault("SMTP_FROM_NAME", "QuestParty"),
		Google: GoogleConfig{
			ClientID:        getEnvOrDefault("GOOGLE_CLIENT_ID", ""),
			IOSClientID:     getEnvOrDefault("GOOGLE_IOS_CLIENT_ID", ""),
			AndroidClientID: getEnvOrDefault("GOOGLE_ANDROID_CLIENT_ID", ""),
			ClientSecret:    getEnvOrDefault("GOOGLE_CLIENT_SECRET", ""),
			TokenKey:        getEnvOrDefault("GOOGLE_TOKEN_KEY", ""),
		},
	}

	if cfg.Google.ClientID != "" {
		cfg.Google.ClientIDs = []string{cfg.Google.ClientID}
		if cfg.Google.IOSClientID != "" {
			cfg.Google.ClientIDs = append(cfg.Google.ClientIDs, cfg.Google.IOSClientID)
		}
		if cfg.Google.AndroidClientID != "" {
			cfg.Google.ClientIDs = append(cfg.Google.ClientIDs, cfg.Google.AndroidClientID)
		}
	}

	hasID := cfg.Google.ClientID != ""
	hasSecret := cfg.Google.ClientSecret != ""
	if hasID && hasSecret {
		cfg.Google.Enabled = true
	} else if hasID || hasSecret {
		logger.LogAttrs(context.Background(), slog.LevelWarn, "Google sign-in is disabled: both GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET must be set")
	}

	if cfg.Google.TokenKey != "" {
		raw, err := base64.StdEncoding.DecodeString(cfg.Google.TokenKey)
		if err != nil || len(raw) != 32 {
			return config{}, errors.New("GOOGLE_TOKEN_KEY must be standard base64 of 32 bytes")
		}
		cfg.Google.TokenKeyBytes = raw
	}

	if cfg.Google.Enabled && len(cfg.Google.TokenKeyBytes) == 32 {
		cfg.Google.CalendarEnabled = true
	}

	cfg.DBMaxConns, err = strconv.Atoi(getEnvOrDefault("DB_MAX_CONNS", "25"))
	if err != nil {
		cfg.DBMaxConns = 25
	}

	cfg.DBMinConns, err = strconv.Atoi(getEnvOrDefault("DB_MIN_CONNS", "0"))
	if err != nil {
		cfg.DBMinConns = 0
	}

	cfg.TrustedProxyCount, err = strconv.Atoi(getEnvOrDefault("TRUSTED_PROXY_COUNT", "0"))
	if err != nil {
		cfg.TrustedProxyCount = 0
	}

	cfg.JWTAccessExpiry, err = time.ParseDuration(getEnvOrDefault("JWT_ACCESS_EXPIRY", "15m"))
	if err != nil || cfg.JWTAccessExpiry <= 0 {
		cfg.JWTAccessExpiry = 15 * time.Minute
	}

	cfg.RefreshTokenExpiry, err = time.ParseDuration(getEnvOrDefault("REFRESH_TOKEN_EXPIRY", "720h"))
	if err != nil {
		cfg.RefreshTokenExpiry = 720 * time.Hour
	}

	cfg.BCryptCost, err = strconv.Atoi(getEnvOrDefault("BCRYPT_COST", "12"))
	if err != nil || cfg.BCryptCost < 10 || cfg.BCryptCost > 15 {
		cfg.BCryptCost = 12
	}

	cfg.PasswordMinLen, err = strconv.Atoi(getenv("PASSWORD_MIN_LENGTH"))
	if err != nil || cfg.PasswordMinLen < app.PasswordMinBytesFloor {
		cfg.PasswordMinLen = app.PasswordMinBytesFloor
	}

	return cfg, nil
}

func setupLogger(env string, output io.Writer) {
	var handler slog.Handler
	if env == "production" {
		handler = slog.NewJSONHandler(output, &slog.HandlerOptions{Level: slog.LevelInfo})
	} else {
		handler = slog.NewTextHandler(output, &slog.HandlerOptions{Level: slog.LevelDebug})
	}
	slog.SetDefault(slog.New(middleware.RequestIDLogHandler(handler)))
}

// Compile-time checks.
var _ handlers.DBPinger = (*pgxpool.Pool)(nil)
var _ db.DBTX = (*pgxpool.Pool)(nil)
