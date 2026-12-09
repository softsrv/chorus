-- The IANA time zone the client reported at sign-up (the browser's, on the
-- web). An email sign-up gets its household only at its first verified
-- sign-in, so the zone waits here until provisionFirstHousehold creates the
-- household with it. NULL (not reported, or an account from before this
-- column) provisions the household on UTC. The service checks the name
-- (time.LoadLocation); the CHECK only bounds what can be stored.
ALTER TABLE users ADD COLUMN signup_timezone TEXT;

ALTER TABLE users
    ADD CONSTRAINT users_signup_timezone_check
        CHECK (char_length(signup_timezone) BETWEEN 1 AND 64);
