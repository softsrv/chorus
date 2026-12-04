-- 000031_quest_events.down.sql
-- Drops the constraints, the columns, then the functions the up added.
ALTER TABLE household_quests
    DROP CONSTRAINT household_quests_event_dates_order_check,
    DROP CONSTRAINT household_quests_event_dates_together_check;

ALTER TABLE household_quests
    DROP COLUMN event_end_date,
    DROP COLUMN event_start_date;

DROP FUNCTION quest_event_state(DATE, DATE, TEXT, TIMESTAMPTZ);
DROP FUNCTION quest_event_end_at(DATE, TEXT);
DROP FUNCTION quest_event_day_start(DATE, TEXT);
