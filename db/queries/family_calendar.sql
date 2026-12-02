-- Every family-calendar query is scoped by household_id; callers check
-- membership with getHousehold first.

-- name: GetHouseholdCalendar :one
SELECT hc.id, hc.household_id, hc.set_by, hc.calendar_id, hc.calendar_name,
       hc.created_at, hc.updated_at, u.display_name AS set_by_name
FROM household_calendars hc
JOIN users u ON u.id = hc.set_by
WHERE hc.household_id = $1;

-- name: UpsertHouseholdCalendar :one
-- Sets the household's family calendar. An existing one is only replaced when
-- it was set by the same member: for anyone else the guarded DO UPDATE
-- matches nothing and no row is returned. The refusal columns are cleared: a
-- new selection (even the same calendar again) starts with none. The row id is
-- the selection's identity: it changes when the calendar changes (so A -> B ->
-- A is a new selection to a call about the first A) and stays when the same
-- calendar is picked again.
INSERT INTO household_calendars (id, household_id, set_by, calendar_id, calendar_name, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, NOW(), NOW())
ON CONFLICT (household_id) DO UPDATE SET
    id            = CASE WHEN household_calendars.calendar_id = EXCLUDED.calendar_id
                         THEN household_calendars.id ELSE EXCLUDED.id END,
    calendar_id   = EXCLUDED.calendar_id,
    calendar_name = EXCLUDED.calendar_name,
    refusal_cause      = NULL,
    refusal_owner      = NULL,
    refusal_credential = NULL,
    updated_at    = NOW()
WHERE household_calendars.set_by = EXCLUDED.set_by
RETURNING *;

-- name: DeleteHouseholdCalendar :execrows
-- Only the member who set it can clear it.
DELETE FROM household_calendars WHERE household_id = $1 AND set_by = $2;

-- name: RecordHouseholdCalendarRefusal :execrows
-- Stores on the household's selection why Google refused its calendar and who
-- has to act (the family-calendar setter). selection_id is the selection's
-- identity (household_calendars.id, which changes when the selection is
-- re-created or its calendar replaced), so a refusal about a selection that
-- no longer exists is never written. One guarded UPDATE, no explicit lock:
-- the write needs the setter's connection healthy and still on the credential
-- the call was made with (sha256 of refresh_token_enc), a broken connection
-- keeps its own cause, a replaced credential's late answer is dropped, and a
-- refusal already held under the credential stays (the first cause wins).
-- Zero rows is not an error. Known limit: a connection that breaks or is
-- reconnected while this statement runs can still get the refusal; a
-- reconnect clears it again.
UPDATE household_calendars hc
SET refusal_cause = sqlc.arg(refusal_cause)::text, refusal_owner = 'family_calendar_setter', refusal_credential = sqlc.arg(credential)::bytea
WHERE hc.id = sqlc.arg(selection_id)
  AND (hc.refusal_cause IS NULL OR hc.refusal_credential <> sqlc.arg(credential)::bytea)
  AND EXISTS (
      SELECT 1 FROM google_calendar_connections c
      WHERE c.user_id = hc.set_by AND NOT c.broken
        AND sha256(c.refresh_token_enc) = sqlc.arg(credential)::bytea);

-- name: ClearHouseholdCalendarRefusal :execrows
-- Clears the selection's refusal after a good call on its calendar, when that
-- call used the setter's current credential. Only that selection: another
-- household's is untouched.
UPDATE household_calendars hc
SET refusal_cause = NULL, refusal_owner = NULL, refusal_credential = NULL
WHERE hc.id = sqlc.arg(selection_id) AND hc.refusal_cause IS NOT NULL
  AND EXISTS (
      SELECT 1 FROM google_calendar_connections c
      WHERE c.user_id = hc.set_by AND sha256(c.refresh_token_enc) = sqlc.arg(credential)::bytea);

-- name: ClearHouseholdCalendarRefusalsBySetter :execrows
-- A reconnect leaves no refusal on any of the member's selections: one
-- statement, so all are cleared or none.
UPDATE household_calendars
SET refusal_cause = NULL, refusal_owner = NULL, refusal_credential = NULL
WHERE set_by = $1 AND refusal_cause IS NOT NULL;
