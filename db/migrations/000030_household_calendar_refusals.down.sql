ALTER TABLE household_calendars
    DROP CONSTRAINT household_calendars_refusal_together_check,
    DROP CONSTRAINT household_calendars_refusal_credential_check,
    DROP CONSTRAINT household_calendars_refusal_owner_check,
    DROP CONSTRAINT household_calendars_refusal_cause_check;

ALTER TABLE household_calendars
    DROP COLUMN refusal_credential,
    DROP COLUMN refusal_owner,
    DROP COLUMN refusal_cause;
