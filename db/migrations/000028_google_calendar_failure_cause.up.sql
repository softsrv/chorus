-- 000028_google_calendar_failure_cause.up.sql
-- Records why Google refused a Google Calendar connection and who has to act, as two nullable
-- columns on google_calendar_connections. Expand only: no default, no backfill. Connections that
-- were broken before this migration keep NULL cause and actor and keep reading as broken.
--
-- Only fixed codes are stored, never Google's text; the CHECKs below are the whole code set.
-- Either both columns are set or neither is.
ALTER TABLE google_calendar_connections
    ADD COLUMN failure_cause TEXT,
    ADD COLUMN failure_actor TEXT,
    ADD CONSTRAINT google_calendar_connections_failure_cause_check
        CHECK (failure_cause IN (
            'refresh_token_unreadable',
            'invalid_grant',
            'token_unauthorized',
            'calendar_list_refused',
            'calendar_forbidden',
            'calendar_not_found'
        )),
    ADD CONSTRAINT google_calendar_connections_failure_actor_check
        CHECK (failure_actor IN ('connecting_member', 'family_calendar_setter')),
    ADD CONSTRAINT google_calendar_connections_failure_pair_check
        CHECK ((failure_cause IS NULL) = (failure_actor IS NULL));
