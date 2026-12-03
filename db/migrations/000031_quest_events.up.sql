-- 000031_quest_events.up.sql
-- Special event quests: an optional household-local date window on a quest.
-- Expand-only: both columns are nullable and every existing quest keeps NULL
-- (a normal quest), so nothing that reads or writes quests today changes.

-- 1. The window rule, defined once beside quest_age_eligible (000018). Every
--    query that needs to know whether an event quest is open calls these;
--    nothing else restates the arithmetic.
--
--    quest_event_end_at: the instant the window closes, household-local 00:00
--    of the day after event_end in tz (the window includes the whole end day).
CREATE FUNCTION quest_event_end_at(event_end DATE, tz TEXT)
RETURNS TIMESTAMPTZ
LANGUAGE sql IMMUTABLE PARALLEL SAFE
AS $$
    SELECT (event_end + 1)::timestamp AT TIME ZONE tz
$$;

--    quest_event_state: 'none' for a quest with no dates; else 'before' until
--    household-local 00:00 of event_start, 'open' from then until
--    quest_event_end_at, and 'ended' from that instant on.
CREATE FUNCTION quest_event_state(event_start DATE, event_end DATE, tz TEXT, at TIMESTAMPTZ)
RETURNS TEXT
LANGUAGE sql IMMUTABLE PARALLEL SAFE
AS $$
    SELECT CASE
        WHEN event_start IS NULL THEN 'none'
        WHEN at < event_start::timestamp AT TIME ZONE tz THEN 'before'
        WHEN at < quest_event_end_at(event_end, tz) THEN 'open'
        ELSE 'ended'
    END
$$;

-- 2. The window's dates: both or neither, a single day when equal.
ALTER TABLE household_quests
    ADD COLUMN event_start_date DATE,
    ADD COLUMN event_end_date DATE,
    ADD CONSTRAINT household_quests_event_dates_together_check
        CHECK ((event_start_date IS NULL) = (event_end_date IS NULL)),
    ADD CONSTRAINT household_quests_event_dates_order_check
        CHECK (event_end_date >= event_start_date);
