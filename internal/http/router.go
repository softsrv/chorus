package http

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/softsrv/chorus/internal/app"
	"github.com/softsrv/chorus/internal/db"
	"github.com/softsrv/chorus/internal/http/handlers"
	"github.com/softsrv/chorus/internal/http/middleware"
	"github.com/softsrv/chorus/internal/http/respond"
	"github.com/softsrv/chorus/web"
)

// Pool is the database pool: pinged by the readiness check and used for the
// transactions the default services run. *pgxpool.Pool satisfies it.
type Pool interface {
	handlers.DBPinger
	Begin(ctx context.Context) (pgx.Tx, error)
}

// RouterConfig holds all dependencies required to build the router.
type RouterConfig struct {
	Queries           *db.Queries
	Pool              Pool
	AuthSvc           *app.AuthService
	UserSvc           *app.UserService
	HouseholdSvc      *app.HouseholdService
	FamilyCalendar    *app.FamilyCalendar       // nil = built from Queries + GoogleCalendar
	FamilySvc         *app.FamilyService        // nil = built from Queries
	QuestSvc          *app.QuestService         // nil = built from Queries
	RewardSvc         *app.RewardService        // nil = built from Queries
	ComboSvc          *app.ComboService         // nil = built from Queries + Pool
	QuestScheduleSvc  *app.QuestScheduleService // nil = built from Queries + Pool
	VacationSvc       *app.VacationService      // nil = built from Queries + Pool
	GoogleSignIn      *app.GoogleSignIn         // nil = Google sign-in disabled
	GoogleCalendar    *app.GoogleCalendar       // nil = Google Calendar unavailable
	JWTSecret         string
	Secure            bool // true in production
	TrustedProxyCount int
	PINRateLimit      int // requests per 10min window (0 = default 120)

	// RouteHook, when set, is called once per API route request, after the
	// handler returns, with the types it decoded and wrote. Tests set it.
	RouteHook func(RouteObservation)

	// routeTable is the table the API routes are checked against; nil = handlers.APIRoutes. Tests set it.
	routeTable []handlers.RouteTypes
}

