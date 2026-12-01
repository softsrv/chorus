-- name: UpsertGoogleCalendarConnection :one
-- One connection per user: a reconnect replaces the tokens and access level
-- and clears the broken flag and any recorded failure.
INSERT INTO google_calendar_connections
    (id, user_id, access_token_enc, refresh_token_enc, token_expiry, access_level, broken, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, false, NOW(), NOW())
ON CONFLICT (user_id) DO UPDATE SET
    access_token_enc  = EXCLUDED.access_token_enc,
    refresh_token_enc = EXCLUDED.refresh_token_enc,
    token_expiry      = EXCLUDED.token_expiry,
    access_level      = EXCLUDED.access_level,
    broken            = false,
    failure_cause       = NULL,
    failure_actor       = NULL,
    failure_calendar_id = NULL,
    updated_at          = NOW()
RETURNING *;

-- name: GetGoogleCalendarConnectionByUser :one
SELECT * FROM google_calendar_connections WHERE user_id = $1;

-- name: UpdateGoogleCalendarAccessToken :execrows
-- Stores a refreshed access token only on the credential it was minted from:
-- refresh_token_enc is the value the refresh read, and a reconnect always
-- replaces it (each encryption is under a fresh nonce). Zero rows means the
-- connection was replaced or deleted while the exchange was in flight.
UPDATE google_calendar_connections
SET access_token_enc = $2, token_expiry = $3, updated_at = NOW()
WHERE user_id = $1 AND refresh_token_enc = $4;

-- name: MarkGoogleCalendarConnectionBroken :execrows
-- Stores broken with why and who has to act (a connecting-member cause: it
-- drops any calendar the record was about). Guarded on broken = false so the
-- first recorded cause stays until a reconnect; and on refresh_token_enc, the
-- credential the failure was seen on, so a reconnect that replaced it while
-- the failing call was in flight is never marked. Zero rows means it was
-- already broken, replaced or deleted.
UPDATE google_calendar_connections
SET broken = true, failure_cause = $2, failure_actor = $3, failure_calendar_id = NULL, updated_at = NOW()
WHERE user_id = $1 AND broken = false AND refresh_token_enc = $4;

-- name: RecordGoogleCalendarRefusal :execrows
-- Records a refusal about one family calendar that leaves the connection
-- usable (broken stays false); failure_calendar_id is the calendar it is
-- about. Only a connection with no record takes one, so the first cause wins,
-- and only on refresh_token_enc, the credential the refused call was made
-- with, so a reconnect that replaced it in the meantime is never marked. Zero
-- rows means there was nothing to write.
UPDATE google_calendar_connections
SET failure_cause = $2, failure_actor = $3, failure_calendar_id = $4, updated_at = NOW()
WHERE user_id = $1 AND refresh_token_enc = $5 AND broken = false AND failure_cause IS NULL;

-- name: ClearGoogleCalendarRefusal :execrows
-- Clears a stale setter-scoped record once a call on that same calendar
-- (failure_calendar_id) succeeded with the credential refresh_token_enc. A
-- record about another household's calendar, a broken connection and a
-- connecting member's record stay until a reconnect.
UPDATE google_calendar_connections
SET failure_cause = NULL, failure_actor = NULL, failure_calendar_id = NULL, updated_at = NOW()
WHERE user_id = $1 AND refresh_token_enc = $2 AND broken = false
  AND failure_actor = 'family_calendar_setter' AND failure_calendar_id = $3;

-- name: DeleteGoogleCalendarConnectionByUser :one
-- Returns the deleted row so its token can be revoked at Google afterwards.
DELETE FROM google_calendar_connections WHERE user_id = $1
RETURNING *;
