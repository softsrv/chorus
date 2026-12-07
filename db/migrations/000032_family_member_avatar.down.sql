-- Drops the constraints, then the columns the up added.
ALTER TABLE family_members
    DROP CONSTRAINT family_members_avatar_color_check,
    DROP CONSTRAINT family_members_avatar_buddy_check,
    DROP CONSTRAINT family_members_avatar_together_check;

ALTER TABLE family_members
    DROP COLUMN avatar_color,
    DROP COLUMN avatar_buddy;
