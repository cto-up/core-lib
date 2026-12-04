-- +goose Up
-- How many emails a day an organization lets leave by its own account
-- (office#502). Reserved here before an email leaves, and not counted from
-- core_email_deliveries, whose row comes after: two replicas would both pass.
ALTER TABLE core_organization_email
    ADD COLUMN daily_max INTEGER CHECK (daily_max > 0),
    -- Recipients on sent_on, a day in UTC, whoever sent by that account.
    ADD COLUMN sent_on DATE,
    ADD COLUMN sent_today INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN limit_told_on DATE;

-- +goose Down
ALTER TABLE core_organization_email
    DROP COLUMN IF EXISTS daily_max, DROP COLUMN IF EXISTS sent_on,
    DROP COLUMN IF EXISTS sent_today, DROP COLUMN IF EXISTS limit_told_on;
