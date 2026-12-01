-- Vacations: the admin's household-local date ranges and the members on each.
-- A vacation extends the streak of the members it names (the function
-- quest_streak_effective_expiry, read by MarkQuestDone and
-- RecomputeMemberQuestStreak). Every statement is keyed by household_id.

-- name: CreateVacation :one
-- Stores a vacation of the household. start_date and end_date are local
-- dates in the household's timezone, both included.
INSERT INTO household_vacations (id, household_id, start_date, end_date)
VALUES (sqlc.arg(id), sqlc.arg(household_id), sqlc.arg(start_date), sqlc.arg(end_date))
RETURNING id, household_id, start_date, end_date, created_at;

-- name: AddVacationMember :exec
-- Puts one member on a vacation. A vacation or member of another household
-- (or none) breaks a composite foreign key and nothing is written.
INSERT INTO household_vacation_members (household_id, vacation_id, member_id)
VALUES (sqlc.arg(household_id), sqlc.arg(vacation_id), sqlc.arg(member_id));

-- name: ListVacations :many
-- The household's vacations, earliest start first, with the ids of the
-- members on each (an empty array when none).
SELECT v.id, v.household_id, v.start_date, v.end_date, v.created_at,
       ARRAY(
           SELECT vm.member_id FROM household_vacation_members vm
           WHERE vm.household_id = v.household_id AND vm.vacation_id = v.id
           ORDER BY vm.member_id
       )::uuid[] AS member_ids
FROM household_vacations v
WHERE v.household_id = sqlc.arg(household_id)
ORDER BY v.start_date, v.id;

-- name: DeleteVacation :execrows
DELETE FROM household_vacations
WHERE household_id = sqlc.arg(household_id) AND id = sqlc.arg(id);
