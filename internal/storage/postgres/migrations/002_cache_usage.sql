-- Requests answered from the cache cost nothing; saved_micros is what they
-- would have cost, so reports can show what the cache is worth.
ALTER TABLE usage_events
    ADD COLUMN cache        TEXT   NOT NULL DEFAULT '',
    ADD COLUMN saved_micros BIGINT NOT NULL DEFAULT 0;
