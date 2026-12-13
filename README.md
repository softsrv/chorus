# QuestParty

Family chores and calendar. This repo is the backend: a JSON API for the upcoming iOS/Android apps, plus a small web client for exercising it.

Built with Go, Postgres (pgx + sqlc), golang-migrate, Tailwind/DaisyUI.

## Quick start

Requires Go, Docker, and the `migrate`, `sqlc`, and `tailwindcss` CLIs. The app runs in a container (`air` hot-reloads the bind-mounted source), so you don't need `air` installed locally.

```bash
cp .env.example .env
# set JWT_SECRET, e.g.: openssl rand -base64 48
make dev
```

The app reads `.env` itself (or the file named by `ENV_FILE`); real environment variables override it. The Makefile and docker compose don't load it: `make migrate-*` and the test targets default to the local compose databases, and take `DATABASE_URL`/`TEST_DATABASE_URL` from the environment to target anything else. The Go integration tests' database pools accept only a loopback TCP host in `TEST_DATABASE_URL` (`localhost`, `127.0.0.1`, `::1`) or a local Unix-socket directory (allowed by design: a socket never leaves the machine); any other host is refused with an external-dial error and there is no opt-out. That refusal lives in the Go test process only: `make test-integration`, `make test-system` and `make test-system-image` first run `migrate-test` (and `test-integration` also `migrate-roundtrip-test`, which may reset the schema with `psql`), and those use `TEST_DATABASE_URL` as given, so a remote URL there is contacted before any Go test runs. Keep it local.

Then open http://localhost:8080 for the family app. Register, then open the verification email in smtp4dev at http://localhost:5080; its link opens the family app, which verifies the email and signs you in. The web test client is at http://localhost:8080/dev/ (development only; production does not serve it); its right-hand panel logs every API request and response.

## What's here

- **Accounts:** register, email verification, login, refresh, logout, password reset/change, per-device sessions, account deletion
- **Households:** create, family members with optional PINs, admin PIN protection
- **Quests:** the household's chores. Accept, abandon, share and complete, with approval, streaks, points and rewards; special event quests run for a date window
- **Calendar:** events are read from the household's Google calendar, the one a connected member picks (`GET /households/{id}/events`). QuestParty cannot create, move or delete events; tagging an event with family members updates its title in Google (`PUT /households/{id}/calendar/entries/{eventID}/tags`)

The API contract is in [docs/API.md](docs/API.md). Architecture documentation is in [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) and architecture decisions are in [docs/adr/](docs/adr/). Development notes are in [CLAUDE.md](CLAUDE.md).

## Testing

```bash
make test               # unit tests
make test-integration   # against the chorus_test DB (docker compose creates it)
make migrate-roundtrip-test # round-trip migrations test (down -all then up)
make test-system        # system tests: build the stylesheet (needs tailwindcss), run the real app binary against Postgres and a capture SMTP server
make test-system-image  # migrate the test DB, build chorus:systest, and test the image (Linux-only: host networking)
make lint               # pinned golangci-lint with the repo's .golangci.yml
make check              # boundaries, fmt-check (gofmt check), lint, lint-fixtures, sqlc-check (sqlc staleness check), mod-verify (module verify), vet, unit, web JS, CI script tests (make test-ci-scripts), integration, system tests, govulncheck and secret-scan (the required CI checks; the image workflows also test the built image)
```

`make test-ci-scripts` requires Node 22+ and uses the pinned Mike Farah yq in
`./bin` (not a yq on `PATH`). On Linux or macOS (amd64 or arm64), Make
verifies its SHA-256 on every run using `sha256sum` or `shasum`. If the binary
is missing or fails verification, Make uses `curl` to download it from GitHub.
Run the suite with the default `BIN_DIR`: the workflow policy test requires
that it use the checkout's own `./bin/yq`.

## Migrations

Each migration ships a `.down.sql` restoring the schema before it. `TestIntegration_MigrationsRoundTrip` (`make test-integration`) checks this per version and end to end. `make migrate-roundtrip-test` runs the CLI down -all/up. Expand before contract: add the new structure first, roll out code that no longer depends on the old structure, and contract only in a later deploy once the running revision no longer needs it. The deploy migrates while the previous revision is still serving, and Cloud Run briefly runs both revisions during rollout. Every migration must work with the code already running, and new readers of a new column must tolerate the NULL or default value left by the old revision. An applied migration is never edited. See [ADR 0007](docs/adr/0007-overlap-safe-migrations.md).

