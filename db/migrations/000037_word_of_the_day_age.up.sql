-- 000037_word_of_the_day_age.up.sql
-- A grown-up's "word of the day age" for a family member: when set, the
-- member's daily word is picked for that age instead of the age their
-- birthday gives. It changes nothing else (stars, quest age ranges and the
-- birthdays list all keep the real age). Expand only: the column is nullable
-- (NULL = the real age) and the new picker is an overload, so the previous
-- revision, still serving during the deploy overlap, keeps working: it never
-- writes the column and keeps calling the four-argument word_of_the_day_id,
-- which this migration leaves as it is.

-- 1. The word age, in the vocabulary's own range (000034's ages CHECK).
ALTER TABLE family_members
    ADD COLUMN word_age INT NULL CHECK (word_age BETWEEN 5 AND 18);

-- 2. word_of_the_day_id with the word age: the same rule as the four-argument
--    function, except that the age is word_age when it is set, and otherwise
--    the birthday's whole years clamped to 5 to 18. A member with a word age
--    and no birthday gets a word; with neither, no word (NULL). With a NULL
--    word_age it returns what the four-argument function returns.
--
--    STABLE, not IMMUTABLE: it reads vocabulary_words.
CREATE FUNCTION word_of_the_day_id(member_id UUID, birthday DATE, word_age INT, tz TEXT, at TIMESTAMPTZ)
RETURNS INT
LANGUAGE sql STABLE PARALLEL SAFE
AS $$
    WITH d AS (
        SELECT (at AT TIME ZONE tz)::date AS day,
               COALESCE(
                   word_age,
                   LEAST(GREATEST(date_part('year', age((at AT TIME ZONE tz)::date, birthday))::int, 5), 18)
               ) AS age
        WHERE birthday IS NOT NULL OR word_age IS NOT NULL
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
