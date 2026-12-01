# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

Chorus is a family chore and calendar app. This repo holds the backend JSON API that the future iOS/Android apps will use, plus a throwaway web test client. It was bootstrapped from `../starter`.

## Commands

```bash
make dev              # Postgres + smtp4dev → migrate → CSS build → app container (air, detached); returns the terminal
make tailwind-watch   # Rebuild CSS on change (host); run separately while editing web client styles
make app              # Just the app container, foreground, hot reload (Ctrl-C stops it)
make run              # One-off app container without hot reload
make test             # Unit tests (-race)
make test-js          # Web client unit tests (runs node --test over every web/jstest/*.test.mjs; needs Node 22+)
make test-integration # Migrates chorus_test, runs round-trip test, then runs integration tests
make test-system      # Migrates chorus_test, builds the stylesheet (make tailwind; needs tailwindcss), runs system tests against the built binary
make test-system-image # Runs system tests against the built Docker image (Linux-only: host networking)
make boundaries       # Boundary check (internal/archtest)
make secret-scan      # Pinned gitleaks full-history scan (--redact) against .gitleaks.toml
make check            # boundaries + fmt-check + sqlc-check + mod-verify + vet + unit + JS (web JS unit) + integration + system tests (test-system) + govulncheck + secret-scan (what CI's `ci` job runs)
make vet / fmt / lint
make fmt-check | sqlc-check | mod-verify

# Database
make migrate-up | migrate-down | migrate-status
make migrate-roundtrip-test       # Round-trip (down -all then up) on chorus_test; every new migration needs a working .down.sql; TestIntegration_MigrationsRoundTrip (internal/app) checks each down restores the prior schema snapshot
make migrate-create NAME=<name>
make sqlc-generate                # Regenerate internal/db/ from db/queries/
make services-reset               # Wipe the local DB volume

# Docker
make prod             # Multi-stage, distroless, non-root image
```

Test fixtures and configuration must use obviously fake values or be allowlisted in `.gitleaks.toml` on purpose.

Single test: `go test -tags integration -run TestAPI_EndToEnd ./internal/http/` (needs `TEST_DATABASE_URL` in the environment, e.g. `TEST_DATABASE_URL=postgres://chorus:chorus@localhost:5433/chorus_test?sslmode=disable`; the Makefile defaults it to that).

Tests are hermetic: in the internal/http and internal/app test binaries, internal/testnet.RefuseExternal makes http.DefaultTransport refuse non-loopback hosts; it does not cover non-HTTP dials (SMTP, the database) or http.Clients given their own Transport; and a new outbound client must take its endpoint from config and be pointed at an httptest fake (or a capture mailer) in tests. System tests (`systest`) exec the real binary (or Docker image) over loopback HTTP, real SMTP to an in-test capture server and real Postgres, with no external network and no Google. CI runs system tests before any image build or push. Image mode is Linux-only (host networking).

Local stack (`docker-compose.yml`): the app runs in the `app` container (dev image `deploy/dev.Dockerfile`, Go + air, repo bind-mounted at `/src`) on http://localhost:8080 (compose fixes `PORT=8080` and publishes that port). The app reads the bind-mounted `.env` itself (`ENV_FILE=/src/.env`); compose has no `env_file`. It reaches `postgres` and `smtp4dev` by service name over the internal `backend` network; compose overrides `DATABASE_URL`/`SMTP_HOST`/`SMTP_PORT` for it, so `.env` keeps host-side values. Published to the host (127.0.0.1 only): Postgres on `:5433` (databases `chorus` and `chorus_test`, used by host-side migrate and integration tests) and the smtp4dev web UI at http://localhost:5080, where verification and reset emails land. smtp4dev's SMTP port is not published.

## Architecture

Architecture documentation is in [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md); architecture decisions are in [docs/adr/](docs/adr/).

