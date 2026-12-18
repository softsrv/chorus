-- 000037_word_of_the_day_age.down.sql
-- The function goes first (nothing in the schema depends on it), then the
-- column. The four-argument word_of_the_day_id was never touched.
DROP FUNCTION word_of_the_day_id(UUID, DATE, INT, TEXT, TIMESTAMPTZ);

ALTER TABLE family_members DROP COLUMN word_age;
