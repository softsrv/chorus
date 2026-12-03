-- 000031_quest_events.up.sql
-- Special event quests: an optional household-local date window on a quest.
-- Expand-only: both columns are nullable and every existing quest keeps NULL
-- (a normal quest), so nothing that reads or writes quests today changes.

-- 1. The window rule, defined once beside quest_age_eligible (000018). Every
--    query that needs to know whether an event quest is open calls these;
--    nothing else restates the arithmetic.
--
--    quest_event_day_start: the FIRST instant of the local day d in tz. A
--    plain d AT TIME ZONE tz picks the later of two instants when local
--    midnight repeats (a fall-back at 00:00, e.g. America/Havana on
--    2025-11-02), which would open a window, or close the day before it, an
--    hour late. The instant just before the candidate is read back in tz: when
--    it is still on day d the candidate is the second pass, and the day began
--    earlier by the step the local clock went back. When midnight does not
--    exist (a spring-forward at 00:00) the candidate is the transition itself,
--    already the first instant of the day. Both ends of the window use it.
CREATE FUNCTION quest_event_day_start(d DATE, tz TEXT)
RETURNS TIMESTAMPTZ
LANGUAGE sql IMMUTABLE PARALLEL SAFE
AS $$
    SELECT CASE
        WHEN ((c.at - interval '1 microsecond') AT TIME ZONE tz)::date = d
            THEN c.at - (((c.at - interval '1 microsecond') AT TIME ZONE tz) - (c.at AT TIME ZONE tz) + interval '1 microsecond')
        ELSE c.at
    END
    FROM (SELECT d::timestamp AT TIME ZONE tz AS at) c
$$;

--    quest_event_end_at: the instant the window closes, the first instant of
--    the day after event_end in tz (the window includes the whole end day).
CREATE FUNCTION quest_event_end_at(event_end DATE, tz TEXT)
RETURNS TIMESTAMPTZ
LANGUAGE sql IMMUTABLE PARALLEL SAFE
AS $$
    SELECT quest_event_day_start(event_end + 1, tz)
$$;

--    quest_event_state: 'none' for a quest with no dates; else 'before' until
--    the first instant of event_start in tz, 'open' from then until
--    quest_event_end_at, and 'ended' from that instant on.
CREATE FUNCTION quest_event_state(event_start DATE, event_end DATE, tz TEXT, at TIMESTAMPTZ)
RETURNS TEXT
LANGUAGE sql IMMUTABLE PARALLEL SAFE
AS $$
    SELECT CASE
        WHEN event_start IS NULL THEN 'none'
        WHEN at < quest_event_day_start(event_start, tz) THEN 'before'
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
