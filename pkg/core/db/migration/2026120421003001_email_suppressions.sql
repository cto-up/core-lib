-- +goose Up
-- Addresses the platform does not write to (office#505): one that does not
-- exist, or whose owner reported an email as spam. Never the plain address.
CREATE TABLE core_email_suppressions (
    -- '' for a complaint: it counts for every organization.
    tenant_id TEXT NOT NULL,
    recipient_hmac BYTEA NOT NULL,
    reason TEXT NOT NULL CHECK (reason IN ('bounced', 'complained')),
    since TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, recipient_hmac)
);
ALTER TABLE core_email_deliveries ADD COLUMN suppressed_since TIMESTAMPTZ;

-- +goose Down
ALTER TABLE core_email_deliveries DROP COLUMN IF EXISTS suppressed_since;
DROP TABLE IF EXISTS core_email_suppressions;
