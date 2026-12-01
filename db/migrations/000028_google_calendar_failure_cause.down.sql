-- 000028_google_calendar_failure_cause.down.sql
-- Drops the failure record; the broken flag stays as it was.
ALTER TABLE google_calendar_connections
    DROP CONSTRAINT google_calendar_connections_failure_calendar_check,
    DROP CONSTRAINT google_calendar_connections_failure_pair_check,
    DROP CONSTRAINT google_calendar_connections_failure_actor_check,
    DROP CONSTRAINT google_calendar_connections_failure_cause_check,
    DROP COLUMN failure_calendar_id,
    DROP COLUMN failure_actor,
    DROP COLUMN failure_cause;
