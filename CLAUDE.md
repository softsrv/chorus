# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

QuestParty is a family chore and calendar app. This repo holds the backend JSON API that the future iOS/Android apps will use, plus a throwaway web test client.

The product was renamed from Chorus. User-facing text says QuestParty; infrastructure identifiers keep `chorus` (Go module path, Docker image, Cloud Run service and job, `chorus-env` secret, database names, JWT issuer, browser storage keys), so renaming them is a separate migration, not a find-and-replace.

## Commands

```bash
make dev              # Postgres + smtp4dev → migrate → CSS build → app container (air, detached); returns the terminal
make tailwind-watch   # Rebuild CSS on change (host); run separately while editing web client styles
make app              # Just the app container, foreground, hot reload (Ctrl-C stops it)
make run              # One-off app container without hot reload
make test             # Unit tests (-race)
make test-js          # Web client unit tests (runs node --test over every web/jstest/*.test.mjs; needs Node 22+)
make test-ci-scripts   # Needs Node 22+; verifies pinned yq in ./bin (sha256sum or shasum), downloads via curl if needed
make test-integration # Migrates chorus_test, runs round-trip test, then runs integration tests
make test-system      # Migrates chorus_test, builds the stylesheet (make tailwind; needs tailwindcss), runs system tests against the built binary
make test-system-image # Migrates chorus_test, builds chorus:systest, and tests the image (Linux-only: host networking)
make boundaries       # Boundary check (internal/archtest)
# File length: no hand-written Go file (production or test, any build tag) may exceed 1000 lines; generated files are skipped.
#   Owned by TestGoFilesStayUnderBar (internal/archtest/filelength_test.go), which runs under `go test ./...` (CI unit job), not `make boundaries`.
# JavaScript file length: tracked .js, .mjs, and .cjs files anywhere in the repo must be under 1,000 lines.
#   TestJSFilesStayUnderBar (internal/archtest/jsfilelength_test.go) runs in the same unit suite and skips exact paths marked linguist-generated or linguist-vendored in .gitattributes.
make secret-scan      # Pinned gitleaks full-history scan (--redact) against .gitleaks.toml
make check            # boundaries + fmt-check + lint + lint-fixtures + sqlc-check + mod-verify + vet + unit + web JS + offline CI script tests + integration + system tests (test-system) + govulncheck + secret-scan (the required CI checks)
make lint             # Pinned golangci-lint + production type-assertion guard
make lint-fixtures    # Prove the Go lint gate accepts checked code and rejects known violations
make vet / fmt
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

Go lint rejects discarded errors and unchecked type assertions in the default build context, including tests. It retains errcheck's upstream default function exclusions (including the `fmt` print family and buffer, builder, and hash writes). If a result is deliberately unused, put a specific `//nolint:errcheck // reason` on that statement; an unexplained, bare, or stale directive fails lint. Deferred transaction rollbacks use `rollbackTransaction` to report unexpected cleanup failures without replacing the operation's result.

`make lint` also rejects production `panic`, `os.Exit`, Google UUID `Must*`, and `log.Fatal*`/`log.Panic*` references in the linter's default build context (using its standard generated-code exclusions). Keep legitimate bootstrap and framework exceptions on the exact statement with `//nolint:forbidigo // reason`; unused directives fail lint. The separate assertion guard scans repository Go source across build tags, including generated Go and excluding tests, vendored code and non-package directories. It requires comma-ok assertions with a nonblank flag in every expression position; it does not prove that the named flag is used correctly. Type switches are allowed.

Test fixtures and configuration must use obviously fake values or be allowlisted in `.gitleaks.toml` on purpose.

