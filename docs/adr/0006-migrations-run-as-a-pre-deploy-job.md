# 0006. Production migrations run as a pre-deploy Cloud Run job

## Status

accepted (item 3 only superseded by [0007](0007-overlap-safe-migrations.md); supersedes the manual-migration rule of [0002](0002-sqlc-and-manual-migrations-with-down-steps.md); its sqlc and down-step rules stand)

## Context

[0002](0002-sqlc-and-manual-migrations-with-down-steps.md) had operators run `make migrate-up` against production before merging a change that needed a migration. Nothing checked that they did. The production database went live never migrated, and every request that touched a table failed with a 500, while `/ready` (which only pings the database) stayed green.

0002 rejected migrating on application startup for good reasons, and they still apply: every cold start and crash restart would contend for the schema, a failure would surface as a revision that never becomes ready rather than as a failed step, and nothing could pause for a no-overlap migration.

## Decision

1. The app binary has a `migrate` command (`app migrate`, `cmd/app/migrate.go`). It applies the up migrations embedded from `db/migrations` (`db/migrations/migrations.go`) with golang-migrate, the same library and version as the pinned CLI, so it shares the `schema_migrations` table and advisory lock with `make migrate-*`. It reads `DATABASE_URL` the way the server does (process environment over `ENV_FILE`). It never migrates down and never runs when the server starts.
2. The CI `deploy` job runs it as the Cloud Run job `chorus-migrate` (`deploy/migrate-job.yaml`): the image about to be deployed, the same `chorus-env` config, one task, no retries. It applies the job with `gcloud run jobs replace`, runs it with `gcloud run jobs execute --wait`, and replaces the service only if it succeeded.
3. Because the previous revision serves while the job runs, and Cloud Run briefly runs both revisions during rollout, every migration must work with the code already running (expand before contract). A migration that can't (a no-overlap migration such as `000027` or `000028`) is held with required reviewers on the `production` environment while the old app is stopped.

## Consequences

- A merge that needs a migration deploys it; nobody has to remember a manual step, and a new environment migrates itself on its first deploy.
- A failed migration fails the deploy before new code ships, with the old revision still serving and the error in the job's logs. golang-migrate leaves the failed version dirty; every later deploy stops until someone repairs the schema and runs `migrate force <version>`.
- The binary carries the migration SQL and golang-migrate's Postgres driver.
- The deployer service account needs permission to create, update and run Cloud Run jobs.

For a bad release that already deployed, see [Rolling back](../../README.md#rolling-back); `app migrate` never rolls the schema back.

## Enforced by

- `internal/archtest/rollback_doc_test.go`: `TestRollbackDocDeclared` checks that the rollback procedure stays linked and matches the production migration job and Makefile targets.
- `cmd/app/migrate_test.go`: the embedded set matches `db/migrations` and golang-migrate reads every file; configuration errors exit non-zero.
- `systest/migrate_test.go`: `TestSystem_MigrateCommand` runs the built binary (and, in the image jobs, the image) against an empty database: it reaches the latest version, a second run is a no-op, and the server works on the result.
- `.github/workflows/ci.yml`: the `deploy` job's `Migrate the database` step runs before `Deploy to Cloud Run`.
