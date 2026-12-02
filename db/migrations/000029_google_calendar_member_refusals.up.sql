-- A refusal of the member's own token or calendar list by the Calendar API
-- is recorded like a failed refresh: the connection is broken and the
-- connection owner has to reconnect. The fixed cause set grows by two codes;
-- the owner, the pairing of flag, cause and owner, and the trigger that keeps
-- a healthy row free of a cause (migration 000028) are unchanged.
ALTER TABLE google_calendar_connections
    DROP CONSTRAINT google_calendar_connections_broken_metadata_check,
    ADD CONSTRAINT google_calendar_connections_broken_metadata_check CHECK (
        (broken AND broken_cause IS NOT NULL AND broken_owner IS NOT NULL
         AND broken_cause IN ('legacy_unknown', 'refresh_token_unreadable', 'refresh_grant_rejected',
                              'token_unauthorized', 'calendar_list_refused')
         AND broken_owner = 'connection_owner')
        OR (NOT broken AND broken_cause IS NULL AND broken_owner IS NULL)
    );