Single test: `go test -tags integration -run TestAPI_EndToEnd ./internal/http/` (needs `TEST_DATABASE_URL` in the environment, e.g. `TEST_DATABASE_URL=postgres://chorus:chorus@localhost:5433/chorus_test?sslmode=disable`; the Makefile defaults it to that). Its host must be loopback (`localhost`, `127.0.0.1`, `::1`) or a local Unix-socket directory: Go test pools open through `internal/testnet.NewPool`/`PoolConfig`, which refuse any other TCP host with no opt-out and allow Unix sockets by design. The Make test targets' migration prerequisites (`migrate-test`, `migrate-roundtrip-test`) use the URL as given before Go runs, so they are not refused).

Tests are hermetic: in the internal/http and internal/app test binaries, internal/testnet.RefuseExternal makes http.DefaultTransport refuse non-loopback hosts; SMTP goes through the mailer's injectable dial (`email.SMTPMailer.WithDial`, passed `internal/testnet.DialContext` in tests, which refuses non-loopback hosts), and tests outside `internal/email` never build the real mailer (they use a fake), while `internal/email`'s own tests build it only as `NewSMTPMailer(...).WithDial(dial)`; `TestNoDirectDials` (`internal/archtest`) fails any Go file outside `systest/` and the approved seams (`internal/testnet/testnet.go`, `internal/email/mailer.go`) that uses a dial-capable `net`, `net/smtp` or `crypto/tls` identifier, forbidding by default (aliased and dot-imports included); database dials are covered the same way: Go test pools come from `internal/testnet.NewPool`/`PoolConfig` (pgx `DialFunc`/`LookupFunc` that refuse non-loopback TCP hosts with no opt-out; local Unix-socket DSNs are allowed by design), and the same guard fails any file outside `systest/` and the seams (`internal/testnet/pgx.go`, `cmd/app/main.go`, `cmd/app/migrate.go`) that references an identifier of any package of the pgx or golang-migrate modules (except `pgtype`) or of `database/sql` not on its closed allowed list (config-taking entry points, `iofs.New`, types and sentinels), so `pgx.Connect`, `ParseConfig`, `pgxpool.New`, `migrate.New`, migrate's `database.Open` and `sql.Open` are refused by default; the guard reads every `.go` file whatever its build tags or GOOS/GOARCH; `net/textproto` and `net/rpc` are not watched, and the guard does not cover http.Clients given their own Transport; and a new outbound client must take its endpoint from config and be pointed at an httptest fake (or a capture mailer) in tests. Every outbound call needs a time limit. `TestOutboundCallsHaveTimeouts` is a syntax-only guard: in scanned non-test Go files, it rejects package-qualified references (including import aliases) to `smtp.SendMail`, `smtp.Dial`, `net.Dial`, `tls.Dial`, `http.DefaultClient`, `http.Get`, `http.Head`, `http.Post`, and `http.PostForm`, plus `http.Client` and `net.Dialer` literals without a `Timeout` key. It does not verify runtime timeout values, connection deadlines, or injected clients, and does not cover other forms such as `net.DialTCP` or zero-value declarations. System tests (`systest`) exec the real binary (or Docker image) over loopback HTTP, real SMTP to an in-test capture server and real Postgres, with no external network and no Google. Both CI image jobs run `make test-system-image` and test the SHA-tagged image. The PR image job builds and tests alongside the required checks without publishing. On pushes to `main`, the image job waits for `ci` and publishes only after the image tests pass. Image mode is Linux-only (host networking).

Local stack (`docker-compose.yml`): the app runs in the `app` container (dev image `deploy/dev.Dockerfile`, Go + air, repo bind-mounted at `/src`) on http://localhost:8080 (compose fixes `PORT=8080` and publishes that port). The app reads the bind-mounted `.env` itself (`ENV_FILE=/src/.env`); compose has no `env_file`. It reaches `postgres` and `smtp4dev` by service name over the internal `backend` network; compose overrides `DATABASE_URL`/`SMTP_HOST`/`SMTP_PORT` for it, so `.env` keeps host-side values. Published to the host (127.0.0.1 only): Postgres on `:5433` (databases `chorus` and `chorus_test`, used by host-side migrate and integration tests) and the smtp4dev web UI at http://localhost:5080, where verification and reset emails land. smtp4dev's SMTP port is not published.

