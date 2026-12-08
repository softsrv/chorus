-- 000035_vocabulary_words.down.sql
-- Removes the Word of the Day vocabulary. Completions keep the word they
-- copied as text, so nothing else points at these rows.
DELETE FROM vocabulary_words;
