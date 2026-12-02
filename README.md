# Chorus

Family chores and calendar. This repo is the backend: a JSON API for the upcoming iOS/Android apps, plus a small web client for exercising it.

Built on the softsrv starter: Go, Postgres (pgx + sqlc), golang-migrate, Tailwind/DaisyUI.

## Quick start

Requires Go, Docker, and the `migrate`, `sqlc`, and `tailwindcss` CLIs. The app runs in a container (`air` hot-reloads the bind-mounted source), so you don't need `air` installed locally.

```bash
cp .env.example .env
# set JWT_SECRET, e.g.: openssl rand -base64 48
make dev
```

The app reads `.env` itself (or the file named by `ENV_FILE`); real environment variables override it. The Makefile and docker compose don't load it: `make migrate-*` and the test targets default to the local compose databases, and take `DATABASE_URL`/`TEST_DATABASE_URL` from the environment to target anything else.

Then open http://localhost:8080. Register, then open the verification email in smtp4dev at http://localhost:5080. The right-hand panel logs every API request and response.

## What's here

- **Accounts:** register, email verification, login, refresh, logout, password reset/change, per-device sessions, account deletion
- **Households:** create, family members with optional PINs, admin PIN protection
- **Chores:** CRUD, assign to a member, due dates, complete/reopen, filters, pagination
- **Events:** CRUD, date-range queries for calendar views

The API contract is in [docs/API.md](docs/API.md). Architecture documentation is in [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) and architecture decisions are in [docs/adr/](docs/adr/). Development notes are in [CLAUDE.md](CLAUDE.md).

## Testing

```bash
make test               # unit tests
make test-integration   # against the chorus_test DB (docker compose creates it)
make migrate-roundtrip-test # round-trip migrations test (down -all then up)
make test-system        # system tests: build the stylesheet (needs tailwindcss), run the real app binary against Postgres and a capture SMTP server
make test-system-image  # same tests against the built Docker image (Linux-only: host networking)
make lint               # pinned golangci-lint with the repo's .golangci.yml
make check              # boundaries, fmt-check (gofmt check), lint, lint-fixtures, sqlc-check (sqlc staleness check), mod-verify (module verify), vet, unit, JS, integration, system tests, govulncheck and secret-scan (everything CI's check jobs run, gated by its `ci` job; the image workflows also run the system tests against the built image)
```

## Migrations

Each migration ships a `.down.sql` restoring the schema before it. `TestIntegration_MigrationsRoundTrip` (`make test-integration`) checks this per version and end to end. `make migrate-roundtrip-test` runs the CLI down -all/up. A schema change adds the new structure before removing the old so old and new code both keep running (expand before contract). An applied migration is never edited.

Exception, migration `000027_household_vacations` (vacation mode): its upgrade is a short no-overlap deploy, not run-migrations-before-upgrading. Stop the old app, run `make migrate-up`, then start the new app; roll back the same way (stop the new app, `make migrate-down`, start the old app). The old app does not know `quest_completions.streak_run_count`, which the new reject reads, so old and new binaries must not serve at the same time around this migration. Completions recorded before it keep `streak_run_count` NULL (legacy: a reject replays them as before vacations); nothing is backfilled. The `000027` down migration drops the vacation tables and the saved run counts, so take a backup first once the feature is in use.

Migration `000028_google_calendar_failure_metadata` also requires a no-overlap deploy: stop the old app, run `make migrate-up`, then start the new app. The new database constraint rejects the old app's writes that mark a connection broken without a cause and owner. To roll back, stop the new app, run `make migrate-down`, then start the old app. This removes the diagnosis fields but preserves the connections, credentials and broken flags.

## CI and images

GitHub Actions (`.github/workflows/ci.yml`) runs the full test suite and system tests against Postgres on pushes to `main` and on every pull request, as parallel jobs (`lint`, `go-lint`, `unit`, `integration`, `systest`) gated by a final `ci` job, which is the required status check. The PR image build runs alongside them; the `main` image build and push waits for `ci`. CI runs gitleaks via `make secret-scan` and `.gitleaks.toml` holds the dev/test allowlist. Fixtures and config must use obviously fake values or be added to `.gitleaks.toml` on purpose. Both image jobs (PR build-only and `main` build-push) run the system tests against the built image beside Postgres and a capture SMTP server. Passing merges to `main` push the tested image (`trriplejay/chorus:latest` and `trriplejay/chorus:sha-<commit>`) to Docker Hub only after they pass. The repo needs the secrets `DOCKER_USERNAME` and `DOCKER_PASSWORD` (a Docker Hub access token).

## Review

`.github/CODEOWNERS` names the owner of each path (today `@trriplejay` for everything). Every PR needs a passing `ci` and an approval from a CODEOWNER. A PR authored by the quarterback bot (`app/quarterback-ai-dev-environment`) must be approved by a named human CODEOWNER and is never merged by the bot; changes under `db/migrations/` and `.github/` always need that human review. This rule is enforced by GitHub branch protection on `main` (require code-owner review), a setting the tree cannot hold.
