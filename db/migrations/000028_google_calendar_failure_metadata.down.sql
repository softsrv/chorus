DROP TRIGGER clear_healthy_google_calendar_failure ON google_calendar_connections;
DROP FUNCTION clear_healthy_google_calendar_failure();

ALTER TABLE google_calendar_connections
    DROP CONSTRAINT google_calendar_connections_broken_metadata_check,
    DROP COLUMN broken_cause,
    DROP COLUMN broken_owner;
