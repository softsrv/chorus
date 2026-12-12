# 0004. CI gates every change; images are pushed only after tests pass

## Status

accepted

## Context

To ensure system reliability, avoid regressions, and prevent broken deployments, code changes must be validated against comprehensive testing suites (unit, archtest boundaries, integration with real Postgres, JS tests, system tests, secret scanning, and vulnerability checks) before merging and releasing container images.

Deploying untested images or pushing container images prior to test completion risks shipping broken software to production.

## Decision

1. **Automated CI gating:**
   - GitHub Actions (`.github/workflows/ci.yml`) runs on every pull request and push to `main`.
   - CI executes the full verification suite against a live PostgreSQL service container: formatting checks (`make fmt-check`), module verification (`make mod-verify`), secret scanning with gitleaks (`make secret-scan`), sqlc staleness checks (`make sqlc-check`), migration round-trip tests, Go lint (`make lint`, including the production crash-primitive lint and the cross-build-tag assertion guard) and its positive and negative fixtures (`make lint-fixtures`), Go vet, import boundaries and architectural tests (`internal/archtest/`), race-enabled unit tests, JS tests (`make test-js`), offline CI script tests (`make test-ci-scripts`, run in the required `unit` job), integration tests, system tests (`make test-system`), and vulnerability checking (`make vulncheck`).
2. **Container image pipeline & post-test release:**
   - Container images are built from `Dockerfile` in the repository root.
   - The required `ci` status check passes only when `lint`, `go-lint`, `unit`, `integration`, and `systest` succeed. The report-only `main-review-policy` job is not part of this gate or the image pipeline.
   - Both image jobs call `.github/workflows/docker-image.yml`, which uses the same `make test-system-image` command as local runs. In CI it builds and loads the Linux/amd64 image with both registry tags and runs the container system tests against `trriplejay/chorus:sha-<commit>`.
   - On pull requests, `docker-build-only` builds and tests in parallel with the required checks, without logging in to Docker Hub or pushing an image.
   - On pushes to `main`, `docker-build-push` waits for `ci` to pass. Only after the image tests pass does it log in to Docker Hub and push `trriplejay/chorus:sha-<commit>` followed by `trriplejay/chorus:latest`.
3. **Toolchain environment (current configuration):**
   - `go.mod` retains the `go 1.27` minimum and selects `go1.27.5` for CI through the `toolchain` directive. Both Docker builders use the matching Go patch and pin the base image by digest.
   - The distroless runtime base and the Compose and workflow service images are likewise pinned by digest. Workflows use an explicit Ubuntu release label and full commit SHAs for remote actions. The project's Node jobs read the exact patch from `.nvmrc`.
   - The architecture test checks pinning and catches drift between the Go toolchain and the Docker builders, and between the Compose and workflow PostgreSQL images. Dependabot checks Docker and Compose images weekly; complete a Go bump in `go.mod` and both Dockerfiles, and a PostgreSQL bump in Compose and all three workflow services, before merging.
4. **Branch protection and review gates:**
   - `.github/CODEOWNERS` specifies code ownership.
   - Current settings (factual erratum): GitHub requires the `ci` status check on `main`.
   - GitHub review policy for `main`: 0 required approving reviews; code-owner review not required; no configured required reviewers.
   - QB's review and final check, and the person's decision to merge, are project process, not GitHub approval gates.

5. **Deadlines:**
   - Required `ci` gate budget: 30 minutes.
   - The budget counts the longest dependency chain of declared job limits through `ci`, including reusable callees. It does not count runner queues, approvals, or post-gate image publication and deployment.
   - Each runnable workflow job declares a timeout of 1–25 minutes. A local reusable-workflow caller has no timeout of its own; its callee jobs supply the limits.
   - Curl downloads declare a literal total timeout of 1–120 seconds and a literal connect timeout of 1–10 seconds, no greater than the total. The source guard accounts for literal curl, wget, and `YQ_CURL` occurrences in workflows and tracked action manifests, Dockerfiles, Makefiles, and shell scripts. Wget and unclassified occurrences are rejected, including in bindings.
   - `make services-up` sets a 60-second readiness timeout. In covered sources, Compose `up --wait` must set one literal `--wait-timeout` of 1–60 seconds on the same command.
   - The source guard excludes Docker Compose service healthchecks and Air's live-reload command. It does not resolve command names assembled at runtime, `PATH` resolution, ambient overrides, or generated code.

## Consequences

- Defective container images cannot be pushed to the registry.
- Pull requests validate both binary and containerized system tests before merge.
- High test coverage and strict security/boundary checks are continuously enforced on every change.

For undoing a deployed release, see [Rolling back](../../README.md#rolling-back).

## Enforced by

- `internal/archtest/ci_time_limits_test.go`: `TestCITimeLimits` checks workflow job limits, reusable callees, the required gate's dependency-chain budget, downloader deadlines, and Compose readiness waits.
- `internal/archtest/rollback_doc_test.go`: `TestRollbackDocDeclared` checks the rollback procedure against the production deploy declarations and approved command forms.
- `.github/workflows/ci.yml`: check jobs `lint`, `go-lint` (`Go lint` step, with a 10-minute timeout), `unit`, `integration`, `systest`; the `ci` gate job (required status check, passes only if every check job succeeds); `docker-build-push` (needs `ci`); `docker-build-only`
- `.github/workflows/ci.yml`: report-only job `main-review-policy` runs `.github/scripts/main-review-policy.mjs` to compare the documented approval count, code-owner review requirement, and whether required reviewers are configured with the active pull-request rules returned by GitHub's branch-rules API for `main`. It reports drift or an inability to verify those rules. It does not verify classic branch protection or required status checks, and its result does not gate merges or shipping.
- `.github/workflows/docker-image.yml`: `build` job, `Build and test Docker image` step
- `internal/archtest/ci_mappable_test.go`: `TestCIStepsMappable` checks every workflow (including local reusable callees) for plain commands or explicitly allowed SHA-pinned actions, and keeps the image build and test in one required, cache-free Make step before gated publication.
- `internal/archtest/ci_required_tools_test.go`: `TestCIRequiredTools` checks provisioning declarations for the tools listed in its policy (currently yq for `make test-ci-scripts`), not all CI dependencies.
- `internal/archtest/codeowners_test.go`: `TestCodeowners`
- `internal/archtest/doclinks_test.go`: `TestMarkdownLinksResolve` fails on any relative inline link in a git-tracked `.md` file, including one wrapped across lines (outside code spans and fenced blocks) whose target file or directory does not exist
- `internal/archtest/failure_cause_test.go`: `TestFailuresRecordCauseAndOwner` checks the final migrated failure-flag inventory and same-write cause/owner assignments in application SQL; it does not execute SQL or validate bound values.
- `internal/archtest/destructive_migrations_test.go`: `TestNewUpMigrationsAreNotDestructive` runs in the `unit` job and requires a reasoned, exact-statement approval for covered destructive up SQL and opaque `DO` blocks; other schema checks still apply.
- `Makefile`: `check`, `test-system-image`
