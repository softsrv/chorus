ALTER TABLE google_calendar_connections
    ADD COLUMN broken_cause TEXT,
    ADD COLUMN broken_owner TEXT;

UPDATE google_calendar_connections
SET broken_cause = 'legacy_unknown', broken_owner = 'connection_owner'
WHERE broken;

ALTER TABLE google_calendar_connections
    ADD CONSTRAINT google_calendar_connections_broken_metadata_check CHECK (
        (broken AND broken_cause IS NOT NULL AND broken_owner IS NOT NULL
         AND broken_cause IN ('legacy_unknown', 'refresh_token_unreadable', 'refresh_grant_rejected')
         AND broken_owner = 'connection_owner')
        OR (NOT broken AND broken_cause IS NULL AND broken_owner IS NULL)
    );

CREATE FUNCTION clear_healthy_google_calendar_failure() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.broken_cause := NULL;
    NEW.broken_owner := NULL;
    RETURN NEW;
END;
$$;

CREATE TRIGGER clear_healthy_google_calendar_failure
BEFORE INSERT OR UPDATE OF broken, broken_cause, broken_owner ON google_calendar_connections
FOR EACH ROW WHEN (NOT NEW.broken)
EXECUTE FUNCTION clear_healthy_google_calendar_failure();