CI's `TestNewUpMigrationsAreNotDestructive` flags destructive statements and opaque `DO` blocks in up migrations; to request an exception, add the exact migration path, full statement and a nonblank reason to `destructiveMigrationApprovals` in `internal/archtest/destructive_migrations_test.go`. Approval clears only this guard: the schema archtests still reject `TRUNCATE`, `DROP SCHEMA`, `DROP MATERIALIZED VIEW` and `DO`. The guard does not inspect stored function or trigger bodies.

CI's `TestNewUpMigrationsAreOverlapSafe` flags migration statements that can break the running revision. To clear a finding, add the exact migration path, full statement and a nonblank reason to `overlapMigrationApprovals`. This structural check does not certify trigger behavior, function bodies, or compatibility of application readers. An approval clears the check, not the requirement to keep the running revision working.

Production migrates itself on deploy: the binary's `app migrate` command (`cmd/app/migrate.go`) applies the embedded `db/migrations` up files with golang-migrate, the same library as the pinned CLI, so it shares the `schema_migrations` table and advisory lock with `make migrate-*`. It only ever migrates up. **Dirty-version recovery:** If a migration fails part way, its version is left dirty and every later run (and deploy) stops until you repair the schema by hand and clear the mark with `migrate -path db/migrations -database "$DATABASE_URL" force <version>`. `force` only records a version; it does not undo SQL and must not be used to bypass a failed or refused down step.

In the applied migration `000027_household_vacations`, completions recorded before the migration keep `quest_completions.streak_run_count` NULL (legacy: a reject replays them as before vacations); nothing is backfilled. Its down migration drops the vacation tables and the saved run counts.

