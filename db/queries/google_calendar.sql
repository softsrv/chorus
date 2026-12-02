-- name: UpsertGoogleCalendarConnection :one
-- One connection per user: a reconnect replaces the tokens and access level
-- and clears the broken flag and diagnosis.
INSERT INTO google_calendar_connections
    (id, user_id, access_token_enc, refresh_token_enc, token_expiry, access_level,
     broken, broken_cause, broken_owner, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, false, NULL, NULL, NOW(), NOW())
ON CONFLICT (user_id) DO UPDATE SET
    access_token_enc  = EXCLUDED.access_token_enc,
    refresh_token_enc = EXCLUDED.refresh_token_enc,
    token_expiry      = EXCLUDED.token_expiry,
    access_level      = EXCLUDED.access_level,
    broken            = false,
    broken_cause      = NULL,
    broken_owner      = NULL,
    updated_at        = NOW()
RETURNING *;

-- name: GetGoogleCalendarConnectionByUser :one
SELECT * FROM google_calendar_connections WHERE user_id = $1;

-- name: UpdateGoogleCalendarAccessToken :execrows
UPDATE google_calendar_connections
SET access_token_enc = $2, token_expiry = $3, updated_at = NOW()
WHERE user_id = $1;

-- name: MarkGoogleCalendarConnectionBroken :execrows
-- Stores broken with why (broken_cause) and who has to act (always the
-- connection owner). Guarded on broken = false so the first recorded cause
-- stays until a reconnect, and on refresh_token_enc, the credential the
-- failure was seen on, so a reconnect that replaced it while the failing
-- call was in flight is never marked. Zero rows means it was already broken,
-- replaced or deleted.
UPDATE google_calendar_connections
SET broken = true, broken_cause = sqlc.arg(broken_cause), broken_owner = 'connection_owner', updated_at = NOW()
WHERE user_id = sqlc.arg(user_id) AND broken = false AND refresh_token_enc = sqlc.arg(refresh_token_enc);

-- name: DeleteGoogleCalendarConnectionByUser :one
-- Returns the deleted row so its token can be revoked at Google afterwards.
DELETE FROM google_calendar_connections WHERE user_id = $1
RETURNING *;

-- name: RecordHouseholdCalendarRefusal :execrows
-- Stores on the household's selection why Google refused its calendar and who
-- has to act (the family-calendar setter). Guarded on the selection's identity
-- (household, setter, calendar), so a refusal about a calendar that stopped
-- being the selection is never written; on the setter's connection being
-- healthy and still on the credential (sha256 of refresh_token_enc) the call
-- was made with, so a broken connection keeps its own cause and a replaced
-- credential's late answer is dropped; and on no refusal held under that
-- credential yet, so the first cause stays. Zero rows is not an error.
UPDATE household_calendars hc
SET refusal_cause = sqlc.arg(refusal_cause), refusal_owner = 'family_calendar_setter',
    refusal_credential = sqlc.arg(credential)::bytea
WHERE hc.household_id = sqlc.arg(household_id) AND hc.set_by = sqlc.arg(set_by)
  AND hc.calendar_id = sqlc.arg(calendar_id)
  AND (hc.refusal_cause IS NULL OR hc.refusal_credential <> sqlc.arg(credential)::bytea)
  AND EXISTS (
      SELECT 1 FROM google_calendar_connections c
      WHERE c.user_id = hc.set_by AND NOT c.broken
        AND sha256(c.refresh_token_enc) = sqlc.arg(credential)::bytea);

-- name: ClearHouseholdCalendarRefusal :execrows
-- Clears the household's selection refusal after a good call on its calendar,
-- when that call used the setter's current credential (sha256 of
-- refresh_token_enc). Only that selection: another household's is untouched.
UPDATE household_calendars hc
SET refusal_cause = NULL, refusal_owner = NULL, refusal_credential = NULL
WHERE hc.household_id = sqlc.arg(household_id) AND hc.set_by = sqlc.arg(set_by)
  AND hc.calendar_id = sqlc.arg(calendar_id) AND hc.refusal_cause IS NOT NULL
  AND EXISTS (
      SELECT 1 FROM google_calendar_connections c
      WHERE c.user_id = hc.set_by AND sha256(c.refresh_token_enc) = sqlc.arg(credential)::bytea);

-- name: ClearHouseholdCalendarRefusalsBySetter :execrows
-- Clears every selection refusal of one setter, after their reconnect.
UPDATE household_calendars
SET refusal_cause = NULL, refusal_owner = NULL, refusal_credential = NULL
WHERE set_by = $1 AND refusal_cause IS NOT NULL;
