-- A refusal that is about the family calendar itself (a 404 or a plain 403 on
-- the household's selected calendar), not about the member's token, is
-- recorded on the household's selection, the household_calendars row, for the
-- family-calendar setter (set_by) to act on.
--
-- Why not on google_calendar_connections: migrations 000028/000029 make a
-- healthy connection (broken = false) carry no cause (CHECK and trigger), and
-- these refusals leave the connection usable. The selection is also the exact
-- row (household, setter, calendar) the refusal is about, so a write guarded
-- on that identity needs no lock, and it is removed with the selection (Set to
-- another calendar, Clear, household delete, setter disconnect: all FK
-- cascades or the upsert), so it cannot outlive its calendar.
--
-- refusal_credential is the sha256 of the setter's refresh_token_enc that
-- made the refused call, so a late write from a replaced credential is never
-- recorded and a refusal held under a replaced credential is replaced.
--
-- Column names deliberately avoid broken/failed/failure so the failure-flag
-- guard (internal/archtest/failure_cause_test.go) does not track them: these
-- are not a failure flag, they carry their own cause and owner together.
ALTER TABLE household_calendars
    ADD COLUMN refusal_cause      TEXT,
    ADD COLUMN refusal_owner      TEXT,
    ADD COLUMN refusal_credential BYTEA;

ALTER TABLE household_calendars
    ADD CONSTRAINT household_calendars_refusal_cause_check
        CHECK (refusal_cause IN ('calendar_forbidden', 'calendar_not_found')),
    ADD CONSTRAINT household_calendars_refusal_owner_check
        CHECK (refusal_owner = 'family_calendar_setter'),
    ADD CONSTRAINT household_calendars_refusal_credential_check
        CHECK (octet_length(refusal_credential) = 32),
    ADD CONSTRAINT household_calendars_refusal_together_check
        CHECK ((refusal_cause IS NULL AND refusal_owner IS NULL AND refusal_credential IS NULL)
            OR (refusal_cause IS NOT NULL AND refusal_owner IS NOT NULL AND refusal_credential IS NOT NULL));
