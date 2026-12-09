-- name: CreateUser :one
-- signup_timezone is the client's time zone, or NULL when it sent none; the
-- first household is created in it (provisionFirstHousehold).
INSERT INTO users (id, email, display_name, password_hash, email_verified, signup_timezone, created_at, updated_at)
VALUES ($1, $2, $3, $4, false, sqlc.narg(signup_timezone), NOW(), NOW())
RETURNING *;

-- name: CreateGoogleUser :one
-- Creates a passwordless account for a Google sign-in. Google has verified the
-- email, so the account starts verified. signup_timezone as for CreateUser.
INSERT INTO users (id, email, display_name, password_hash, google_subject, email_verified, signup_timezone, created_at, updated_at)
VALUES ($1, $2, $3, NULL, $4, true, sqlc.narg(signup_timezone), NOW(), NOW())
RETURNING *;

-- name: GetUserByGoogleSubject :one
SELECT * FROM users WHERE google_subject = $1 LIMIT 1;

-- name: SetGoogleSubject :execrows
-- Links a Google account to an existing user. Conditional on google_subject IS
-- NULL so an account already linked to a Google identity is never relinked.
UPDATE users SET google_subject = $2, updated_at = NOW()
WHERE id = $1 AND google_subject IS NULL;

-- name: GetUserByID :one
SELECT * FROM users WHERE id = $1 LIMIT 1;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE email = $1 LIMIT 1;

-- name: SetEmailVerified :exec
UPDATE users SET email_verified = true, updated_at = NOW() WHERE id = $1;

-- name: LockUserProvisioning :one
SELECT household_provisioned_at FROM users WHERE id = $1 FOR UPDATE;

-- name: ClaimHouseholdProvisioning :execrows
UPDATE users SET household_provisioned_at = NOW(), updated_at = NOW()
WHERE id = $1 AND household_provisioned_at IS NULL;

-- name: ReleaseHouseholdProvisioning :exec
-- Re-arms first-sign-in provisioning for a user who has no household left.
UPDATE users SET household_provisioned_at = NULL, updated_at = NOW()
WHERE id = $1
  AND NOT EXISTS (SELECT 1 FROM household_members WHERE user_id = $1);

-- name: IncrementFailedLoginAttempts :exec
UPDATE users SET failed_login_attempts = failed_login_attempts + 1, updated_at = NOW() WHERE id = $1;

-- name: LockAccount :exec
UPDATE users SET locked_until = $2, updated_at = NOW() WHERE id = $1;

-- name: ResetLoginAttempts :exec
UPDATE users SET failed_login_attempts = 0, locked_until = NULL, updated_at = NOW() WHERE id = $1;

-- name: UpdatePasswordHash :exec
UPDATE users SET password_hash = $2, failed_login_attempts = 0, locked_until = NULL, updated_at = NOW() WHERE id = $1;

-- name: DeleteUserByID :exec
DELETE FROM users WHERE id = $1;

-- name: UpdateDisplayName :one
UPDATE users SET display_name = $2, updated_at = NOW() WHERE id = $1
RETURNING *;

-- name: GetUserForSession :one
-- Loads the user behind an access token, but only while the session (refresh
-- token) it was issued under is still live. This makes logout and session
-- revocation take effect immediately instead of when the access token expires.
SELECT u.* FROM users u
JOIN refresh_tokens rt ON rt.user_id = u.id
WHERE rt.id = sqlc.arg(session_id)
  AND u.id = sqlc.arg(user_id)
  AND rt.revoked_at IS NULL
  AND rt.expires_at > NOW();
