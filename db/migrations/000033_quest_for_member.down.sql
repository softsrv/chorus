-- 000033_quest_for_member.down.sql
-- Every quest is open to anyone again; the restriction is dropped.
DROP INDEX IF EXISTS household_quests_for_member_idx;

ALTER TABLE household_quests
    DROP CONSTRAINT IF EXISTS household_quests_for_member_not_shareable_check,
    DROP CONSTRAINT IF EXISTS household_quests_for_member_fkey,
    DROP COLUMN IF EXISTS for_member_id;
