-- 000027_household_vacations.down.sql

ALTER TABLE quest_completions DROP COLUMN streak_run_count;

DROP FUNCTION quest_streak_effective_expiry(UUID, UUID, UUID, TIMESTAMPTZ, TIMESTAMPTZ);
DROP INDEX household_vacation_members_household_member_idx;
DROP TABLE household_vacation_members;
DROP INDEX household_vacations_household_start_date_idx;
DROP TABLE household_vacations;
