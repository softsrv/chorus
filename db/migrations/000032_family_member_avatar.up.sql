-- A family member's chosen avatar: a buddy (an emoji) and a color name. Both
-- are NULL until the member picks one; clients then draw a default derived
-- from the member id. The service checks both against the allowed sets
-- (internal/app/avatar.go); these CHECKs only bound what can be stored.
ALTER TABLE family_members
    ADD COLUMN avatar_buddy TEXT,
    ADD COLUMN avatar_color TEXT;

ALTER TABLE family_members
    ADD CONSTRAINT family_members_avatar_together_check
        CHECK ((avatar_buddy IS NULL) = (avatar_color IS NULL)),
    ADD CONSTRAINT family_members_avatar_buddy_check
        CHECK (char_length(avatar_buddy) BETWEEN 1 AND 8),
    ADD CONSTRAINT family_members_avatar_color_check
        CHECK (avatar_color ~ '^[a-z]{1,20}$');
