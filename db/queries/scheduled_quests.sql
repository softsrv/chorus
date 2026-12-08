-- Scheduled quests: the admin's one-off and repeated schedules and the per-household
-- rollover that assigns them at the household's local midnight. Every
-- statement that reads or writes a household's rows is keyed by its
-- household_id.

-- name: CreateQuestSchedule :one
-- Stores a schedule of one of the household's quests for one of its
-- members. The quest and the member are read only from this household: a
-- quest or member of another household (or none) matches no row and nothing
-- is written, and neither does an event quest (event_start_date set): event
-- quests are never scheduled. A quest that is just for one member
-- (for_member_id) is only scheduled for that member. Returns the schedule with the quest's and member's names.
WITH ins AS (
    INSERT INTO quest_schedules (id, household_id, quest_id, member_id, start_date, repeat)
    SELECT sqlc.arg(id)::uuid, q.household_id, q.id, m.id, sqlc.arg(start_date)::date, sqlc.arg(repeat)::boolean
    FROM household_quests q
    JOIN family_members m ON m.household_id = q.household_id
    WHERE q.household_id = sqlc.arg(household_id)::uuid AND q.id = sqlc.arg(quest_id)::uuid
      AND q.event_start_date IS NULL
      AND (q.for_member_id IS NULL OR q.for_member_id = m.id)
      AND m.id = sqlc.arg(member_id)::uuid
    RETURNING id, household_id, quest_id, member_id, start_date, repeat, created_at
)
SELECT ins.id, ins.household_id, ins.quest_id, ins.member_id, ins.start_date, ins.repeat, ins.created_at,
       q.name AS quest_name, m.name AS member_name
FROM ins
JOIN household_quests q ON q.household_id = ins.household_id AND q.id = ins.quest_id
JOIN family_members m ON m.household_id = ins.household_id AND m.id = ins.member_id;

-- name: ListQuestSchedules :many
-- The household's schedules, soonest date first, with the quest's and
-- member's names.
SELECT s.id, s.household_id, s.quest_id, s.member_id, s.start_date, s.repeat, s.created_at,
       q.name AS quest_name, m.name AS member_name
FROM quest_schedules s
JOIN household_quests q ON q.household_id = s.household_id AND q.id = s.quest_id
JOIN family_members m ON m.household_id = s.household_id AND m.id = s.member_id
WHERE s.household_id = sqlc.arg(household_id)
ORDER BY s.start_date, s.created_at, s.id;

-- name: CountQuestSchedules :one
-- How many schedules, one-off or repeated, the household has for one quest.
SELECT count(*) FROM quest_schedules
WHERE household_id = sqlc.arg(household_id) AND quest_id = sqlc.arg(quest_id);

-- name: CountQuestSchedulesForOtherMembers :one
-- How many of one quest's schedules are for a member other than member_id.
SELECT count(*) FROM quest_schedules
WHERE household_id = sqlc.arg(household_id) AND quest_id = sqlc.arg(quest_id)
  AND member_id <> sqlc.arg(member_id)::uuid;

-- name: DeleteQuestSchedule :execrows
DELETE FROM quest_schedules
WHERE household_id = sqlc.arg(household_id) AND id = sqlc.arg(id);

-- name: ListHouseholdsDueForRollover :many
-- Households, after after_id in id order and at most max_rows, that have a
-- schedule still due at now, judged at the household's local date at now
-- (households.timezone): a one-off dated on or before that date and after
-- its last rollover date (any date, when it has never rolled over), or a
-- repeated schedule dated on or before that date while the household has
-- not yet rolled over to it. A repeated schedule is judged at every local
-- midnight, so its household is due once each local day. A household with
-- nothing due is left to the expiry sweep alone.
SELECT h.id
FROM households h
LEFT JOIN household_quest_rollovers r ON r.household_id = h.id
WHERE h.id > sqlc.arg(after_id)::uuid
  AND EXISTS (
      SELECT 1 FROM quest_schedules s
      WHERE s.household_id = h.id
        AND s.start_date <= (sqlc.arg(now)::timestamptz AT TIME ZONE h.timezone)::date
        AND (r.last_rollover_date IS NULL
             OR (NOT s.repeat AND s.start_date > r.last_rollover_date)
             OR (s.repeat AND r.last_rollover_date < (sqlc.arg(now)::timestamptz AT TIME ZONE h.timezone)::date))
  )