```
cmd/app/main.go                 bootstrap only: config, pool, wiring, graceful shutdown
internal/http/router.go         all routes + middleware chain + rate limits
internal/http/handlers/         JSON in/out; DTOs in dto.go; error→status mapping in json.go
internal/http/middleware/       auth (bearer), recover, rate limit, security headers, body limit, logging, request ID
internal/http/respond/          JSON response + error envelope (shared by handlers and middleware)
internal/app/                   services: business rules + authorization
internal/db/                    sqlc-generated, never edit by hand
db/migrations, db/queries       golang-migrate SQL + sqlc queries
web/static/                     web test client (index.html + vanilla JS modules), served at /
web/app/                        family app: the designed web UI, served at /app/
docs/API.md                     API contract for client developers
```

### Allowed import directions

Allowed import directions are enforced by `make boundaries` and owned by `internal/archtest`:

- **Production rules (non-test files):**
  - `cmd/app` → `internal/*`
  - `internal/http` → `handlers`, `middleware`, `respond`, `app`, `db`, `web`
  - `internal/http/handlers` → `app`, `db`, `middleware`, `respond`
  - `internal/http/middleware` → `auth`, `db`, `respond`
  - `internal/app` → `auth`, `db`, `email`, `users`
  - `internal/auth`, `internal/users`, `internal/email`, `internal/http/respond`, `internal/db`, `internal/testnet`, `web` → no chorus package imports
  - Nothing imports `cmd/app`
- **Test rules (`_test.go` files):**
  - Tests may import the package under test plus anything that package is allowed to import.
  - `internal/http` and `internal/http/handlers` tests may additionally import `internal/auth` (for token minting).
  - `internal/app` and `internal/http` tests may additionally import `internal/testnet` (to refuse outbound dials); no production file may import it.
  - Tests may never import `cmd/app`.
  - `systest`: test-only, imports no chorus package, runs `cmd/app` as a built binary.
- **Web client rules:**
  - `web/static/js/*.js`, `web/app/js/*.js` and `web/jstest/*.mjs` imports must resolve within `web/` or be `node:`-prefixed Node builtins (for example `node:fs`); they may never import from `internal/` or `cmd/`.

### Rules that keep the API hardened

- **Authorization lives in the service layer.** Every household-scoped service method starts with `getHousehold` or `requireAdmin` (`internal/app/household_service.go`), and every chore/event SQL query also filters by `household_id`. Non-members get `ErrNotFound`, never `ErrForbidden`, so IDs can't be probed. New household-scoped features must follow both rules. `TestIntegration_HouseholdIsolation` is the guard; extend it.
- **Handlers never expose sqlc models.** Map to the DTOs in `dto.go`.
- **Validation** goes in services via the `validator` helper (`internal/app/validate.go`) and returns `*app.ValidationError` (→ 422 with per-field messages). DB `CHECK` constraints back up the limits.
- **Unexpected errors** fall through `writeError` to a logged, generic 500. Never put `err.Error()` from internals in a response.
- **Request decoding** always goes through `decodeJSON` (strict: content type, unknown fields, single object).
- **Updates are PUT (full replacement).** Keeps nullable fields unambiguous.

### Auth design

- Bearer-only. The API ignores cookies, so there's no CSRF surface.
- Access token: HS256 JWT, 15 min, claims `sub` (user) + `sid` (session = refresh token row ID). `middleware.Authenticate` loads the user via `GetUserForSession`, which requires the session to be unrevoked and unexpired, so logout/revocation take effect immediately.
- Refresh token: 32 random bytes, SHA-256 hashed in the DB, 30 days, **not rotated** (kept from starter).
- Register never reveals whether an email exists (duplicate → 202 + "account exists" email). Login uses a dummy bcrypt compare for unknown emails.
- Email-verification and reset tokens are single-use, enforced with conditional `UPDATE … WHERE used_at IS NULL`.
- Password change revokes other sessions; reset revokes all. Account deletion re-checks the password.
- Lockout: 10 failed logins → locked 1 hour.

### Households

A household has exactly one login account, its administrator. Family members belong to the household as names and optional 4-digit PINs. Multi-login members and invites are retired. Household Delete and first-sign-in provisioning serialize on the users row lock, so a sign-in overlapping a delete still ends with a household.

### Middleware chain (outermost → innermost)

`RequestID → Logging → Recover → SecurityHeaders → BodyLimit(64 KiB) → mux`. `/api/` additionally gets `Cache-Control: no-store` and a 300 req/min per-IP limiter. Rate limiters are in-memory, so they're per-instance; move to Redis/Postgres before running more than one replica.