For an already deployed bad release, see [Rolling back](#rolling-back), including when to leave the schema in place.

## CI and images

The required `ci` check has a [dependency-chain budget in ADR 0004](docs/adr/0004-ci-and-image-pipeline.md#decision).

GitHub Actions (`.github/workflows/ci.yml`) runs the full test suite and system tests against Postgres on pushes to `main` and on every pull request, as parallel jobs (`lint`, `go-lint`, `unit`, `integration`, `systest`) gated by a final `ci` job, which is the required status check. The PR image build runs alongside them; the `main` image build and push waits for `ci`. CI runs gitleaks via `make secret-scan` and `.gitleaks.toml` holds the dev/test allowlist. Fixtures and config must use obviously fake values or be added to `.gitleaks.toml` on purpose. Both image jobs (PR build-only and `main` build-push) run `make test-system-image` to build the image and test `trriplejay/chorus:sha-<commit>` beside Postgres and a capture SMTP server. Only the `main` job logs in to Docker Hub and pushes the tested image (SHA tag first, then `trriplejay/chorus:latest`), and only after those tests pass. The repo needs the secrets `DOCKER_USERNAME` and `DOCKER_PASSWORD` (a Docker Hub access token).

The separate `main-review-policy` job runs on the same events. It compares the documented approval count, code-owner review requirement, and whether required reviewers are configured with the active pull-request rules returned by GitHub's branch-rules API for `main`. It reports drift or an inability to verify those rules. It does not verify classic branch protection or required status checks, and its result does not gate merges, image pushes, or deploys.

## Deploying (Cloud Run)

After `docker-build-push` succeeds on `main`, the `deploy` job in `ci.yml` deploys that exact image (`trriplejay/chorus:sha-<commit>`) to the Cloud Run service `chorus`. Cloud Run pulls it through the Artifact Registry remote repository `dockerhub` (`us-central1-docker.pkg.dev/softsrv-206519/dockerhub/trriplejay/chorus`), which proxies Docker Hub: a `docker.io` image reference resolves through `mirror.gcr.io`, which doesn't have a just-pushed tag. The repository (Docker format, remote mode, source Docker Hub, region `us-central1`) is created once by hand. It signs in to Docker Hub as `trriplejay` with a read-only Docker Hub access token stored in Secret Manager, so private images can be pulled too; the Artifact Registry service agent (`service-817212005133@gcp-sa-artifactregistry.iam.gserviceaccount.com`) needs Secret Manager Secret Accessor on that secret. It renders `deploy/migrate-job.yaml` and `deploy/service.yaml` with the image. It first applies the job with `gcloud run jobs replace` (which creates the Cloud Run job `chorus-migrate` on the first deploy) and runs it with `gcloud run jobs execute --wait`; the job runs the image's `app migrate` with the same `chorus-env` config, and if it fails the deploy stops with the old revision still serving. Then it applies the service with `gcloud run services replace`, which also creates the service on the first deploy. `deploy/service.yaml` and `deploy/migrate-job.yaml` hold the whole service and job config, so a console edit that isn't copied into them is lost on the next deploy. The job runs in the GitHub environment `production` and needs the secret `GCP_ACCOUNT_JSON` (the same deployer service-account key rowbot uses); that account needs to create, update and run Cloud Run jobs as well as services (for example `roles/run.developer`). It fails if either file contains a `__SET_ME__` value.

App config comes from one Secret Manager secret, `chorus-env`: a dotenv file (same keys as `.env.example`) that Cloud Run mounts at `/etc/chorus/chorus.env`. `ENV_FILE` points the app at that file, which it reads with godotenv at startup. Production needs at least `APP_BASE_URL`, `DATABASE_URL`, `JWT_SECRET`, `SMTP_HOST`, `SMTP_USERNAME`, `SMTP_PASSWORD` and `SMTP_FROM_EMAIL` in it, plus the optional `GOOGLE_*` keys. `deploy/service.yaml` sets only `ENV_FILE`, `APP_ENV`, `TRUSTED_PROXY_COUNT` and `SMTP_PORT` inline, and those override the same keys in the file. To change config, add a new version of `chorus-env` and redeploy the service. The runtime service account needs `roles/secretmanager.secretAccessor` on `chorus-env`. The startup probe is `/ready`, so a revision that can't reach the database never takes traffic.

Cloud Run topology: `minScale=0`, `maxScale=2`, `cpu-throttling=true`.

Rate limiters live in memory per instance, so a client can get up to `maxScale` times the per-instance budget. With CPU throttling, background sweeps may be delayed while the service is idle. Quest reads and Accept catch up on expiry and rollover for the household; stale-token cleanup may run late.

Production deploys run `chorus-migrate` before rollout, with the old revision still serving. There is no manual-stop path: every migration must be overlap-safe (see [Migrations](#migrations)). The GitHub `production` environment currently has no required reviewers configured; check GitHub's environment settings for the live configuration.

### Logs

The Cloud Run service `chorus` and the Cloud Run job `chorus-migrate` both run the same binary with `APP_ENV=production`, so each writes single-line JSON records to stdout (`setupLogger` in `cmd/app/main.go`, [ADR 0005](docs/adr/0005-structured-go-logs.md)). Cloud Run ships stdout and stderr to Cloud Logging in project `softsrv-206519` (region `us-central1`), where each JSON record lands in `jsonPayload`. The repo declares no log sink, bucket or IAM grant. Retention and read access are set in Google Cloud, not in this repo: look up retention on the Logs Storage page of Cloud Logging, and who can read the logs on the project's IAM page.

Read them in the Logs Explorer of that project with one of these filters, or run the same filter through `gcloud logging read '<filter>' --project <project>`:

Service `chorus`:

```
resource.type="cloud_run_revision" AND resource.labels.service_name="chorus"
```

Job `chorus-migrate`:

```
resource.type="cloud_run_job" AND resource.labels.job_name="chorus-migrate"
```

Filter by level with `jsonPayload.level="ERROR"`: the JSON handler writes `level` and `msg`, not `severity` and `message`. `jsonPayload.request_id` ties together the records of one request. Not everything is JSON: a configuration error before the logger is set up is plain text, so it arrives as `textPayload`. The service logs it through slog's default handler to stderr (`mustLoadConfig`, before `setupLogger`), and the job writes it to stdout as text (`runMigrate` in `cmd/app/migrate.go`). The filters above find both streams. Locally the logger writes text at Debug to the terminal.

A new Cloud Run service or job needs its own filter here, as a fenced block holding only that filter. `TestLogPlaceDeclared` checks this section against the deploy files and CI's region (`CLOUDSDK_RUN_REGION` in the `deploy` job of `ci.yml`, the one place the region is set).

### Rolling back

**Deployed bad release: shift traffic first.** With authorized access to the production project, open the Cloud Run service `chorus`. Use that project for the CLI and set `CLOUDSDK_RUN_REGION` to the value in the `deploy` job in [ci.yml](.github/workflows/ci.yml). Check the current traffic split in Cloud Run, list the revisions, and identify the immediately previous known-good revision from the rollout history. Record its image's `sha-<commit>` tag (match the image digest to the successful `main` deploy if needed); don't assume the next revision in the list was serving. Replace `<revision>` with that revision's name before running the traffic update:

```sh
gcloud run revisions list --service chorus
gcloud run services update-traffic chorus --to-revisions=<revision>=100
```

Verify in Cloud Run that the chosen revision receives all traffic, then smoke-test the production URL. The [ADR 0007](docs/adr/0007-overlap-safe-migrations.md) overlap guarantee applies only to the revision serving when the migration ran, not to arbitrary older revisions. If the immediately previous revision is not known good or is not compatible with the current schema, fix forward; do not stop the service. If the new schema can stay, the traffic shift is enough to restore service without changing the database. Treat the traffic pin as temporary: coordinate with anyone deploying to `main`, and check the traffic split after the next deploy rather than assuming it will preserve the pin.

**Redeploy the earlier SHA when needed.** Use the earlier image from the repository `us-central1-docker.pkg.dev/softsrv-206519/dockerhub/trriplejay/chorus` with tag `sha-<commit>`, not `latest`. If the bad release added no migrations and the database is clean at a version the earlier image contains, re-run the earlier successful `main` workflow's deploy job so it uses that run's original SHA. After the deploy, verify the revision's image and traffic in Cloud Run and smoke-test the production URL. If the deploy can't be re-run, use a revert through the normal `main` pipeline if safe, or fix forward; a revert produces a new SHA, not the earlier image.

The pre-deploy migration job `chorus-migrate` runs the selected image's `app migrate` before replacing the service. It only migrates up: if the database is at a version that the earlier image (or a revert build) doesn't embed, golang-migrate cannot find that version and the deploy fails before service replacement. Keep traffic on the known-good revision; if redeployment is necessary, roll the schema down safely before re-running the earlier deploy or merging a revert that removes migrations.

**Step the production schema down only if needed for redeployment.**

1. Coordinate so no deploy or other migration runs during the rollback. Verify that the known-good revision is serving all traffic. Check out the bad release's commit so the applied migration files are present. Set `DATABASE_URL` securely and verify it points to the production database used by `chorus-migrate`.
2. Run `make migrate-status` and record the current version. Choose the intended clean version from the migration files in the earlier image's source commit (or the proposed revert): it should match that build's latest migration so its pre-deploy job won't reapply a withdrawn change. Review the `.down.sql` for every step to that version. Some steps refuse depending on the rows present: `000015` refuses if a pending completion covers multiple members, and `000019` and `000020` refuse if admin and reward points awards exist, respectively. Other steps delete data: for example, `000027` drops the vacation tables and saved run counts. Do not run any step that would discard needed data, even with a backup. Confirm the revision serving traffic can still read and write correctly throughout the rollback and that the earlier build can use the final schema. If the rollback is unsafe, fix forward without stopping the service.
3. Before changing the schema, take a production backup and verify it is recoverable. This repository does not prescribe a production backup process. Do not proceed without a verified recoverable backup.
4. Before each step, use `make migrate-status` to confirm the expected clean version. Run `make migrate-down` once, then run `make migrate-status` again to verify that the database is clean at the expected previous version. Stop on any refusal, error, dirty status, or unexpected version: do not run another down step, redeploy, or force the version past the failure. If the database is dirty, use the separate dirty-version recovery in [Migrations](#migrations) to assess and repair the schema. Repeat only after a successful step with the expected clean status, stopping at the intended clean version. Only then redeploy the earlier SHA or merge the checked revert, and verify traffic and health as above.

**Failed pre-deploy migration: don't shift traffic.** The service was not replaced and the existing revision is still serving. Check the migration job logs and follow the dirty-version recovery in [Migrations](#migrations) if the version is dirty. That's schema repair, not rollback of a deployed release.

## Review

GitHub review policy for `main`: 0 required approving reviews; code-owner review not required; no configured required reviewers.

GitHub requires the `ci` status check on `main`. `.github/CODEOWNERS` names the owner of each path (today `@trriplejay` for everything). As project process, QB reviews the PR and runs the final check; a person decides whether to merge.
