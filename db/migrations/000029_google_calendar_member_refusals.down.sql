-- The two refusal causes did not exist before: a row carrying one stays
-- broken and is read as a legacy one, so the narrower CHECK validates.
UPDATE google_calendar_connections
SET broken_cause = 'legacy_unknown'
WHERE broken_cause IN ('token_unauthorized', 'calendar_list_refused');

ALTER TABLE google_calendar_connections
    DROP CONSTRAINT google_calendar_connections_broken_metadata_check,
    ADD CONSTRAINT google_calendar_connections_broken_metadata_check CHECK (
        (broken AND broken_cause IS NOT NULL AND broken_owner IS NOT NULL
         AND broken_cause IN ('legacy_unknown', 'refresh_token_unreadable', 'refresh_grant_rejected')
         AND broken_owner = 'connection_owner')
        OR (NOT broken AND broken_cause IS NULL AND broken_owner IS NULL)
    );
