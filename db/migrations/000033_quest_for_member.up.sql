-- 000033_quest_for_member.up.sql
-- "Just for" quests: a quest may be restricted to one family member, who is
-- then the only member who can accept it or be scheduled for it. The
-- restriction is not a claim: the quest still waits in the pool until that
-- member accepts it. Expand only: every existing quest gets NULL (anyone can
-- take it), so no existing accept, share or schedule changes.

-- 1. The member the quest is for; NULL is anyone. The key is composite, so a
--    quest can only be for a member of its own household, and removing that
--    member deletes the quests that were just for them.
ALTER TABLE household_quests
    ADD COLUMN for_member_id UUID;

ALTER TABLE household_quests
    ADD CONSTRAINT household_quests_for_member_fkey
        FOREIGN KEY (household_id, for_member_id)
        REFERENCES family_members (household_id, id)
        ON DELETE CASCADE,
    -- 2. A quest that is just for one member is never shareable.
    ADD CONSTRAINT household_quests_for_member_not_shareable_check
        CHECK (for_member_id IS NULL OR NOT shareable);

-- 3. The foreign key's lookups when a member is removed.
CREATE INDEX household_quests_for_member_idx
    ON household_quests (household_id, for_member_id)
    WHERE for_member_id IS NOT NULL;