## Database

Migrations run manually (`make migrate-up`), never on startup. Exception: `000027_household_vacations` needs a short no-overlap deploy (stop the old app, migrate, start the new app; see README "Migrations"). After editing `db/queries/*.sql`, run `make sqlc-generate` (CI fails if `internal/db` is stale). Daily 03:00 job (`app.RunTokenCleanup`) purges stale tokens. Quest reads (`QuestService.List`/`Get`, `QuestScheduleService.Upcoming`) and `Accept` first catch their own household up (`internal/app/quest_catchup.go`): a due midnight pass runs, or holds past their household-local midnight return to the pool; with nothing due it is one indexed read. `app.RunQuestExpiry` and `app.RunQuestRollover` run at startup and then hourly as the backstop for households nobody opens, so an idle server leaves the database idle (scale-to-zero friendly).

## Environment

Copy `.env.example` → `.env`. The app loads it itself with `github.com/joho/godotenv` (`cmd/app/envfile.go`): from `ENV_FILE` if set (must exist), else `./.env` if present; real environment variables always win over the file, and the process environment is not modified. Neither the Makefile nor docker compose reads `.env`; the Makefile defaults `DATABASE_URL`/`TEST_DATABASE_URL` to the local compose stack and takes overrides from the environment. Required: `DATABASE_URL`, `JWT_SECRET` (≥32 bytes), `APP_BASE_URL`, `SMTP_*`. `APP_ENV=production` enables JSON logs, HSTS, and serving web assets from the embedded copy (development serves `web/static` from disk). Set `TRUSTED_PROXY_COUNT` when behind a reverse proxy, or rate limits key on the proxy's IP.

## Web test client

`web/static/index.html` + `js/api.js` (token handling, auto-refresh) + `js/app.js` (the one script entry: boot, routing, household home) and the flat ES modules it imports: `state.js` (all mutable client state, reset by `boot()`), `dom.js`, `household.js`, and one module per section (`auth`, `quests`, `rewards`, `family`, `events`, `account`). Section modules never import `app.js`; `web/client_guards_test.go` checks the import graph and keeps each file under 1000 lines. No framework, no build step beyond Tailwind/DaisyUI. Strict CSP (`script-src 'self'` plus `https://accounts.google.com/gsi/client`; `frame`/`connect`/`style-src` add `https://accounts.google.com/gsi/` only; still no inline script or style), so no inline `<script>`/`style=`. Insert API data with `textContent` only. It's a test harness, so keep it simple; it is not the product UI.

## Family app

`web/app/` is the polished, kid-friendly web UI at http://localhost:8580/app/ (a different single page from the test client; hash-routed: `#/`, `#/signin`, `#/signup`, `#/forgot`, `#/home` member picker, `#/m/<memberId>` a member's page, `#/grownups/<tab>` approvals/family/quests/rewards/settings). `index.html` + `css/app.css` (hand-written, mobile first, no Tailwind) + `fonts/` (self-hosted Fredoka and Nunito, OFL) + flat ES modules in `js/`: `app.js` (entry: boot, session restore, router), `nav.js`, `api.js` (refresh token in localStorage so a family tablet stays signed in), `store.js` (all state; PINs in memory only), `dom.js` (`h()` builds elements, text only), `ui.js` (sheets, PIN pad, toasts, confetti, avatars), `util.js` (pure helpers, tested by `web/jstest/app-util.test.mjs`), and one module per view (`auth`, `home`, `member`, `grownups`). Nothing imports `app.js`. Same CSP rules as the test client; `web/app_guards_test.go` enforces them. Member avatars (buddy + color) are derived from the member id and can be changed per device (localStorage); the API has no avatar field. Emailed verify/reset links still land on the test client at `/`.

## Tech constraints

- Go stdlib first; propose libraries with rationale before adding.
- Parameterized SQL only (sqlc enforces this).
- bcrypt cost 12 (config clamps to 10–15); passwords 8–72 bytes.
- UUIDv7 via `github.com/google/uuid`.
- `go.mod` declares `go 1.27` (major/minor only) and pins no toolchain; stdlib fixes come from the newest 1.27.x that setup-go and the golang:1.27 image resolve.
