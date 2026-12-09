# 0007. Production migrations must be overlap-safe

## Status

accepted (supersedes item 3 only of [0006](0006-migrations-run-as-a-pre-deploy-job.md))

## Context

The deploy job runs `chorus-migrate` before replacing the Cloud Run service. The old revision serves during the migration, and Cloud Run briefly serves both revisions during rollout. Migrations `000027` and `000028` historically needed a no-overlap deploy for different reasons: the former added data that the old revision did not write, and the latter added a CHECK the old revision's writes could violate. The dated note in [ADR 0002](0002-sqlc-and-manual-migrations-with-down-steps.md) describes the historical `000027` exception, not a current deploy procedure.

## Decision

1. Every production migration must work with the running revision. There is no manual-stop path or required-reviewer hold for an incompatible migration. The `chorus-migrate` job remains the production migration path and must succeed before service rollout.
2. Expand before contract. Add the new structure first, roll out code that no longer depends on the old structure, and contract in a later deploy once the running revision no longer needs it. New readers of a new column must tolerate the NULL or default value left by the old revision.
3. CI flags structural changes that may break overlap, such as a CHECK or unique index on existing columns, a new NOT NULL restriction, a type change, or a rename. Clear a finding only with a reasoned approval for the exact migration path and full statement in `overlapMigrationApprovals`. Historical entries record why the statement was compatible or that it is only grandfathered. Applied migrations are never edited.

## Consequences

- A schema change that cannot safely overlap must be split across deploys. Approval clears the structural check, not the duty to keep the running revision working.
- Reviewers must check trigger behavior, function bodies, and whether application readers tolerate legacy values: the structural check does not certify any of these. Reviewers must also check that the old revision's writes and defaults satisfy new constraints, even when a constraint references only new columns.

## Enforced by

- `TestNewUpMigrationsAreOverlapSafe` in the CI `unit` job, with statement-specific approvals in `overlapMigrationApprovals`.
- The `deploy` job in `.github/workflows/ci.yml` waits for `chorus-migrate` to succeed before replacing the service.
