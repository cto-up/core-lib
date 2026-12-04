-- +goose Up
-- Whether an organization's own account still sends (office#499). Counted on
-- the row, so that two replicas tell its administrators once.
ALTER TABLE core_organization_email
    -- Emails the server refused in a row, a refused login counting for three.
    ADD COLUMN strikes INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN failing_since TIMESTAMPTZ,
    ADD COLUMN last_error TEXT,
    ADD COLUMN last_answer TEXT,
    ADD COLUMN not_sent INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN alerted_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE core_organization_email
    DROP COLUMN IF EXISTS strikes, DROP COLUMN IF EXISTS failing_since, DROP COLUMN IF EXISTS last_error,
    DROP COLUMN IF EXISTS last_answer, DROP COLUMN IF EXISTS not_sent, DROP COLUMN IF EXISTS alerted_at;