ORDER BY h.id
LIMIT sqlc.arg(max_rows);

-- name: GetHouseholdCatchUp :one
-- What one household needs before a request reads its quests, at now:
-- rollover_due when it has a schedule due under the rule of
-- ListHouseholdsDueForRollover (same predicate, scoped to this household),
-- and claims_lapsed when it holds a quest past its claim deadline
-- (claim_expires_at at or before now). Both are read without locks, so the
-- common case, nothing due, costs one indexed read and writes nothing; the
-- writes that follow re-check under their own locks. A household that does
-- not exist gets no row.
SELECT EXISTS (
           SELECT 1 FROM quest_schedules s
           WHERE s.household_id = h.id
             AND s.start_date <= (sqlc.arg(now)::timestamptz AT TIME ZONE h.timezone)::date
             AND (r.last_rollover_date IS NULL
                  OR (NOT s.repeat AND s.start_date > r.last_rollover_date)
                  OR (s.repeat AND r.last_rollover_date < (sqlc.arg(now)::timestamptz AT TIME ZONE h.timezone)::date))
       ) AS rollover_due,
       EXISTS (
           SELECT 1 FROM household_quests q
           WHERE q.household_id = h.id
             AND q.claimed_by IS NOT NULL AND q.claim_expires_at <= sqlc.arg(now)::timestamptz
       ) AS claims_lapsed
FROM households h
LEFT JOIN household_quest_rollovers r ON r.household_id = h.id
WHERE h.id = sqlc.arg(household_id);

-- name: LockHouseholdForRollover :one
-- Locks the household row for the rest of the transaction, so one rollover
-- (or one schedule created for today) of a household runs at a time. FOR NO
-- KEY UPDATE leaves foreign-key checks against the household unblocked.
SELECT id FROM households
WHERE id = sqlc.arg(household_id)
FOR NO KEY UPDATE;

-- name: GetHouseholdRolloverState :one
-- The household's local date at now and the last date it rolled over (NULL
-- when it never has). Run as a statement of its own after
-- LockHouseholdForRollover, so it reads a rollover that committed while the
-- lock waited.
SELECT (sqlc.arg(now)::timestamptz AT TIME ZONE h.timezone)::date AS local_date,
       r.last_rollover_date
FROM households h
LEFT JOIN household_quest_rollovers r ON r.household_id = h.id
WHERE h.id = sqlc.arg(household_id);

-- name: LockHouseholdMembers :many
-- Locks every member row of the household, in id order (the order
-- lockQuestMembers takes them), before any quest row: member first, as
-- Accept and FamilyService.Remove lock.
SELECT id FROM family_members
WHERE household_id = sqlc.arg(household_id)
ORDER BY id
FOR UPDATE;

