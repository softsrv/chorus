# 0005. Structured Go logs with request correlation

**Status:** accepted

## Context

A request can fail in middleware, a handler, a service, or while writing its response. The resulting records need a shared identifier without every caller adding its own field or unrelated jobs appearing to belong to a request.

## Decision

Keep the process default `slog` logger: JSON at Info and above in production, text at Debug and above elsewhere. Emit stable messages and typed snake_case attributes with the actual operation context. Keep failure causes while preserving credential redactions.

HTTP `RequestID` owns the response header and context value. Its log handler is the sole writer of the reserved root `request_id` field. It leaves unrelated contexts without the field, and adds the field before the derived logger's grouping. The HTTP response encoders receive the request context explicitly; failed writes are logged without retrying a committed response.

## Consequences

Callers must carry context to the point of logging and must not supply a root `request_id`. Detached work can retain request values without retaining request cancellation. In production the Cloud Run service `chorus` and job `chorus-migrate` write these records to stdout, and Cloud Run ships them to Cloud Logging; the README "Logs" section states the project, filters and defaults. Static checks do not trace arbitrary wrappers or prove the provenance or disclosure safety of log fields.

## Enforced by

- The existing `ci` Go lint step runs the pinned `make lint` and `make lint-fixtures` for covered raw prints and `slog` call forms in default-build production Go.
- `cmd/app/logging_test.go` composes the production logger with request-ID, access-log and recovery middleware and checks the actual JSON records, including response-write failure.
- `internal/archtest/logplace_test.go` `TestLogPlaceDeclared` fails when the README "Logs" section is not a visible heading under "Deploying (Cloud Run)", lacks a fenced block holding exactly a deploy unit's filter, or lacks its project or the read-access role; when the README mentions a `service_name` or `job_name` outside those exact filter blocks; when CI's live `gcloud run` commands do not each carry exactly one literal `--region`, all the one region the section names (a shared region setting such as `CLOUDSDK_RUN_REGION` or `run/region` fails, and comments are never evidence); when a deploy file's `kind`, name or service account is not in its plain form; or when the server or migrate logger stops writing to stdout. It reads one canonical form of each input and fails on any other, naming the file and line.
