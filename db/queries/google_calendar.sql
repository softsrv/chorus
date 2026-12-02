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
-- Only on the credential the token was minted from (refresh_token_enc, which a
-- reconnect always replaces): zero rows means the connection was replaced or
-- deleted, and the minted token is dropped.
UPDATE google_calendar_connections
SET access_token_enc = sqlc.arg(access_token_enc), token_expiry = sqlc.arg(token_expiry), updated_at = NOW()
WHERE user_id = sqlc.arg(user_id) AND refresh_token_enc = sqlc.arg(refresh_token_enc);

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

-- name: RecordHouseholdCalendarRefusal :one
-- Stores on the household's selection why Google refused its calendar and who
-- has to act (the family-calendar setter). selection_id is the selection's
-- identity (household_calendars.id, which changes when the selection is
-- re-created or its calendar replaced), so a refusal about a selection that
-- no longer exists is never written. The function locks the selection first
-- and only then reads the setter's connection (see migration 000030), so
-- "healthy and still on the credential the call was made with" (sha256 of
-- refresh_token_enc) is judged at the moment of the write, not from a
-- snapshot taken before a wait on the selection. A broken connection keeps
-- its own cause, a replaced credential's late answer is dropped, and a
-- refusal already held under the credential stays (the first cause wins).
-- Returns the rows written; zero is not an error.
SELECT record_household_calendar_refusal(
    sqlc.arg(selection_id)::uuid, sqlc.arg(refusal_cause)::text, sqlc.arg(credential)::bytea)::bigint AS written;

-- name: ClearHouseholdCalendarRefusal :one
-- Clears the selection's refusal after a good call on its calendar, when that
-- call used the setter's current credential, judged after the selection is
-- locked (migration 000030). Only that selection: another household's is
-- untouched. Returns the rows cleared.
SELECT clear_household_calendar_refusal(sqlc.arg(selection_id)::uuid, sqlc.arg(credential)::bytea)::bigint AS cleared;

-- name: ListHouseholdCalendarIDsBySetter :many
-- The selections a reconnect clears, one ClearHouseholdCalendarRefusalOnReconnect each.
SELECT id FROM household_calendars WHERE set_by = $1 ORDER BY id;

-- name: ClearHouseholdCalendarRefusalOnReconnect :one
-- Clears one selection's refusal after its setter's reconnect; waits for a
-- recorder holding the selection (migration 000030). Returns the rows cleared.
SELECT clear_household_calendar_refusal_on_reconnect(sqlc.arg(selection_id)::uuid)::bigint AS cleared;
