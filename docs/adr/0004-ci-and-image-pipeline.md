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
   - Pull requests trigger `docker-build-only` via `.github/workflows/docker-image.yml`, building the image and executing system tests against the containerized application through `make test-system-image` (plain `docker build`, then `SYSTEST_IMAGE=<tag> go test -tags systest`; no `docker/*` action, so the same command runs locally and in CI; `push: false` means nothing is pushed), ensuring the image build and runtime entrypoint succeed without pushing artifacts.
   - Pushes to `main` trigger `docker-build-push`, which builds the image and runs the container system tests against it through the same `make test-system-image` command, then logs in with the plain `docker login --password-stdin` and pushes `trriplejay/chorus:sha-<commit>` and `trriplejay/chorus:latest` to Docker Hub only after all tests pass.
3. **Toolchain environment:**
   - The Go toolchain in `go.mod` declares `go 1.27` with no toolchain pin line.
   - The container image builds on `golang:1.27-alpine` as specified in `Dockerfile`.
   - Note on toolchain consistency: The tree declares Go 1.27 with no toolchain pin. The tree's actual toolchain state (`go 1.27` and `golang:1.27-alpine`) is accurately recorded here; mismatch with older external standing rules mentioning an earlier 1.26 toolchain pin is noted as a follow-up, not altered in this documentation.
4. **Branch protection and review gates:**
   - `.github/CODEOWNERS` specifies code ownership.
   - Current settings (factual erratum): GitHub requires the `ci` status check on `main`.
   - GitHub review policy for `main`: 0 required approving reviews; code-owner review not required; no configured required reviewers.
   - QB's review and final check, and the person's decision to merge, are project process, not GitHub approval gates.

## Consequences

- Defective container images cannot be pushed to the registry.
- Pull requests validate both binary and containerized system tests before merge.
- High test coverage and strict security/boundary checks are continuously enforced on every change.

## Enforced by

