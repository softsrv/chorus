-- Word of the Day reads: the household's daily word quests (word_of_the_day,
-- one per picked kid) and the word each kid gets today. Every statement is
-- keyed by its household_id; the vocabulary is global and read-only here.
-- The writes to household_quests live with its other writes in quests.sql.

-- name: ListWordOfTheDayQuests :many
-- The household's Word of the Day quests, one per picked kid, oldest first.
SELECT id, for_member_id, points, streak_bonus
FROM household_quests
WHERE household_id = sqlc.arg(household_id) AND word_of_the_day
ORDER BY created_at, id;

-- name: ListWordsOfTheDay :many
-- Today's word (household-local date at NOW()) for each listed quest that is
-- a Word of the Day quest of the household (word_of_the_day_id). A quest
-- whose kid has neither a word age nor a birthday, or whose age has no
-- words, has no row. The word age, when set, stands in for the birthday's age.
SELECT q.id AS quest_id, w.word, w.part_of_speech, w.definition
FROM household_quests q
JOIN households h ON h.id = q.household_id
JOIN family_members m ON m.household_id = q.household_id AND m.id = q.for_member_id
JOIN vocabulary_words w ON w.id = word_of_the_day_id(m.id, m.birthday, m.word_age, h.timezone, NOW())
WHERE q.household_id = sqlc.arg(household_id) AND q.word_of_the_day
  AND q.id = ANY(sqlc.arg(quest_ids)::uuid[]);

-- name: LockWordOfTheDayMembers :many
-- Locks the listed members of the household, in id order (the order every
-- transaction that locks several member rows takes them in), and returns
-- each with their name, birthday and word age. An id of another household (or none)
-- matches no row.
SELECT id, name, birthday, word_age
FROM family_members
WHERE household_id = sqlc.arg(household_id) AND id = ANY(sqlc.arg(member_ids)::uuid[])
ORDER BY id
FOR UPDATE;

-- name: MemberHasWordOfTheDay :one
-- Whether the member has a Word of the Day quest in the household.
SELECT EXISTS (
    SELECT 1 FROM household_quests
    WHERE household_id = sqlc.arg(household_id) AND word_of_the_day
      AND for_member_id = sqlc.arg(member_id)::uuid
) AS has;
