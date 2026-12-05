-- +goose Up
-- One sender per organization again: a sender per product (office#501) was
-- built before any customer asked for it, and is removed.
DELETE FROM core_organization_email WHERE scope <> '';
ALTER TABLE core_organization_email
    DROP CONSTRAINT core_organization_email_pkey,
    DROP COLUMN scope,
    ADD PRIMARY KEY (tenant_id);

-- +goose Down
ALTER TABLE core_organization_email
    ADD COLUMN scope TEXT NOT NULL DEFAULT '' CHECK (scope IN ('', 'office', 'lms', 'care', 'agent')),
    DROP CONSTRAINT core_organization_email_pkey,
    ADD PRIMARY KEY (tenant_id, scope);