## CI deadlines

`TestCITimeLimits` checks workflow job deadlines and the required `ci` dependency-chain budget owned by [ADR 0004](docs/adr/0004-ci-and-image-pipeline.md#decision). It also checks literal downloader occurrences and Compose `up --wait` timeouts in workflows and tracked action manifests, Dockerfiles, Makefiles, and shell scripts. `make services-up` uses a 60-second readiness timeout. The source check does not resolve generated commands, executable selection through `PATH`, or ambient overrides; Docker Compose service healthchecks and Air's live-reload command are outside its scope.

## Go loop budgets

The existing `ci` Go unit step (`go test -race ./...`) runs `TestLoopsHaveABudget` on hand-written non-test Go under `cmd/` and `internal/`, across all build tags. It skips `internal/db`, generated files marked by Go's generated-code comment, `vendor`, `testdata`, and hidden or underscore-prefixed directories.

A `for` statement needs a fresh `i := 0` counter, `i <` a positive integer literal that fits in `int`, and `i++`, with no body writes, address-taking, closure capture of that counter, or `goto`. Alternatively, a service-lifetime `for {}` must directly reach a `select` without a `default`, whose receive on the enclosing function's unmodified, non-escaping `context.Context` parameter's `Done()` returns directly. Work and early returns may precede the select, but not `continue` or `break`; `goto` is forbidden anywhere in the loop body.

The only exception is `RolloverDueHouseholds`' keyset loop: it advances the cursor on full pages and exits on a short page, listing error, or cancellation. The exception is keyed by file, enclosing function and normalized loop fingerprint; an empty reason or anything other than exactly one otherwise-unbudgeted match fails. The guard does not cover `range` (including channel and function ranges), recursion, blocking work, JS or SQL, and does not prove termination or elapsed time.

## Numeric site ratchets

The Go unit step runs `TestGoNumericSites` on production source in `internal/app`, `internal/http`, and `internal/users` across build tags. It inventories numeric literals and decoded digit-bearing strings, except import paths and version-only API route patterns on the router's API mux. `internal/archtest/testdata/numeric_sites.jsonl` records each literal at its exact file, enclosing owner, and source anchor.

`TestBrowserNumericSites` recursively checks server-MIME JavaScript under `js/` in both embedded browser clients. It counts every physical line containing an ASCII digit, even in a comment, string, regex, or template. The only in-scope exclusion is `web/app/js/contract.gen.js`, independently checked by `TestAPIContractFresh`; HTML is outside scope. `web/testdata/numeric_sites.jsonl` keys entries by client, path, and whole trimmed line.

When changing a bound, reuse its owner first. For legitimate numeric sites, classify the exact site with a nonblank reason and the exact occurrence count; edit or remove the record when the source changes. Both tests reject unclassified, extra, or stale occurrences. A ledger entry does not waive the independent form, mirror, or Stars hint checks.

## Async failure owners

The existing `ci` Go unit step (`go test -race ./...`) runs both source guards. Waiting for work does not itself report a failure; the caller, a rejection handler, or a named observer must do that.

### Go goroutines

`TestGoStatementsHaveOwners` checks production Go in `cmd/`, `internal/`, and `web/`, including files for other build tags and platforms. It skips `_test.go`, generated `internal/db`, and non-package directories (hidden or underscore-prefixed directories, `testdata`, `vendor`, and `node_modules`).

For each new or changed `go` statement, update the registry in `internal/archtest/async_test.go`. A record must match exactly one launch by file, enclosing declaration and normalized statement. Name who logs or receives failures, or explain why the work cannot fail. The test rejects missing, blank, duplicate, ambiguous, and stale records; review verifies that the named observer is real. Cancellation and a `WaitGroup` manage lifetime, not failure reporting. A launcher wrapper such as `goSend` delegates failure ownership to its callbacks; the guard does not follow those callers.

Tests: `internal/http/middleware/main_test.go` has a `TestMain` that, after the package's tests pass, waits up to 2 s and fails the run (printing the stacks) if any goroutine is still alive other than the calling goroutine, the test runner's (`testing.(*M)`, `testing.(*T).Run`, `testing.runTests`) and `os/signal`'s receiver (`os/signal.signal_recv`, `os/signal.loop`). `TestLeakGuardExit` runs the package's own test binary to prove a leak fails the run with its stacks and a failed run keeps its own exit. It covers only that package.

### Browser promises

`TestClientJS_NoFloatingPromises` checks the embedded `js/*.js` modules. It recognizes direct identifier calls to named `async function` declarations in the same module and named imports (including `as` renames) from embedded sibling modules. It checks standalone call statements, including inside callback blocks, and concise arrows used as `onclick` values, `.onclick` assignments, or inline `.addEventListener` callbacks, whose returns the browser ignores.

Await inside an owning caller (for example, an `action` or `form` callback) or return the promise through an ordinary caller that forwards it. When deliberately detaching, end the chain with a rejection observer, such as `.catch((err) => showError(target, err))`. `void` and a success-only `.then` do not observe a rejection. The no-swallowed-errors guard separately checks covered no-op catch handlers. If a call must stay detached and already reports its own failures, an exception in `TestClientJS_NoFloatingPromises` must identify one exact live occurrence and explain who observes the rejection. There are no browser exceptions today.

This is a token check, not a JS parser or a browser-flow test. It does not resolve shadowed bindings, arbitrary aliases, named callback handoffs, higher-order or dynamic calls (including the shared `views` object), or general promise-producing expressions. It does not prove that a forwarding caller or handler ultimately reports the failure.

## Persisted failure cause and owner

The existing `ci` Go unit step runs `TestFailuresRecordCauseAndOwner`. It replays versioned up migrations in numeric order and requires `<flag>_cause` and `<flag>_owner` beside non-integer-counter columns named `broken`, `failed`, `failure`, `stopped`, or `errored`, or ending in `_broken`, `_failed`, `_stopped`, or `_errored`. It reports unsupported schema changes rather than guessing the final shape.

In `db/queries`, each `UPDATE`, explicit-column `INSERT … VALUES` row, or `ON CONFLICT DO UPDATE` arm that can set a tracked flag must supply both companions in that arm. The guard follows write targets in CTEs, rejects obviously empty values and unsupported writes to tracked tables, and reports `file:line`. A literal `false` resets a boolean flag without requiring a diagnosis. An insert may omit a tracked flag only when the final schema proves the omission is healthy (for example, a boolean `DEFAULT false`).

This is a source check, not a PostgreSQL execution test. It does not validate values bound at runtime, the meaning of a cause or owner, historical migration writes, ad hoc Go SQL, free-form status enums, or logging.

## Actors on SQL status changes

The existing `ci` Go unit step (`go test -race ./...`) runs `TestStateChangesNameTheirActor`. In the final schema built from versioned up migrations, `status`, `state`, and columns ending in `_status` or `_state` must have an exact same-table `<column>_by` companion. In `db/queries` and forward migrations, each direct, CTE-wrapped, or conflict `UPDATE` of a tracked column must assign its companion in the same target's `SET` list. Migration writes are checked against the schema at the time of the write. References in another write, comments, or predicates do not count; neither do obvious `NULL`, `DEFAULT`, or self-assignments. Unsupported write forms that may update tracked state (such as tuple assignments or `MERGE`) fail with a source location.

The sole exception is the historical cancellation in `db/migrations/000015_quest_sharing.up.sql:84–90` (the inner `UPDATE` starts at line 87). It predates `status_by` and cancels pending completions whose marker was already removed, so it does not invent a human actor. The exact normalized inner `UPDATE` and file must match one otherwise failing write, with a nonblank reason; line numbers are not part of the match.

This is a source convention, not a guarantee of actor identity or runtime parameter values. Initial inserts, deletes, lifecycle timestamps, failure flags, and SQL outside these files are not checked by this guard. Nullable actor columns and `ON DELETE SET NULL` remain allowed.

## Destructive up migrations

The CI Go unit job runs `TestNewUpMigrationsAreNotDestructive`. It reports the file and keyword line for covered destructive SQL, including writes under `WITH`, and requires approval for every top-level `DO` block because its body is opaque. To request an exception, add the exact migration path, full top-level statement and nonblank reason to `destructiveMigrationApprovals` in `internal/archtest/destructive_migrations_test.go`. Each approval must match exactly once and does not bypass the other schema archtests. Down migrations and stored function or trigger bodies are outside the guard.

## Structured Go logs

Use `slog.LogAttrs(ctx, level, "stable event name", slog.String("some_key", value))` with the operation context and typed, snake_case attributes. Use an explicit non-request context for startup and independent workers; detached work tied to a request can preserve its values with `context.WithoutCancel`. Keep error causes useful without putting credentials or payloads in logs. Pass the request context to `respond.JSON`, `respond.Error`, and `respond.ValidationError` so a failed response write can be correlated too.

The default logger emits JSON at Info and above in production, and text at Debug and above elsewhere. The HTTP request-ID middleware owns `X-Request-ID` and its context value. The configured log handler copies that value into the reserved root key `request_id`, even for grouped loggers. Do not set the root key yourself; unrelated work has no synthetic request ID.

`make lint` rejects covered raw prints and nonconforming `slog` calls in default-build production Go. `make lint-fixtures` exercises the same gate with positive and negative examples. This is a source check: it does not trace arbitrary wrappers or prove that the context is the right one or that a log is safe to disclose. See [ADR 0005](docs/adr/0005-structured-go-logs.md).

## Architecture

Architecture documentation is in [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md); architecture decisions are in [docs/adr/](docs/adr/).

```
cmd/app/main.go                 bootstrap only: config, pool, wiring, graceful shutdown; `app migrate` (cmd/app/migrate.go) applies migrations instead
internal/http/router.go         all routes + middleware chain + rate limits
internal/http/handlers/         JSON in/out; DTOs in dto.go; error→status mapping in json.go
internal/http/middleware/       auth (bearer), recover, rate limit, security headers, body limit, logging, request ID
internal/http/respond/          JSON response + error envelope (shared by handlers and middleware)
internal/app/                   services: business rules + authorization
internal/db/                    sqlc-generated, never edit by hand
db/migrations, db/queries       golang-migrate SQL (embedded for `app migrate`) + sqlc queries
web/static/                     web test client (index.html + vanilla JS modules), served at /dev/ outside production
web/app/                        family app: the designed web UI, served at / (the site)
docs/API.md                     API contract for client developers
```

### Allowed import directions

Allowed import directions are enforced by `make boundaries` and owned by `internal/archtest`:

- **Production rules (non-test files):**
  - `cmd/app` → `internal/*`, `db/migrations` (the embedded SQL)
  - `internal/http` → `handlers`, `middleware`, `respond`, `app`, `db`, `web`
  - `internal/http/handlers` → `app`, `db`, `middleware`, `respond`
  - `internal/http/middleware` → `auth`, `db`, `respond`
  - `internal/app` → `auth`, `db`, `email`, `users`
  - `internal/auth`, `internal/users`, `internal/email`, `internal/http/respond`, `internal/db`, `internal/testnet`, `db/migrations`, `web` → no chorus package imports
  - Nothing imports `cmd/app`
- **Test rules (`_test.go` files):**
  - Tests may import the package under test plus anything that package is allowed to import.
  - `internal/http` and `internal/http/handlers` tests may additionally import `internal/auth` (for token minting).
  - `internal/app`, `internal/http`, `internal/http/middleware` and `internal/email` tests may additionally import `internal/testnet` (to refuse outbound dials, or to open the test database pool); no production file may import it.
  - Tests may never import `cmd/app`.
  - `systest`: test-only, imports no chorus package, runs `cmd/app` as a built binary.
- **Web client rules:**
  - `web/static/js/*.js`, `web/app/js/*.js` and `web/jstest/*.mjs` imports must resolve within `web/` or be `node:`-prefixed Node builtins (for example `node:fs`); they may never import from `internal/` or `cmd/`.

### Rules that keep the API hardened

- **Authorization lives in the service layer.** Every household-scoped service method starts with `getHousehold` or `requireAdmin` (`internal/app/household_service.go`), and every household-scoped SQL query is scoped to its tenant: by `household_id`, or by the household's own `id` on the `households` table (`UpdateHousehold`, `DeleteHousehold`, which run only after service authorization). Non-members get `ErrNotFound`, never `ErrForbidden`, so IDs can't be probed. New household-scoped features must follow both rules. `TestIntegration_HouseholdIsolation` is the guard; extend it.
- **Handlers never expose sqlc models.** Map to the DTOs in `dto.go`.
- **Validation** goes in services via the `validator` helper (`internal/app/validate.go`) and returns `*app.ValidationError` (→ 422 with per-field messages). DB `CHECK` constraints back up the limits. Refuse invalid input with a 4xx, not a panic or forced process exit; return internal failures to the handler.
- **Unexpected errors** fall through `writeError` to a logged, generic 500. Never put `err.Error()` from internals in a response.
- **Request decoding** always goes through `decodeJSON` (strict: content type, unknown fields, single object).
- **Updates are PUT (full replacement).** Keeps nullable fields unambiguous.

### Auth design

- Bearer-only. The API ignores cookies, so there's no CSRF surface.
- Access token: HS256 JWT, 15 min, claims `sub` (user) + `sid` (session = refresh token row ID). `middleware.Authenticate` loads the user via `GetUserForSession`, which requires the session to be unrevoked and unexpired, so logout/revocation take effect immediately.
- Refresh token: 32 random bytes, SHA-256 hashed in the DB, 30 days, **not rotated**.
- Register never reveals whether an email exists (duplicate → 202 + "account exists" email). Login uses a dummy bcrypt compare for unknown emails.
- Email-verification and reset tokens are single-use, enforced with conditional `UPDATE … WHERE used_at IS NULL`.
- Password change revokes other sessions; reset revokes all. Account deletion re-checks the password.
- Lockout: 10 failed logins → locked 1 hour.

### Households

A household has exactly one login account, its administrator. Family members belong to the household as names and optional 4-digit PINs. Multi-login members and invites are retired. Household Delete and first-sign-in provisioning serialize on the users row lock, so a sign-in overlapping a delete still ends with a household.

### Middleware chain (outermost → innermost)

`RequestID → Logging → Recover → SecurityHeaders → BodyLimit(64 KiB) → mux`. `/api/` additionally gets `Cache-Control: no-store` and a 300 req/min per-IP limiter.

Cloud Run topology: `minScale=0`, `maxScale=2`, `cpu-throttling=true`.

All rate limiters are in memory per instance, so a client can get up to `maxScale` times the per-instance budget. Use shared limiter storage (Redis or Postgres) before relying on an exact service-wide limit or raising `maxScale`.

## Database

Migrations never run on app startup. Locally, run `make migrate-up`. In production the deploy runs them: the CI `deploy` job executes the Cloud Run job `chorus-migrate` (`deploy/migrate-job.yaml`), which runs the new image's `app migrate` (`cmd/app/migrate.go`, golang-migrate over the SQL embedded by `db/migrations/migrations.go`, up only), before it rolls out the service. The previous revision is still serving while it migrates, so every migration must work with the code already running. Expand before contract: add the new structure, roll out code that no longer needs the old structure, then contract in a later deploy. New readers of a new column must tolerate the NULL or default value left by the old revision. See [ADR 0007](docs/adr/0007-overlap-safe-migrations.md) for the structural CI check and what still needs review. After editing `db/queries/*.sql`, run `make sqlc-generate` (CI fails if `internal/db` is stale). Daily 03:00 job (`app.RunTokenCleanup`) purges stale tokens. Quest reads (`QuestService.List`/`Get`, `QuestScheduleService.Upcoming`) and `Accept` first catch their own household up (`internal/app/quest_catchup.go`): a due midnight pass runs, assigning scheduled quests, or holds past their household-local midnight return to the pool; with nothing due it is one indexed read. Word of the Day (`internal/app/word_of_the_day.go`) keeps one daily "just for" quest per picked kid (`household_quests.word_of_the_day`); the word is not stored but computed on read by the SQL function `word_of_the_day_id` (kid, birthday, word age, household-local date; the word age, when a grown-up set one, replaces the birthday's age; the 4-argument overload stays for the deploy overlap), so it adds no midnight work. The vocabulary lives in `vocabulary_words`, loaded by `000035_vocabulary_words`; add words with a new migration using the same `ON CONFLICT (word)` upsert. `app.RunQuestExpiry` and `app.RunQuestRollover` run at startup and then hourly on a bounded tick as the backstop for households nobody opens, so an idle server leaves the database idle (scale-to-zero friendly).

