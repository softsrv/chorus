-- 000031_quest_events.up.sql
-- Special event quests: an optional household-local date window on a quest.
-- Expand-only: both columns are nullable and every existing quest keeps NULL
-- (a normal quest), so nothing that reads or writes quests today changes.

-- 1. The window rule, defined once beside quest_age_eligible (000018). Every
--    query that needs to know whether an event quest is open calls these;
--    nothing else restates the arithmetic.
--
--    quest_event_day_start: the FIRST instant of the local day d in tz, that
--    is the earliest instant whose local date is d or later. A plain
--    d AT TIME ZONE tz is wrong when the clock repeats local midnight (a
--    fall-back at 00:00, America/Havana 2025-11-02, picks the later pass) and
--    when a fall-back crosses the date line (America/St_Johns 2009-11-01: the
--    clock goes back from 00:31 to the previous day's 23:01, so midnight
--    happens at 02:30Z and again at 03:30Z, and the day began at 02:30Z). It
--    reads no transition shape; it searches candidate instants.
--      Samples: the offset of tz from UTC at every whole hour from 36 hours
--      before to 36 hours after d's UTC midnight (73 lookups). Assumption: an
--      offset stays in force for at least one sample step, so a window holds
--      at most one transition per step.
--      A candidates: for every sampled offset o, the instant at which the
--      local clock reads d 00:00 under o (UTC midnight of d minus o).
--      B candidates: for every adjacent sample pair whose offset rises (the
--      clock jumped forward), the first whole second with the new offset,
--      found by bisection (3600 seconds: at most 12 halvings).
--      The result is the earliest candidate whose local date is d or later.
--      Why exact: the earliest such instant is either one where the local
--      clock reads d 00:00 under the offset then in force (an A candidate) or
--      one where a forward jump lands on a date of d or later (a B
--      candidate); every other candidate is itself an instant with local date
--      d or later, so the minimum is never earlier than the truth. All the
--      arithmetic is in epoch seconds, so the result never depends on the
--      session TimeZone (no day-part interval touches a timestamptz), which
--      IMMUTABLE requires. Both ends of the window use this function.
CREATE FUNCTION quest_event_day_start(d DATE, tz TEXT)
RETURNS TIMESTAMPTZ
LANGUAGE plpgsql IMMUTABLE STRICT PARALLEL SAFE
AS $$
DECLARE
    base BIGINT := extract(epoch FROM (d::timestamp AT TIME ZONE 'UTC'))::bigint;
    offs BIGINT[];
    best BIGINT;
    cand BIGINT;
    lo   BIGINT;
    hi   BIGINT;
    mid  BIGINT;
    mid_off BIGINT;
BEGIN
    SELECT array_agg(extract(epoch FROM (to_timestamp(base + g.i * 3600) AT TIME ZONE tz
                                         - to_timestamp(base + g.i * 3600) AT TIME ZONE 'UTC'))::bigint
                     ORDER BY g.i)
    INTO offs
    FROM generate_series(-36, 36) AS g(i);

    FOR k IN 1..73 LOOP
        cand := base - offs[k];
        IF (to_timestamp(cand) AT TIME ZONE tz)::date >= d AND (best IS NULL OR cand < best) THEN
            best := cand;
        END IF;
    END LOOP;

    FOR k IN 1..72 LOOP
        IF offs[k + 1] > offs[k] THEN
            lo := base + (k - 37) * 3600;
            hi := lo + 3600;
            FOR n IN 1..12 LOOP
                EXIT WHEN hi - lo <= 1;
                mid := (lo + hi) / 2;
                mid_off := extract(epoch FROM (to_timestamp(mid) AT TIME ZONE tz
                                               - to_timestamp(mid) AT TIME ZONE 'UTC'))::bigint;
                IF mid_off = offs[k] THEN
                    lo := mid;
                ELSE
                    hi := mid;
                END IF;
            END LOOP;
            IF (to_timestamp(hi) AT TIME ZONE tz)::date >= d AND (best IS NULL OR hi < best) THEN
                best := hi;
            END IF;
        END IF;
    END LOOP;

    IF best IS NULL THEN
        RAISE EXCEPTION 'no first instant of % in %', d, tz;
    END IF;
    RETURN to_timestamp(best);
END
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
