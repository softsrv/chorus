-- 000027_household_vacations.up.sql
-- Vacation mode. Expand only: one nullable column and a compatibility trigger are added, no existing
-- table is otherwise altered and no function is replaced.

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

-- 4. A completion's live place in the member's running streak. streak_count
--    is the award snapshot (what mark-done stored and its approval pays from,
--    never rewritten once approved); streak_run_count is the count a reject
--    steps later completions from. Mark-done writes both alike. On main a
--    reject rewrote a pending completion's streak_count but never an
--    approved one's, so streak_count of an approved row can be stale as a
--    live count and is never copied. NULL for completions marked done before
--    streaks, and for rejected or cancelled ones, which no reader looks at.
ALTER TABLE quest_completions
    ADD COLUMN streak_run_count INT CHECK (streak_run_count >= 1);

-- 5. Backfill: replay each (household, member, quest) chain of surviving
--    (pending or approved) completions since streaks existed, in
--    (done_at, id) order, with the rule main used: no vacation exists before
--    this migration, so a completion continues the run when its done_at is on
--    or before the previous one's quest_streak_expires_at, else starts at 1.
--    One set-based statement, the same window style as
--    RecomputeMemberQuestStreak; a household with no completions matches no
--    row. streak_count is not touched.
WITH chain AS (
    SELECT c.id, c.household_id, c.member_id, c.quest_id, c.done_at,
           quest_streak_expires_at(c.done_at, h.timezone, q.repeat_days) AS expires_at
    FROM quest_completions c
    JOIN household_quests q ON q.household_id = c.household_id AND q.id = c.quest_id
    JOIN households h ON h.id = c.household_id
    WHERE c.status IN ('pending', 'approved') AND c.streak_count IS NOT NULL
      AND c.member_id IS NOT NULL
), stepped AS (
    SELECT ch.id, ch.household_id, ch.member_id, ch.quest_id, ch.done_at,
           CASE WHEN ch.done_at <= LAG(ch.expires_at) OVER w THEN 0 ELSE 1 END AS starts
    FROM chain ch
    WINDOW w AS (PARTITION BY ch.household_id, ch.member_id, ch.quest_id ORDER BY ch.done_at, ch.id)
), runs AS (
    SELECT st.id, st.household_id, st.member_id, st.quest_id, st.done_at,
           SUM(st.starts) OVER (PARTITION BY st.household_id, st.member_id, st.quest_id
                                ORDER BY st.done_at, st.id) AS run
    FROM stepped st
), counted AS (
    SELECT r.id,
           (ROW_NUMBER() OVER (PARTITION BY r.household_id, r.member_id, r.quest_id, r.run
                               ORDER BY r.done_at, r.id))::int AS count
    FROM runs r
)
UPDATE quest_completions c
SET streak_run_count = k.count
FROM counted k
WHERE c.id = k.id;

-- 6. Compatibility with the old binary. Migrations run by hand before the app
--    is upgraded, so the old binary keeps serving for a while: its mark-done
--    inserts a pending row whose streak_count is its live position, and its
--    reject rewrites pending rows' streak_count, neither knowing
--    streak_run_count. This trigger keeps streak_run_count in step for those
--    writes: an insert that leaves it NULL takes streak_count, and an update
--    of a pending row that changes streak_count without setting
--    streak_run_count moves it to streak_count. The new code writes both
--    columns itself, so the trigger leaves its writes alone. It is the expand
--    step: a later migration may drop it once no old binary runs.
CREATE FUNCTION quest_completions_keep_run_count()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.streak_run_count IS NULL THEN
            NEW.streak_run_count := NEW.streak_count;
        END IF;
    ELSIF NEW.status = 'pending'
          AND NEW.streak_count IS DISTINCT FROM OLD.streak_count
          AND NEW.streak_run_count IS NOT DISTINCT FROM OLD.streak_run_count THEN
        NEW.streak_run_count := NEW.streak_count;
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER quest_completions_keep_run_count
    BEFORE INSERT OR UPDATE ON quest_completions
    FOR EACH ROW EXECUTE FUNCTION quest_completions_keep_run_count();
