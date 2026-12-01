-- 000027_household_vacations.up.sql
-- Vacation mode. Adds two tables, one function and one nullable column; no existing table is
-- otherwise altered and no function is replaced.
--
-- EXCEPTION to the usual practice of running migrations before upgrading the app: the upgrade for
-- this migration is a short no-overlap deploy. Stop the old app, run 000027, start the new app.
-- The old app does not know quest_completions.streak_run_count, and the new reject reads it, so
-- old and new binaries must never serve at the same time around this migration. Completions
-- recorded before it keep streak_run_count NULL (legacy: no saved count, no vacation in their
-- history); nothing is backfilled. Rollback is the reverse: stop the new app, run the down step,
-- start the old app.

-- 1. A vacation: the household-local dates start_date through end_date,
--    both included, in households.timezone.
CREATE TABLE household_vacations (
    id           UUID        PRIMARY KEY,
    household_id UUID        NOT NULL REFERENCES households(id) ON DELETE CASCADE,
    start_date   DATE        NOT NULL,
    end_date     DATE        NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (end_date >= start_date),
    UNIQUE (household_id, id)
);

CREATE INDEX household_vacations_household_start_date_idx
    ON household_vacations (household_id, start_date);

-- 2. The members on a vacation. Both references are composite, so a row can
--    only name a vacation and a member of its own household, and deleting
--    either removes the membership.
CREATE TABLE household_vacation_members (
    household_id UUID NOT NULL,
    vacation_id  UUID NOT NULL,
    member_id    UUID NOT NULL,
    PRIMARY KEY (vacation_id, member_id),
    FOREIGN KEY (household_id, vacation_id)
        REFERENCES household_vacations (household_id, id)
        ON DELETE CASCADE,
    FOREIGN KEY (household_id, member_id)
        REFERENCES family_members (household_id, id)
        ON DELETE CASCADE
);

-- The expiry function and a member's removal look memberships up by member.
CREATE INDEX household_vacation_members_household_member_idx
    ON household_vacation_members (household_id, member_id);

-- 3. The expiry a mark-done judges a streak by. p_expires_at is the stored
--    expiry (quest_streak_expires_at, unchanged) and p_last_done_at the
--    done_at it was computed from. A vacation of the member that starts on or
--    before the household-local date of the expiry (the first day a
--    mark-done would reset the streak) and ends on or after the
--    household-local date of p_last_done_at gives the member a fresh window:
--    local midnight starting end_date + 2*R + 1 days, R being the quest's
--    repeat_days. A vacation that ended before the previous completion never
--    applies: it is older than the streak step the expiry belongs to. The
--    effective expiry is the later of the stored one and the vacation-derived
--    one, so a vacation never shortens a window. The household's timezone and
--    the quest's repeat_days are the current values, not those at the
--    mark-done that stored the expiry. The extension is repeated, because a
--    later vacation that starts within the extended window extends it again;
--    each pass strictly increases the expiry, so the loop ends. Nothing
--    applies: the input is returned unchanged. Nothing is stored: deleting a
--    vacation takes its protection away at once.
CREATE FUNCTION quest_streak_effective_expiry(
    p_household_id UUID, p_member_id UUID, p_quest_id UUID,
    p_last_done_at TIMESTAMPTZ, p_expires_at TIMESTAMPTZ
)
RETURNS TIMESTAMPTZ
LANGUAGE plpgsql STABLE
AS $$
DECLARE
    v_tz     TEXT;
    v_repeat INT;
    v_expiry TIMESTAMPTZ := p_expires_at;
    v_next   TIMESTAMPTZ;
BEGIN
    SELECT h.timezone, q.repeat_days INTO v_tz, v_repeat
    FROM households h
    JOIN household_quests q ON q.household_id = h.id
    WHERE h.id = p_household_id AND q.id = p_quest_id;
    IF NOT FOUND THEN
        RETURN p_expires_at;
    END IF;
    LOOP
        SELECT MAX((v.end_date + (2 * v_repeat + 1))::timestamp AT TIME ZONE v_tz) INTO v_next
        FROM household_vacations v
        JOIN household_vacation_members vm
          ON vm.household_id = v.household_id AND vm.vacation_id = v.id
        WHERE v.household_id = p_household_id AND vm.member_id = p_member_id
          AND v.start_date <= (v_expiry AT TIME ZONE v_tz)::date
          AND v.end_date >= (p_last_done_at AT TIME ZONE v_tz)::date;
        EXIT WHEN v_next IS NULL OR v_next <= v_expiry;
        v_expiry := v_next;
    END LOOP;
    RETURN v_expiry;
END;
$$;

-- 4. A completion's saved live place in the member's running streak.
--    streak_count is the award snapshot (what mark-done stored and its
--    approval pays from, never rewritten once approved); streak_run_count is
--    the count a reject steps later completions from. Mark-done writes both
--    alike for the member who marked it done, and it is trusted only for that
--    member. NULL means legacy: the completion was recorded before this
--    migration (or before streaks), or it was handed to another member when
--    its marker was removed (the count belonged to the leaving member). It is
--    never reconstructed: a reject replays NULL rows exactly as before
--    vacations, and never reads a legacy streak_count (an approved one can be
--    stale) as a live count. A rejected or cancelled completion keeps the
--    value it had; no query reads it.
ALTER TABLE quest_completions
    ADD COLUMN streak_run_count INT CHECK (streak_run_count >= 1);
