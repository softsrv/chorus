-- 000034_word_of_the_day.down.sql
-- Word of the Day quests become ordinary "just for" daily quests; their
-- completions lose the copied word.
DROP FUNCTION word_of_the_day_id(UUID, DATE, TEXT, TIMESTAMPTZ);

ALTER TABLE quest_completions DROP COLUMN word;

DROP INDEX household_quests_word_of_the_day_idx;

ALTER TABLE household_quests
    DROP CONSTRAINT household_quests_word_of_the_day_check,
    DROP COLUMN word_of_the_day;

DROP TABLE vocabulary_words;