-- name: ListDueSchedules :many
-- The household's schedules due at now, at most one per quest, for
-- assignSchedules to assign through AssignScheduledQuest (quests.sql owns the
-- write to household_quests). A schedule is a candidate when its quest is
-- free under ClaimQuest's rules: not held (claimed_by IS NULL), not resting
-- (available_at at or before now) and the member within its age range
-- (quest_age_eligible). A one-off (repeat false) is due when dated on or
-- before local_date and after after_date (any date when NULL): it fires on
-- its date only. A repeated schedule is due whenever it is dated on or before
-- local_date, whatever after_date is, and is never consumed: it assigns its
-- quest each time the quest is free at a pass, so the quest's own cooldown
-- (available_at, set from repeat_days when it is marked done) is its cadence
-- and the schedule stores no interval. schedule_id, when set, narrows it to
-- that one schedule. A schedule of an event quest (event_start_date set) is
-- never due: a stale row, left from before the quest became an event or
-- written around the service, is inert. Neither is a schedule for a member
-- other than the one a just-for quest is for (for_member_id). Of several schedules of one quest the one with the
-- latest date wins (then the earliest created): after missed midnights the
-- claim is for local_date, so the schedule nearest it is the one assigned and
-- a one-off dated on an earlier missed day ends with its day.
SELECT DISTINCT ON (s.quest_id) s.id, s.quest_id, s.member_id
FROM quest_schedules s
JOIN household_quests q ON q.household_id = s.household_id AND q.id = s.quest_id
JOIN family_members m ON m.household_id = s.household_id AND m.id = s.member_id
JOIN households h ON h.id = s.household_id
WHERE s.household_id = sqlc.arg(household_id)::uuid
  AND s.start_date <= sqlc.arg(local_date)::date
  AND (s.repeat OR sqlc.narg(after_date)::date IS NULL OR s.start_date > sqlc.narg(after_date)::date)
  AND (sqlc.narg(schedule_id)::uuid IS NULL OR s.id = sqlc.narg(schedule_id)::uuid)
  AND q.event_start_date IS NULL
  AND q.claimed_by IS NULL
  AND (q.for_member_id IS NULL OR q.for_member_id = s.member_id)
  AND (q.available_at IS NULL OR q.available_at <= sqlc.arg(now)::timestamptz)
  AND quest_age_eligible(m.birthday, h.timezone, q.min_age, q.max_age)
ORDER BY s.quest_id, s.start_date DESC, s.created_at, s.id;

-- name: DeleteFinishedSchedules :execrows
-- Ends the one-off schedules ListDueSchedules just judged (same window and
-- schedule_id): those assigned and those skipped because the quest was held
-- or resting. A schedule skipped because the member is outside the quest's
-- age range is kept for the admin to see; it is never due again, since its
-- date is now at or before the household's last rollover date. A repeated
-- schedule is never deleted here: it stays until the admin removes it. A
-- one-off of an event quest is not deleted either (ListDueSchedules never
-- judged it).
DELETE FROM quest_schedules s
USING household_quests q, family_members m, households h
WHERE s.household_id = sqlc.arg(household_id)::uuid
  AND NOT s.repeat
  AND q.household_id = s.household_id AND q.id = s.quest_id
  AND m.household_id = s.household_id AND m.id = s.member_id
  AND h.id = s.household_id
  AND q.event_start_date IS NULL
  AND s.start_date <= sqlc.arg(local_date)::date
  AND (sqlc.narg(after_date)::date IS NULL OR s.start_date > sqlc.narg(after_date)::date)
  AND (sqlc.narg(schedule_id)::uuid IS NULL OR s.id = sqlc.narg(schedule_id)::uuid)
  AND quest_age_eligible(m.birthday, h.timezone, q.min_age, q.max_age);

-- name: MarkHouseholdRolledOver :exec
-- Records that the household's schedules up to rollover_date are done. It
-- never moves the date back.
INSERT INTO household_quest_rollovers (household_id, last_rollover_date)
VALUES (sqlc.arg(household_id), sqlc.arg(rollover_date)::date)
ON CONFLICT (household_id) DO UPDATE
SET last_rollover_date = GREATEST(household_quest_rollovers.last_rollover_date, EXCLUDED.last_rollover_date);

-- name: ListMemberUpcomingSchedules :many
-- The member's schedules with quest details, filtered by household_id and
-- member_id. Event quests (event_start_date set) are never listed.
SELECT s.id, s.household_id, s.quest_id, s.member_id, s.start_date, s.repeat, s.created_at,
       q.name AS quest_name, q.available_at
FROM quest_schedules s
JOIN household_quests q ON q.household_id = s.household_id AND q.id = s.quest_id
JOIN family_members m ON m.household_id = s.household_id AND m.id = s.member_id
WHERE s.household_id = sqlc.arg(household_id) AND s.member_id = sqlc.arg(member_id)
  AND q.event_start_date IS NULL
ORDER BY s.start_date, q.name, s.id;