## Environment

Copy `.env.example` → `.env`. The app loads it itself with `github.com/joho/godotenv` (`cmd/app/envfile.go`): from `ENV_FILE` if set (must exist), else `./.env` if present; real environment variables always win over the file, and the process environment is not modified. Neither the Makefile nor docker compose reads `.env`; the Makefile defaults `DATABASE_URL`/`TEST_DATABASE_URL` to the local compose stack and takes overrides from the environment (`TEST_DATABASE_URL` must be loopback or a local Unix socket: the Go test pools refuse a remote host, but the Make targets' `migrate-test`/`migrate-roundtrip-test` prerequisites use it unchecked first). Required: `DATABASE_URL`, `JWT_SECRET` (≥32 bytes), `APP_BASE_URL`, `SMTP_*`. `APP_ENV=production` enables JSON logs, HSTS, serving the family app from the embedded copy (development serves `web/app` from disk), and turns off the web test client. Set `TRUSTED_PROXY_COUNT` when behind a reverse proxy, or rate limits key on the proxy's IP.

## Web test client

Served at http://localhost:8080/dev/ in development only; production (`APP_ENV=production`) does not serve it, so `/dev/` is a 404 there (`TestRouter_ProductionHasNoTestClient`, `TestSystem_ProductionServesOnlyTheFamilyApp`). Its own pathname routes are `/dev/account`, `/dev/verify-email`, `/dev/reset-password`, `/dev/forgot-password`; emailed links no longer reach it. `web/static/index.html` + `js/api.js` (token handling, auto-refresh) + `js/app.js` (the one script entry: boot, routing, household home) and the flat ES modules it imports: `state.js` (all mutable client state, reset by `boot()`), `dom.js`, `household.js`, and one module per section (`auth`, `quests`, `rewards`, `family`, `events`, `account`). Section modules never import `app.js`; `web/client_guards_test.go` checks the import graph. The repo-wide `TestJSFilesStayUnderBar` enforces the JavaScript file length limit here too. No framework, no build step beyond Tailwind/DaisyUI. Strict CSP (`script-src 'self'` plus `https://accounts.google.com/gsi/client`; `frame`/`connect`/`style-src` add `https://accounts.google.com/gsi/` only; still no inline script or style), so no inline `<script>`/`style=`. Insert API data with `textContent` only. It's a test harness, so keep it simple; it is not the product UI.

## Family app

`web/app/` is the polished, kid-friendly web UI and the site root, http://localhost:8080/ (a different single page from the test client; assets at `/css/`, `/js/`, `/fonts/`, `/icon.svg`, listed in `web.AppAssetPaths`; the old `/app/` redirects to `/`; hash-routed: `#/`, `#/signin`, `#/signup`, `#/forgot`, `#/verify`, `#/reset`, `#/home` member picker, `#/m/<memberId>` a member's page, `#/grownups/<tab>` approvals/family/quests/rewards/tools/settings, `#/grownups/family/<memberId>` one kid's grown-up page). `index.html` + `css/app.css` (hand-written, mobile first, no Tailwind) + `fonts/` (self-hosted Fredoka and Nunito, OFL) + flat ES modules in `js/`: `app.js` (entry: boot, session restore, router), `nav.js` (the one owner of the hash routes: `ROUTES`, `memberRoute`, `grownupsRoute`, `grownupsMemberRoute`; `web/app_guards_test.go` fails on a `#/` literal in any other module under `js/`, nested directories included: any file the server serves as JavaScript, `.js` or `.mjs`), `api.js` (refresh token in localStorage so a family tablet stays signed in), `store.js` (all state; PINs in memory only), `dom.js` (`h()` builds elements, text only), `ui.js` (sheets, PIN pad, toasts, confetti, avatars), `util.js` (pure helpers, tested by `web/jstest/app-util.test.mjs`), `worksheet.js` (pure math worksheet generator, tested by `web/jstest/worksheet.test.mjs`), and one module per view (`auth`, `home`, `member`, `grownups`, `grownups-member` for one kid's grown-up page: stars ±, Edit, a Remove that needs the kid's first name typed, and a stars-per-day chart drawn from `GET …/family-members/{id}/stars-per-day` with the pure helpers in `stars-chart.js`, and `tools` for the grown-ups' Educational tools tab: the Word of the Day settings, saved through the API, and a math worksheet that runs entirely in the browser and prints through a print-only `.print-root`). Nothing imports `app.js`. Same CSP rules as the test client; `web/app_guards_test.go` enforces them. Member avatars (buddy + color) default to a look derived from the member id; a member's pick is saved to their profile (`PUT …/family-members/{id}/avatar`, member or admin PIN) and returned as the member's `avatar`. The buddy and color sets live in `internal/app/avatar.go`; `web/app/js/util.js` imports them from the generated `contract.gen.js`. The profile is the only source: boot deletes the old per-device picks (`chorus.app.looks` in localStorage). Emailed links (`/verify-email?token=…`, `/reset-password?token=…`, `/forgot-password`) serve the family app's page; `app.js` moves the token into memory, replaces the URL with the hash route, and the views in `auth.js` spend it (`web/jstest/app-email-links.test.mjs`).

## Tech constraints

- Go stdlib first; propose libraries with rationale before adding.
- Parameterized SQL only (sqlc enforces this).
- bcrypt cost 12 (config clamps to 10–15); passwords 8–72 bytes.
- UUIDv7 via `github.com/google/uuid`.
- `go.mod` keeps `go 1.27` as the minimum and selects Go 1.27.5 via its `toolchain` directive. CI reads that directive, and both Docker builders use the same Go patch. Locally, use `GOTOOLCHAIN=auto` (the default) or install the pinned patch yourself if using `GOTOOLCHAIN=local`.
- CI uses a fixed Ubuntu release, full commit SHAs for remote workflow actions, and the exact Node patch in `.nvmrc` for the project's Node jobs. Dockerfile bases and Compose and workflow service images are pinned by digest. The architecture test checks the pins and keeps the Go and PostgreSQL copies in sync.
- Dependabot checks for Docker and Compose image updates weekly. When bumping Go, update `go.mod` and both builder image references together. When bumping PostgreSQL, copy the full Compose image reference into the integration, systest, and reusable image-build workflows; Dependabot does not update those workflow service images.
