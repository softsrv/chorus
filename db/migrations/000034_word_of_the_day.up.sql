-- 000034_word_of_the_day.up.sql
-- Word of the Day: a vocabulary list, a daily quest per picked kid, and the
-- one rule that says which word a kid gets on a day. Expand only: the new
-- quest column defaults to false and the completion column to NULL, so
-- nothing the running app reads or writes changes. The words themselves are
-- loaded by the next migration (000035), and later lists by later ones.

-- 1. The vocabulary. ages lists every age (5 to 18) the word suits; a kid
--    draws only from words tagged with their own age. word is unique, so a
--    later list can upsert on it.
CREATE TABLE vocabulary_words (
    id             INT  GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    word           TEXT NOT NULL UNIQUE
        CHECK (word <> '' AND length(word) <= 60),
    part_of_speech TEXT NOT NULL
        CHECK (part_of_speech IN ('noun', 'verb', 'adjective', 'adverb', 'preposition',
                                  'conjunction', 'pronoun', 'interjection')),
    definition     TEXT NOT NULL
        CHECK (definition <> '' AND length(definition) <= 500),
    ages           INT[] NOT NULL
        CHECK (cardinality(ages) >= 1
               AND ages <@ ARRAY[5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18])
);

-- The pool lookup: every word tagged with one age (ages @> ARRAY[age]).
CREATE INDEX vocabulary_words_ages_idx ON vocabulary_words USING GIN (ages);

-- 2. A Word of the Day quest: one per picked kid, just for that kid, daily,
--    never shareable and never a special event. Its name and notes never
--    change; the word is worked out when it is read (word_of_the_day_id), so
--    nothing is written per household at midnight.
ALTER TABLE household_quests
    ADD COLUMN word_of_the_day BOOLEAN NOT NULL DEFAULT false,
    ADD CONSTRAINT household_quests_word_of_the_day_check
        CHECK (NOT word_of_the_day
               OR (for_member_id IS NOT NULL AND NOT shareable
                   AND repeat_days = 1 AND event_start_date IS NULL));

-- At most one per kid, and the settings read and the reconcile's lookups.
CREATE UNIQUE INDEX household_quests_word_of_the_day_idx
    ON household_quests (household_id, for_member_id)
    WHERE word_of_the_day;

-- 3. The word a Word of the Day completion was marked done with, copied as
--    text, so the grown-up approves the word the kid used even after the
--    day (or the list) has moved on. NULL on every other completion.
ALTER TABLE quest_completions
    ADD COLUMN word TEXT CHECK (length(word) <= 60);

-- 4. word_of_the_day_id: the vocabulary_words id a member gets on the
--    household-local date of at in tz, or NULL when the member has no
--    birthday or no word suits their age.
--
--    The age is whole years from birthday to that local date (as
--    quest_member_age reckons it, but at at rather than now), clamped to the
--    list's 5 to 18. The pool is every word tagged with that age. Day n
--    (days since 2000-01-01) picks place n mod size in an order shuffled per
--    member and per pass (n div size): a kid sees every word in the pool once
--    before any repeats, siblings get different orders, and each pass is
--    reshuffled. Adding words changes the size, so the order moves on to a
--    new shuffle; nothing is stored, so nothing needs fixing up.
--
--    STABLE, not IMMUTABLE: it reads vocabulary_words.
CREATE FUNCTION word_of_the_day_id(member_id UUID, birthday DATE, tz TEXT, at TIMESTAMPTZ)
RETURNS INT
LANGUAGE sql STABLE PARALLEL SAFE
AS $$
    WITH d AS (
        SELECT (at AT TIME ZONE tz)::date AS day,
               LEAST(GREATEST(date_part('year', age((at AT TIME ZONE tz)::date, birthday))::int, 5), 18) AS age
        WHERE birthday IS NOT NULL
    ), pool AS (
        SELECT w.id, (d.day - DATE '2000-01-01') AS n
        FROM vocabulary_words w, d
        WHERE w.ages @> ARRAY[d.age]
    ), sized AS (
        SELECT p.id, p.n, count(*) OVER () AS size FROM pool p
    ), ranked AS (
        SELECT s.id,
               row_number() OVER (
                   ORDER BY md5(member_id::text || ':' || (s.n / s.size)::text || ':' || s.id::text), s.id
               ) - 1 AS place,
               ((s.n % s.size) + s.size) % s.size AS wanted
        FROM sized s
    )
    SELECT r.id FROM ranked r WHERE r.place = r.wanted
$$;
