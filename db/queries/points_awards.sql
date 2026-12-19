-- Points awards are the history of every points credit. Each row is written
-- by the service layer's creditPoints in the same transaction as the
-- family_members.points update it explains. Every query is scoped by
-- household_id; the service checks membership first.

-- name: InsertPointsAward :one
INSERT INTO points_awards (id, household_id, member_id, kind, reason, points, earned_at, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, NOW())
RETURNING *;

-- name: ListMemberPointsAwards :many
SELECT * FROM points_awards
WHERE household_id = $1 AND member_id = $2
ORDER BY created_at DESC, id DESC
LIMIT $3 OFFSET $4;

-- name: ListMemberDailyStars :many
-- The stars a member earned on each household-local day from since on: every
-- credit (quests, bonuses, a grown-up's gift). Spending on rewards and a
-- grown-up's take-back are not earning, so negative rows are left out. Days
-- with nothing earned have no row.
SELECT (earned_at AT TIME ZONE sqlc.arg(timezone)::text)::date AS day,
       SUM(points)::bigint AS stars
FROM points_awards
WHERE household_id = sqlc.arg(household_id)
  AND member_id = sqlc.arg(member_id)
  AND points > 0
  AND earned_at >= sqlc.arg(since)
GROUP BY day
ORDER BY day;
