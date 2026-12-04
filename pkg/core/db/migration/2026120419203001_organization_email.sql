-- +goose Up
-- The account an organization's email leaves by, when it chose its own
-- (office#492). The server and its password are a connection of the product's
-- integration store, resolved through a registered port: no foreign key.
CREATE TABLE core_organization_email (
    tenant_id TEXT PRIMARY KEY REFERENCES core_tenants (tenant_id) ON DELETE CASCADE,
    -- In use. NULL: the platform's sender.
    connection_id TEXT,
    -- Tested, its code not typed yet. Never used to send.
    pending_id TEXT,
    pending_code_hmac BYTEA,
    pending_expires_at TIMESTAMPTZ,
    pending_attempts INTEGER NOT NULL DEFAULT 0,
    -- The connections made by the settings page, which it deletes when replaced.
    owned_ids TEXT[] NOT NULL DEFAULT '{}',
    reply_to TEXT,
    confirmed_at TIMESTAMPTZ,
    -- Tests sent since tests_since, for the hourly limit.
    tests_since TIMESTAMPTZ,
    tests_sent INTEGER NOT NULL DEFAULT 0,
    updated_by TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE IF EXISTS core_organization_email;