- `.github/workflows/ci.yml`: check jobs `lint`, `go-lint` (`Go lint` step, with a 10-minute timeout), `unit`, `integration`, `systest`; the `ci` gate job (required status check, passes only if every check job succeeds); `docker-build-push` (needs `ci`); `docker-build-only`
- `.github/workflows/ci.yml`: report-only job `main-review-policy` runs `.github/scripts/main-review-policy.mjs` to compare the documented approval count, code-owner review requirement, and whether required reviewers are configured with the active pull-request rules returned by GitHub's branch-rules API for `main`. It reports drift or an inability to verify those rules. It does not verify classic branch protection or required status checks, and its result does not gate merges or shipping.
- `.github/workflows/docker-image.yml`: `build` job, `System tests (Docker image)` step, which runs `make test-system-image`
- `internal/archtest/dockerimage_test.go`: decodes `.github/workflows/docker-image.yml` with yaml.v3 and fails if the image build or system-test step uses a `docker/*` action instead of `make test-system-image`, or if the push path (`inputs.push` only) does not push the sha tag before `latest` after the system tests. The image system tests need a Docker daemon, which QB's environment lacks, so that proof runs in CI only
- `internal/archtest/scripts_exec_test.go`: `TestCIScriptsStartOnlyNode` reads the tokens of every git-tracked `.github/scripts/*.mjs` and fails if one starts a process other than node itself: `node:child_process` may be imported only as named imports of `execFile`, `execFileSync`, `spawn` or `spawnSync` (the APIs that start their program without a shell by default; `exec`, `execSync`, `fork` and any other export fail), every call of an imported name must pass `process.execPath` first, every later argument must be an array literal, an options object literal whose keys are all on an allow-list (`cwd`, `env`, `timeout`, `encoding`, `input`, `stdio`, `maxBuffer`, `killSignal`, `signal`; so `shell`, `argv0` or an options value that cannot be read statically fail) or an inline callback, and loaders around the import allow-list (`require`, dynamic `import()`, `eval`, `process.getBuiltinModule`) fail. It is a textual token check, not a JavaScript evaluator, and it reads only these scripts; the exec calls of the Go tests (`git`, `go`, `docker` under `internal/archtest` and `systest`) are not read by it
- `internal/archtest/workflows_test.go`: `TestPRWorkflowActionsAllowListed` and `TestPRWorkflowJobScope` decode every tracked `.github/workflows/*.yml` and `*.yaml` with yaml.v3 and fail if a job a `pull_request`, `pull_request_target` or `merge_group` run can reach (including the local reusable workflows and `.github/actions/` composite actions it calls) has a step that uses anything but `actions/checkout`, `actions/setup-go` or `actions/setup-node`, so a check QB's environment cannot run is not added silently. Limits: jobs whose `if:` has `github.event_name == 'push'` as a whole `&&` conjunct (and no `||`, `!` or parenthesis) are not checked, which today is `docker-build-push` and `deploy` (`ci.yml`, main pushes only); these two tests read `uses:` references only (the commands a step runs are read by `workflows_shell_test.go`). A step's `if:` is not evaluated: a conditional step is checked as if it always runs, and a step with an `if:` or a `continue-on-error` that is not `false` installs nothing for the steps after it: a `setup-go` or `setup-node` in it, or in a composite action it calls, does not count as installing its tool
- `internal/archtest/workflows_shell_test.go`: `TestPRWorkflowRunCommandsAllowListed` walks the same PR-reachable jobs as `workflows_test.go` and parses every `run:` step as bash (`mvdan.cc/sh/v3/syntax`), failing on any command not on an allow-list: shell builtins, runner-base tools (`git`, `make`, `curl`, `tar`, `sha256sum`, `chmod`, `cp`, `docker`) and the functions the same script defines from a closed list (the nine `qb_*` functions of the diff-base twin in `qb-starting-eleven.yml`); a definition of any other function fails, and every command is checked wherever the parser finds it, function bodies included (where a definition sits, or whether it has run, is not modelled); `go` and `node` pass only after a `setup-go` or `setup-node` step earlier in the job that has no `if:` and no `continue-on-error` other than literal `false`. A `shell:` (step, job or workflow default) that is not bash, a script that does not parse, and a command whose name is not a plain word (`$c`, `env yq`, `xargs yq`, `bash -c` and `eval` are not on the list) fail. Limits: the same push-only scope as `TestPRWorkflowActionsAllowListed` applies; the check parses only the step's run text, so the commands inside make recipes and scripts a step calls are not read, and a `${{ ... }}` expression is one opaque word
- `internal/archtest/codeowners_test.go`: `TestCodeowners`
- `internal/archtest/ci_shape_test.go`: `TestCIWorkflowShape` decodes `.github/workflows/ci.yml` with yaml.v3 (no `yq` needed; the shape assertions moved here from the Node suite) and pins only that shape: the triggers, the token permissions, no workflow-level `env`, the bash shell default, the exact `main-review-policy` job (unconditional, no `continue-on-error`, built-in token only), that no job needs `main-review-policy`, the `needs` of `ci`, `docker-build-push` and `deploy`, and an unconditional `make test-ci-scripts` step in `unit`. It pins nothing else in `ci.yml`
- `internal/archtest/doclinks_test.go`: `TestMarkdownLinksResolve` fails on any relative inline link in a git-tracked `.md` file, including one wrapped across lines (outside code spans and fenced blocks) whose target file or directory does not exist
- `internal/archtest/failure_cause_test.go`: `TestFailuresRecordCauseAndOwner` checks the final migrated failure-flag inventory and same-write cause/owner assignments in application SQL; it does not execute SQL or validate bound values.
- `internal/archtest/destructive_migrations_test.go`: `TestNewUpMigrationsAreNotDestructive` runs in the `unit` job and requires a reasoned, exact-statement approval for covered destructive up SQL and opaque `DO` blocks; other schema checks still apply.
- Accepted limits that no guard above closes: the Docker daemon a system test needs cannot be declared or checked in this repo, so the image system tests are CI-only in QB's environment (environment-owned); `.qb/ai-readiness.mjs` and `.qb/principles.json` are installed and owned by QB's installer, and `.github/workflows/qb-starting-eleven.yml` runs the tool read from the base branch, which no guard here checks; the run guard does not read make recipes or the scripts a step calls; and the PR guards do not cover jobs that run only on a push to main (`docker-build-push`, `deploy`)
- `Makefile`: `check`, `test-system-image`