// NewRouter builds and returns the main http.Handler with all routes and middleware.
// ctx controls the lifetime of background goroutines (rate-limiter sweepers); it
// should be cancelled during application shutdown after the HTTP server drains.
func NewRouter(ctx context.Context, cfg RouterConfig) http.Handler {
	api := newRouteRegistry(cfg.RouteHook)

	// ── Handlers ──────────────────────────────────────────────────────────────
	authH := handlers.NewAuthHandler(cfg.AuthSvc, cfg.TrustedProxyCount)
	meH := handlers.NewMeHandler(cfg.AuthSvc, cfg.UserSvc)
	householdH := handlers.NewHouseholdHandler(cfg.HouseholdSvc)
	familyCal := cfg.FamilyCalendar
	if familyCal == nil {
		// Same service main builds: it reports "unavailable" without Google.
		familyCal = app.NewFamilyCalendar(cfg.Queries, cfg.GoogleCalendar)
	}
	familyH := handlers.NewFamilyCalendarHandler(familyCal)
	familySvc := cfg.FamilySvc
	if familySvc == nil {
		familySvc = app.NewFamilyService(cfg.Queries, cfg.Pool, 12)
	}
	familyMemberH := handlers.NewFamilyMemberHandler(familySvc)
	questSvc := cfg.QuestSvc
	if questSvc == nil {
		questSvc = app.NewQuestService(cfg.Queries, cfg.Pool)
	}
	questH := handlers.NewQuestHandler(questSvc)
	wordOfTheDayH := handlers.NewWordOfTheDayHandler(questSvc)
	rewardSvc := cfg.RewardSvc
	if rewardSvc == nil {
		rewardSvc = app.NewRewardService(cfg.Queries, cfg.Pool)
	}
	rewardH := handlers.NewRewardHandler(rewardSvc)
	comboSvc := cfg.ComboSvc
	if comboSvc == nil {
		comboSvc = app.NewComboService(cfg.Queries, cfg.Pool)
	}
	comboH := handlers.NewComboHandler(comboSvc)
	questScheduleSvc := cfg.QuestScheduleSvc
	if questScheduleSvc == nil {
		questScheduleSvc = app.NewQuestScheduleService(cfg.Queries, cfg.Pool)
	}
	questScheduleH := handlers.NewQuestScheduleHandler(questScheduleSvc)
	vacationSvc := cfg.VacationSvc
	if vacationSvc == nil {
		vacationSvc = app.NewVacationService(cfg.Queries, cfg.Pool)
	}
	vacationH := handlers.NewVacationHandler(vacationSvc)
	googleH := handlers.NewGoogleHandler(cfg.GoogleSignIn, cfg.GoogleCalendar != nil, cfg.TrustedProxyCount, cfg.AuthSvc.PasswordMinLength())
	calendarH := handlers.NewGoogleCalendarHandler(cfg.GoogleCalendar)

	// ── Rate limiters ─────────────────────────────────────────────────────────
	// Each limiter spawns a sweep goroutine that exits when ctx is cancelled.
	// In-memory, so limits are per instance.
	ipKey := middleware.IPKeyFunc(cfg.TrustedProxyCount)
	userKey := middleware.UserKeyFunc(cfg.TrustedProxyCount)
	apiRL := middleware.NewRateLimiter(ctx, 300, time.Minute, ipKey)
	loginRL := middleware.NewRateLimiter(ctx, 10, 15*time.Minute, ipKey)
	registerRL := middleware.NewRateLimiter(ctx, 5, time.Hour, ipKey)
	refreshRL := middleware.NewRateLimiter(ctx, 30, time.Minute, ipKey)
	forgotRL := middleware.NewRateLimiter(ctx, 5, time.Hour, ipKey)
	resetRL := middleware.NewRateLimiter(ctx, 10, time.Hour, ipKey)
	verifyRL := middleware.NewRateLimiter(ctx, 10, time.Hour, ipKey)
	pinLimit := cfg.PINRateLimit
	if pinLimit <= 0 {
		pinLimit = 120
	}
	pinRL := middleware.NewRateLimiter(ctx, pinLimit, 10*time.Minute, userKey)
	// The points-history read also checks a PIN. Every wrong or missing PIN
	// on it (403) is charged to pinRL, the one budget of PIN guesses all
	// PIN-checking routes share, so it opens no second budget to guess
	// with. Its reads are limited by historyRL instead: the Quests tab reads
	// it on member selection, and a correct read must never spend the
	// budget member actions (accept, abandon, done) need.
	historyRL := middleware.NewRateLimiter(ctx, pinLimit, 10*time.Minute, userKey)
	// The two routes that spend a Google exchange (an ID-token check or a
	// code-for-token exchange) each get 30 per 15 minutes per IP, what the
	// removed redirect callbacks had. Connect is charged after sign-in and
	// verification, so anonymous traffic cannot spend a user's budget.
	googleSignInRL := middleware.NewRateLimiter(ctx, 30, 15*time.Minute, ipKey)
	calendarConnectRL := middleware.NewRateLimiter(ctx, 30, 15*time.Minute, ipKey)

	limit := func(rl *middleware.RateLimiter, h http.HandlerFunc) http.Handler { return rl.Middleware(h) }

	authMW := middleware.Authenticate(cfg.Queries, cfg.JWTSecret)
	// authed: signed in, email may be unverified. Only for account basics.
	authed := func(h http.HandlerFunc) http.Handler { return authMW(h) }
	// verified: signed in with a verified email. The default for everything.
	verified := func(h http.HandlerFunc) http.Handler { return authMW(middleware.RequireEmailVerified(h)) }

	// ── Auth (public) ─────────────────────────────────────────────────────────
	api.Handle("POST /api/v1/auth/register", limit(registerRL, authH.Register))
	api.Handle("POST /api/v1/auth/login", limit(loginRL, authH.Login))
	api.Handle("POST /api/v1/auth/refresh", limit(refreshRL, authH.Refresh))
	api.Handle("POST /api/v1/auth/verify-email", limit(verifyRL, authH.VerifyEmail))
	api.Handle("POST /api/v1/auth/forgot-password", limit(forgotRL, authH.ForgotPassword))
	api.Handle("POST /api/v1/auth/reset-password", limit(resetRL, authH.ResetPassword))
	api.Handle("POST /api/v1/auth/logout", authed(authH.Logout))

	// ── Google sign-in (public). When Google isn't configured, config reports
	// it off and POST /auth/google answers the JSON 404 without contacting
	// Google. One route for every app: web, iOS and Android post a Google ID
	// token.
	api.HandleFunc("GET /api/v1/auth/config", googleH.AuthConfig)
	api.Handle("POST /api/v1/auth/google", limit(googleSignInRL, googleH.GoogleSignIn))

	// ── Current user ──────────────────────────────────────────────────────────
	api.Handle("GET /api/v1/me", authed(meH.Get))
	api.Handle("DELETE /api/v1/me", authed(meH.Delete))
	api.Handle("POST /api/v1/me/resend-verification", authed(meH.ResendVerification))
	api.Handle("PUT /api/v1/me", verified(meH.Update))
	api.Handle("POST /api/v1/me/password", verified(meH.ChangePassword))
	api.Handle("GET /api/v1/me/sessions", verified(meH.ListSessions))
	api.Handle("DELETE /api/v1/me/sessions/{id}", verified(meH.RevokeSession))

	// ── Google Calendar connection. Status reports "unavailable" when Google
	// isn't configured; connect and disconnect then answer the JSON 404
	// without contacting Google. Connect exchanges a one-time server auth
	// code from Google SDK for tokens.
	api.Handle("GET /api/v1/me/google-calendar", verified(calendarH.Status))
	api.Handle("POST /api/v1/me/google-calendar/connect", authMW(middleware.RequireEmailVerified(limit(calendarConnectRL, calendarH.Connect))))
	api.Handle("DELETE /api/v1/me/google-calendar", verified(calendarH.Disconnect))
	api.Handle("GET /api/v1/me/google-calendar/calendars", verified(familyH.MyCalendars))

	// ── Households ────────────────────────────────────────────────────────────
	api.Handle("GET /api/v1/households", verified(householdH.List))
	api.Handle("POST /api/v1/households", verified(householdH.Create))
	api.Handle("GET /api/v1/households/{householdID}", verified(householdH.Get))
	api.Handle("PUT /api/v1/households/{householdID}", verified(householdH.Update))
	api.Handle("DELETE /api/v1/households/{householdID}", verified(householdH.Delete))

	// ── Family members & Admin PIN ───────────────────────────────────────────
	api.Handle("GET /api/v1/households/{householdID}/family-members", verified(familyMemberH.List))
	api.Handle("POST /api/v1/households/{householdID}/family-members", authMW(middleware.RequireEmailVerified(limit(pinRL, familyMemberH.Create))))
	// Birthdays are admin-only behind the admin PIN, so this read shares the
	// PIN limiter like /pin. The literal segment is more specific than
	// {memberID}, so the mux never reads "birthdays" as a member id.
	api.Handle("GET /api/v1/households/{householdID}/family-members/birthdays", authMW(middleware.RequireEmailVerified(limit(pinRL, familyMemberH.Birthdays))))
	api.Handle("GET /api/v1/households/{householdID}/family-members/{memberID}", verified(familyMemberH.Get))
	api.Handle("PUT /api/v1/households/{householdID}/family-members/{memberID}", authMW(middleware.RequireEmailVerified(limit(pinRL, familyMemberH.Rename))))
	api.Handle("DELETE /api/v1/households/{householdID}/family-members/{memberID}", authMW(middleware.RequireEmailVerified(limit(pinRL, familyMemberH.Delete))))
	api.Handle("PUT /api/v1/households/{householdID}/family-members/{memberID}/pin", authMW(middleware.RequireEmailVerified(limit(pinRL, familyMemberH.SetPin))))
	api.Handle("DELETE /api/v1/households/{householdID}/family-members/{memberID}/pin", authMW(middleware.RequireEmailVerified(limit(pinRL, familyMemberH.ClearPin))))
	api.Handle("PUT /api/v1/households/{householdID}/family-members/{memberID}/avatar", authMW(middleware.RequireEmailVerified(limit(pinRL, familyMemberH.SetAvatar))))
	api.Handle("PUT /api/v1/households/{householdID}/family-members/{memberID}/birthday", authMW(middleware.RequireEmailVerified(limit(pinRL, familyMemberH.SetBirthday))))
	api.Handle("PUT /api/v1/households/{householdID}/family-members/{memberID}/word-age", authMW(middleware.RequireEmailVerified(limit(pinRL, familyMemberH.SetWordAge))))
	api.Handle("POST /api/v1/households/{householdID}/family-members/{memberID}/verify", authMW(middleware.RequireEmailVerified(limit(pinRL, familyMemberH.Verify))))
	api.Handle("GET /api/v1/households/{householdID}/family-members/{memberID}/points-history", authMW(middleware.RequireEmailVerified(historyRL.Middleware(pinRL.FailuresOnly(http.HandlerFunc(familyMemberH.PointsHistory))))))
	api.Handle("POST /api/v1/households/{householdID}/family-members/{memberID}/points-adjustments", authMW(middleware.RequireEmailVerified(limit(pinRL, familyMemberH.AdjustPoints))))
	api.Handle("GET /api/v1/households/{householdID}/family-members/{memberID}/stars-per-day", authMW(middleware.RequireEmailVerified(limit(pinRL, familyMemberH.StarsPerDay))))
	api.Handle("GET /api/v1/households/{householdID}/admin-pin", verified(familyMemberH.AdminPinStatus))
	api.Handle("PUT /api/v1/households/{householdID}/admin-pin", authMW(middleware.RequireEmailVerified(limit(pinRL, familyMemberH.SetAdminPin))))
	api.Handle("DELETE /api/v1/households/{householdID}/admin-pin", authMW(middleware.RequireEmailVerified(limit(pinRL, familyMemberH.ClearAdminPin))))
	api.Handle("POST /api/v1/households/{householdID}/admin-pin/verify", authMW(middleware.RequireEmailVerified(limit(pinRL, familyMemberH.VerifyAdminPin))))

	// ── Quests ───────────────────────────────────────────────────────────────
	// Writes are admin-only and, once an admin PIN is set, need X-Admin-PIN;
	// they share the PIN rate limiter so the header can't be brute-forced.
	// The library is global and read-only: there is no route that writes it.
	api.Handle("GET /api/v1/quest-library", verified(questH.Library))
	api.Handle("GET /api/v1/households/{householdID}/quests", verified(questH.List))
	api.Handle("POST /api/v1/households/{householdID}/quests", authMW(middleware.RequireEmailVerified(limit(pinRL, questH.Create))))
	api.Handle("POST /api/v1/households/{householdID}/quests/from-library", authMW(middleware.RequireEmailVerified(limit(pinRL, questH.CopyFromLibrary))))
	// The literal "pending" segment is more specific than {questID}, so it
	// is never read as a quest id.
	api.Handle("GET /api/v1/households/{householdID}/quests/pending", authMW(middleware.RequireEmailVerified(limit(pinRL, questH.Pending))))
	api.Handle("GET /api/v1/households/{householdID}/quests/{questID}", verified(questH.Get))
	api.Handle("PUT /api/v1/households/{householdID}/quests/{questID}", authMW(middleware.RequireEmailVerified(limit(pinRL, questH.Update))))
	api.Handle("DELETE /api/v1/households/{householdID}/quests/{questID}", authMW(middleware.RequireEmailVerified(limit(pinRL, questH.Delete))))
	// Member actions carry the member's PIN, so they share the PIN limiter.
	api.Handle("POST /api/v1/households/{householdID}/quests/{questID}/accept", authMW(middleware.RequireEmailVerified(limit(pinRL, questH.Accept))))
	api.Handle("POST /api/v1/households/{householdID}/quests/{questID}/abandon", authMW(middleware.RequireEmailVerified(limit(pinRL, questH.Abandon))))
	api.Handle("POST /api/v1/households/{householdID}/quests/{questID}/done", authMW(middleware.RequireEmailVerified(limit(pinRL, questH.MarkDone))))
	api.Handle("POST /api/v1/households/{householdID}/quests/{questID}/share", authMW(middleware.RequireEmailVerified(limit(pinRL, questH.Share))))
	// Approval is per completion (one per mark-done), admin-only and, once an
	// admin PIN is set, needs X-Admin-PIN.
	api.Handle("POST /api/v1/households/{householdID}/quest-completions/{completionID}/approve", authMW(middleware.RequireEmailVerified(limit(pinRL, questH.Approve))))
	api.Handle("POST /api/v1/households/{householdID}/quest-completions/{completionID}/reject", authMW(middleware.RequireEmailVerified(limit(pinRL, questH.Reject))))
	// Word of the Day settings: admin-only, X-Admin-PIN once one is set, on
	// the PIN rate limiter, the read included (it checks the PIN too).
	api.Handle("GET /api/v1/households/{householdID}/word-of-the-day", authMW(middleware.RequireEmailVerified(limit(pinRL, wordOfTheDayH.Get))))
	api.Handle("PUT /api/v1/households/{householdID}/word-of-the-day", authMW(middleware.RequireEmailVerified(limit(pinRL, wordOfTheDayH.Put))))
	// Scheduled quests: admin-only, X-Admin-PIN once one is set, on the PIN
	// rate limiter, reads included (the list checks the PIN too).
	api.Handle("POST /api/v1/households/{householdID}/quest-schedules", authMW(middleware.RequireEmailVerified(limit(pinRL, questScheduleH.Create))))
	api.Handle("GET /api/v1/households/{householdID}/quest-schedules", authMW(middleware.RequireEmailVerified(limit(pinRL, questScheduleH.List))))
	api.Handle("DELETE /api/v1/households/{householdID}/quest-schedules/{scheduleID}", authMW(middleware.RequireEmailVerified(limit(pinRL, questScheduleH.Delete))))
	// Vacations: admin-only, X-Admin-PIN once one is set, on the PIN rate
	// limiter, reads included (the list checks the PIN too).
	api.Handle("POST /api/v1/households/{householdID}/vacations", authMW(middleware.RequireEmailVerified(limit(pinRL, vacationH.Create))))
	api.Handle("GET /api/v1/households/{householdID}/vacations", authMW(middleware.RequireEmailVerified(limit(pinRL, vacationH.List))))
	api.Handle("DELETE /api/v1/households/{householdID}/vacations/{vacationID}", authMW(middleware.RequireEmailVerified(limit(pinRL, vacationH.Delete))))
	// A member's upcoming quests: a plain household read like the quest list,
	// no PIN, so it is off the PIN limiter and never spends the action budget.
	api.Handle("GET /api/v1/households/{householdID}/family-members/{memberID}/upcoming-quests", verified(questScheduleH.Upcoming))

	// ── Rewards ───────────────────────────────────────────────────────────────
	// Same rules as quest writes: admin-only, X-Admin-PIN once one is set, on
	// the PIN rate limiter. The library is global and read-only. A member
	// redeems with their member_id and PIN (PIN rate limited like quest
	// actions); the request waits for the admin, whose pending list, approve
	// and reject sit behind the PIN limiter as quest approvals do. The
	// member's own pending list and reward history are PIN-checked reads like
	// points-history: their reads are limited by historyRL and only their PIN
	// failures charge pinRL.
	api.Handle("GET /api/v1/reward-library", verified(rewardH.Library))
	api.Handle("GET /api/v1/households/{householdID}/rewards", verified(rewardH.List))
	api.Handle("POST /api/v1/households/{householdID}/rewards", authMW(middleware.RequireEmailVerified(limit(pinRL, rewardH.Create))))
	api.Handle("POST /api/v1/households/{householdID}/rewards/from-library", authMW(middleware.RequireEmailVerified(limit(pinRL, rewardH.CopyFromLibrary))))
	api.Handle("GET /api/v1/households/{householdID}/rewards/{rewardID}", verified(rewardH.Get))
	api.Handle("PUT /api/v1/households/{householdID}/rewards/{rewardID}", authMW(middleware.RequireEmailVerified(limit(pinRL, rewardH.Update))))
	api.Handle("DELETE /api/v1/households/{householdID}/rewards/{rewardID}", authMW(middleware.RequireEmailVerified(limit(pinRL, rewardH.Delete))))
	api.Handle("POST /api/v1/households/{householdID}/rewards/{rewardID}/redeem", authMW(middleware.RequireEmailVerified(limit(pinRL, rewardH.Redeem))))
	api.Handle("GET /api/v1/households/{householdID}/family-members/{memberID}/reward-redemptions/pending", authMW(middleware.RequireEmailVerified(historyRL.Middleware(pinRL.FailuresOnly(http.HandlerFunc(rewardH.MemberPendingRedemptions))))))
	api.Handle("GET /api/v1/households/{householdID}/family-members/{memberID}/reward-history", authMW(middleware.RequireEmailVerified(historyRL.Middleware(pinRL.FailuresOnly(http.HandlerFunc(rewardH.RewardHistory))))))
	api.Handle("GET /api/v1/households/{householdID}/reward-redemptions/pending", authMW(middleware.RequireEmailVerified(limit(pinRL, rewardH.PendingRedemptions))))
	api.Handle("POST /api/v1/households/{householdID}/reward-redemptions/{redemptionID}/approve", authMW(middleware.RequireEmailVerified(limit(pinRL, rewardH.ApproveRedemption))))
	api.Handle("POST /api/v1/households/{householdID}/reward-redemptions/{redemptionID}/reject", authMW(middleware.RequireEmailVerified(limit(pinRL, rewardH.RejectRedemption))))

	// ── Combos ────────────────────────────────────────────────────────────────
	api.Handle("GET /api/v1/households/{householdID}/combos", verified(comboH.List))
	api.Handle("POST /api/v1/households/{householdID}/combos", authMW(middleware.RequireEmailVerified(limit(pinRL, comboH.Create))))
	api.Handle("GET /api/v1/households/{householdID}/combos/{comboID}", verified(comboH.Get))
	api.Handle("PUT /api/v1/households/{householdID}/combos/{comboID}", authMW(middleware.RequireEmailVerified(limit(pinRL, comboH.Update))))
	api.Handle("DELETE /api/v1/households/{householdID}/combos/{comboID}", authMW(middleware.RequireEmailVerified(limit(pinRL, comboH.Delete))))

	// ── Family calendar ────────────────────────────────────────────────────
	// Entries come from the household's chosen Google calendar. QuestParty has no
	// route that creates, moves or deletes an entry; its one change is an
	// entry's tags, written into the entry's Google title.
	api.Handle("GET /api/v1/households/{householdID}/calendar", verified(familyH.Status))
	api.Handle("PUT /api/v1/households/{householdID}/calendar", verified(familyH.Set))
	api.Handle("DELETE /api/v1/households/{householdID}/calendar", verified(familyH.Clear))
	api.Handle("GET /api/v1/households/{householdID}/events", verified(familyH.Events))
	api.Handle("PUT /api/v1/households/{householdID}/calendar/entries/{eventID}/tags", verified(familyH.SetTags))

	// The routes registered above must be exactly the table's rows.
	table := cfg.routeTable
	if table == nil {
		table = handlers.APIRoutes
	}
	api.mustMatch(table)

	// Unknown API paths get a JSON 404 rather than falling through to the web client.
	api.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		respond.Error(r.Context(), w, http.StatusNotFound, "not_found", "No such endpoint.")
	})

	// ── Top-level mux: API, health checks, the family app and the test client ─
	mux := http.NewServeMux()
	mux.Handle("/api/", noStore(apiRL.Middleware(api)))
	mux.HandleFunc("GET /health", handlers.HandleLiveness)
	mux.HandleFunc("GET /ready", handlers.HandleReadiness(cfg.Pool))

	// The family app is the site: a single page at the root with hash routing.
	// Emailed links land on real paths ({APP_BASE_URL}/verify-email?token=…,
	// /reset-password?token=…, /forgot-password) so native apps can claim
	// them as universal links; on the web they open the same page, which
	// reads the token and moves to a hash route. Its assets are served from
	// their own top-level paths; a catch-all "GET /" would overlap "/api/".
	appFS := web.App(!cfg.Secure)
	serveApp := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, appFS, "index.html")
	}
	for _, p := range []string{"/{$}", "/verify-email", "/reset-password", "/forgot-password"} {
		mux.HandleFunc("GET "+p, serveApp)
	}
	appFiles := http.FileServerFS(appFS)
	for _, p := range web.AppAssetPaths {
		mux.Handle("GET "+p, appFiles)
	}
	// The app used to live at /app/; send old bookmarks home (the browser
	// keeps the #/route across the redirect).
	toRoot := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/", http.StatusMovedPermanently)
	}
	mux.HandleFunc("GET /app", toRoot)
	mux.HandleFunc("GET /app/{$}", toRoot)

	// The web test client is a separate single page under /dev/; these are
	// the paths its views use. It is a development harness, so production
	// does not serve it (/dev/ is a 404 there).
	if !cfg.Secure {
		devFS := web.Static(true)
		serveDev := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFileFS(w, r, devFS, "index.html")
		}
		for _, p := range []string{"/dev/{$}", "/dev/verify-email", "/dev/reset-password", "/dev/forgot-password", "/dev/account"} {
			mux.HandleFunc("GET "+p, serveDev)
		}
		mux.Handle("GET /dev/", http.StripPrefix("/dev/", http.FileServerFS(devFS)))
	}

	// ── Global middleware chain (outermost first) ─────────────────────────────
	// Recover sits inside Logging so a recovered panic is logged as a 500.
	// BodyLimit is innermost so it wraps r.Body before any handler reads it.
	// API payloads are small JSON objects, so 64 KiB is generous.
	return middleware.RequestID(
		middleware.Logging(
			middleware.Recover(
				middleware.SecurityHeaders(cfg.Secure,
					middleware.BodyLimit(64<<10)(mux),
				),
			),
		),
	)
}

// noStore keeps API responses (which contain tokens and personal data) out of
// shared and browser caches.
func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}
