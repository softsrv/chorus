# 0005. Structured Go logs with request correlation

**Status:** accepted

## Context

A request can fail in middleware, a handler, a service, or while writing its response. The resulting records need a shared identifier without every caller adding its own field or unrelated jobs appearing to belong to a request.

## Decision

Keep the process default `slog` logger: JSON at Info and above in production, text at Debug and above elsewhere. Emit stable messages and typed snake_case attributes with the actual operation context. Keep failure causes while preserving credential redactions.

HTTP `RequestID` owns the response header and context value. Its log handler is the sole writer of the reserved root `request_id` field. It leaves unrelated contexts without the field, and adds the field before the derived logger's grouping. The HTTP response encoders receive the request context explicitly; failed writes are logged without retrying a committed response.

## Consequences

Callers must carry context to the point of logging and must not supply a root `request_id`. Detached work can retain request values without retaining request cancellation. In production the Cloud Run service `chorus` and job `chorus-migrate` write these records to stdout, and Cloud Run ships them to Cloud Logging; the README "Logs" section states the project and filters. Static checks do not trace arbitrary wrappers or prove the provenance or disclosure safety of log fields.

## Enforced by

- The existing `ci` Go lint step runs the pinned `make lint` and `make lint-fixtures` for covered raw prints and `slog` call forms in default-build production Go.
- `cmd/app/logging_test.go` composes the production logger with request-ID, access-log and recovery middleware and checks the actual JSON records, including response-write failure.
- `internal/archtest/logplace_test.go` `TestLogPlaceDeclared` fails when the README "Logs" section is not a visible heading under "Deploying (Cloud Run)", lacks a fenced block holding exactly a deploy unit's filter, or lacks its project; when the section names that project more than once; when it lacks a prose sentence for each fact it states (one sentence holding "Cloud Logging" with the project and region spans; one holding "stdout" and "JSON"; one saying that retention and read access are set in Google Cloud and where to look them up, holding "retention", "read access", "Google Cloud", "Logs Storage" and "IAM"); when any line of the section's Markdown source (headings, prose, code spans and code blocks alike, as displayed: only real Markdown HTML comments are skipped, so a comment shown inside code is scanned) holds a time-unit word, `_Default` or `_Required`, or a value beginning `roles/`, each with no letter before it and no letter or digit after it (so dashes, `=`, `:`, quotes and backticks are boundaries, and `30days` counts), since the repo sets no retention period, log bucket or IAM role; when the README mentions a `service_name` or `job_name` outside those exact filter blocks; when ci.yml, decoded as YAML (so folded and literal scripts count and comments do not), does not declare the region exactly once, as `CLOUDSDK_RUN_REGION` at `jobs.deploy.env` (gcloud reads it as `run/region`, so the deploy commands carry no region flag; a declaration anywhere else, such as a step's, another job's or the workflow's env, fails), has any other value or key at any depth that contains `--region`, `run/region` or `CLOUDSDK_` (a substring check over the decoded text, so a flag in a shell comment or continuation fails too), runs gcloud in a step outside the deploy job, has any other region key or a run step it cannot read, or when the section does not name that region; when a deploy file's `kind`, name or service account is not in its plain form; or when the server or migrate logger stops writing to stdout. It reads the deploy files and main.go in one canonical form each and fails on any other, naming the file and line.
