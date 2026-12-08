-- Word of the Day: the household's daily word quests (word_of_the_day, one
-- per picked kid) and the word each kid gets today. Every statement that
-- reads or writes a household's rows is keyed by its household_id; the
-- vocabulary is global and read-only here.

-- name: ListWordOfTheDayQuests :many
-- The household's Word of the Day quests, one per picked kid, oldest first.
SELECT id, for_member_id, points, streak_bonus
FROM household_quests
WHERE household_id = sqlc.arg(household_id) AND word_of_the_day
ORDER BY created_at, id;

-- name: ListWordsOfTheDay :many
-- Today's word (household-local date at NOW()) for each listed quest that is
-- a Word of the Day quest of the household (word_of_the_day_id). A quest
-- whose kid has no birthday, or whose age has no words, has no row.
SELECT q.id AS quest_id, w.word, w.part_of_speech, w.definition
FROM household_quests q
JOIN households h ON h.id = q.household_id
JOIN family_members m ON m.household_id = q.household_id AND m.id = q.for_member_id
JOIN vocabulary_words w ON w.id = word_of_the_day_id(m.id, m.birthday, h.timezone, NOW())
WHERE q.household_id = sqlc.arg(household_id) AND q.word_of_the_day
  AND q.id = ANY(sqlc.arg(quest_ids)::uuid[]);

-- name: LockWordOfTheDayMembers :many
-- Locks the listed members of the household, in id order (the order every
-- transaction that locks several member rows takes them in), and returns
-- each with their name and birthday. An id of another household (or none)
-- matches no row.
SELECT id, name, birthday
FROM family_members
WHERE household_id = sqlc.arg(household_id) AND id = ANY(sqlc.arg(member_ids)::uuid[])
ORDER BY id
FOR UPDATE;

-- name: CreateWordOfTheDayQuest :one
-- A kid's Word of the Day quest: just for them, daily, not shareable. The
-- unique index keeps it to one per kid; the caller holds the household and
-- the kid's row locks and has checked there is none yet.
INSERT INTO household_quests (id, household_id, name, points, repeat_days, notes, shareable,
                              teamwork_bonus, streak_bonus, for_member_id, word_of_the_day,
                              created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(household_id), sqlc.arg(name), sqlc.arg(points), 1, sqlc.arg(notes), false,
        0, sqlc.arg(streak_bonus), sqlc.arg(member_id)::uuid, true,
        NOW(), NOW())
RETURNING id;

-- name: UpdateWordOfTheDayQuests :execrows
-- Sets the points and streak bonus of every Word of the Day quest of the
-- household. As with any quest edit, a pending completion is paid from the
-- quest as it stands when it is approved.
UPDATE household_quests
SET points = sqlc.arg(points), streak_bonus = sqlc.arg(streak_bonus), updated_at = NOW()
WHERE household_id = sqlc.arg(household_id) AND word_of_the_day;

-- name: DeleteWordOfTheDayQuestsExcept :execrows
-- Deletes the household's Word of the Day quests of every kid not in
-- keep_member_ids (all of them for an empty list), as a quest delete does:
-- with their streaks, schedules and completions.
DELETE FROM household_quests
WHERE household_id = sqlc.arg(household_id) AND word_of_the_day
  AND NOT (for_member_id = ANY(sqlc.arg(keep_member_ids)::uuid[]));

-- name: MemberHasWordOfTheDay :one
-- Whether the member has a Word of the Day quest in the household.
SELECT EXISTS (
    SELECT 1 FROM household_quests
    WHERE household_id = sqlc.arg(household_id) AND word_of_the_day
      AND for_member_id = sqlc.arg(member_id)::uuid
) AS has;
