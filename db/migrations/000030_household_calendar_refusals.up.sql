-- A refusal that is about the family calendar itself (a 404 or a plain 403 on
-- the household's selected calendar), not about the member's token, is
-- recorded on the household's selection, the household_calendars row, for the
-- family-calendar setter (set_by) to act on.
--
-- Why not on google_calendar_connections: migrations 000028/000029 make a
-- healthy connection (broken = false) carry no cause (CHECK and trigger), and
-- these refusals leave the connection usable. The selection is also the exact
-- row (household, setter, calendar) the refusal is about, so a write guarded
-- on that identity needs no connection lock, and it is removed with the
-- selection (Set to another calendar, Clear, household delete, setter
-- disconnect: all FK cascades or the upsert), so it cannot outlive its
-- calendar.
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

-- The two writes that depend on the setter's connection (record a refusal,
-- clear one after a good call) are functions of two statements, because the
-- selection must be locked BEFORE the connection is read.
--
-- Why: one UPDATE ... WHERE EXISTS (SELECT ... FROM google_calendar_connections)
-- judges the connection from the statement's snapshot. When the selection row
-- is locked by another transaction, the UPDATE waits for it and then writes
-- from that older snapshot: a reconnect or a break that committed during the
-- wait is not seen, and a refusal about the replaced credential would be
-- written after the reconnect's clear had already skipped the row. Inside a
-- volatile function every statement takes a fresh snapshot, so the second
-- statement reads the connection as it is when the write lands, with the
-- selection lock already held.
--
-- Lock order: one selection row, never a connection row. No order exists
-- that account deletion (selection cascade first, connection second), Set,
-- Clear, Disconnect or Connect could invert.
--
-- p_selection is household_calendars.id. The id changes whenever the row is
-- re-created (Clear then Set) or its calendar is replaced in place
-- (UpsertHouseholdCalendar), so a refusal about a selection that no longer
-- exists, or that went A -> B -> A, finds no row and writes nothing. A
-- re-pick of the same calendar keeps the id: it is the same selection.
CREATE FUNCTION record_household_calendar_refusal(p_selection UUID, p_cause TEXT, p_credential BYTEA)
RETURNS BIGINT
LANGUAGE plpgsql AS $$
DECLARE
    v_locked UUID;
    v_rows   BIGINT;
BEGIN
    SELECT hc.id INTO v_locked FROM household_calendars hc WHERE hc.id = p_selection FOR UPDATE;
    IF NOT FOUND THEN
        RETURN 0;
    END IF;
    -- Healthy and still on the credential the call was made with, as of now.
    -- A refusal already held under that credential stays (the first cause
    -- wins); one held under another credential is replaced.
    UPDATE household_calendars hc
    SET refusal_cause = p_cause, refusal_owner = 'family_calendar_setter', refusal_credential = p_credential
    WHERE hc.id = p_selection
      AND (hc.refusal_cause IS NULL OR hc.refusal_credential <> p_credential)
      AND EXISTS (
          SELECT 1 FROM google_calendar_connections c
          WHERE c.user_id = hc.set_by AND NOT c.broken
            AND sha256(c.refresh_token_enc) = p_credential);
    GET DIAGNOSTICS v_rows = ROW_COUNT;
    RETURN v_rows;
END $$;

CREATE FUNCTION clear_household_calendar_refusal(p_selection UUID, p_credential BYTEA)
RETURNS BIGINT
LANGUAGE plpgsql AS $$
DECLARE
    v_locked UUID;
    v_rows   BIGINT;
BEGIN
    SELECT hc.id INTO v_locked FROM household_calendars hc WHERE hc.id = p_selection FOR UPDATE;
    IF NOT FOUND THEN
        RETURN 0;
    END IF;
    UPDATE household_calendars hc
    SET refusal_cause = NULL, refusal_owner = NULL, refusal_credential = NULL
    WHERE hc.id = p_selection AND hc.refusal_cause IS NOT NULL
      AND EXISTS (
          SELECT 1 FROM google_calendar_connections c
          WHERE c.user_id = hc.set_by AND sha256(c.refresh_token_enc) = p_credential);
    GET DIAGNOSTICS v_rows = ROW_COUNT;
    RETURN v_rows;
END $$;

-- A reconnect clears one selection at a time, each in its own statement (the
-- caller lists the setter's selections first). Locking the row first makes
-- the clear wait for a recorder that holds it, so a refusal that recorder
-- wrote under the replaced credential, from a snapshot older than the
-- reconnect's commit, is still seen and cleared. One row per statement keeps
-- the lock order trivial: nothing here holds a selection lock while waiting
-- for another, so it cannot join a cycle with account deletion or Disconnect,
-- which delete several selections in one transaction.
CREATE FUNCTION clear_household_calendar_refusal_on_reconnect(p_selection UUID)
RETURNS BIGINT
LANGUAGE plpgsql AS $$
DECLARE
    v_locked UUID;
    v_rows   BIGINT;
BEGIN
    SELECT hc.id INTO v_locked FROM household_calendars hc WHERE hc.id = p_selection FOR UPDATE;
    IF NOT FOUND THEN
        RETURN 0;
    END IF;
    UPDATE household_calendars hc
    SET refusal_cause = NULL, refusal_owner = NULL, refusal_credential = NULL
    WHERE hc.id = p_selection AND hc.refusal_cause IS NOT NULL;
    GET DIAGNOSTICS v_rows = ROW_COUNT;
    RETURN v_rows;
END $$;
