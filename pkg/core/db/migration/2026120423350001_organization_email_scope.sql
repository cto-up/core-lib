-- +goose Up
-- A sender of its own for one product's emails (office#501). '' is the
-- organization's, used by every product that has none.
ALTER TABLE core_organization_email
    ADD COLUMN scope TEXT NOT NULL DEFAULT '' CHECK (scope IN ('', 'office', 'lms', 'care', 'agent')),
    DROP CONSTRAINT core_organization_email_pkey,
    ADD PRIMARY KEY (tenant_id, scope);

-- +goose Down
DELETE FROM core_organization_email WHERE scope <> '';
ALTER TABLE core_organization_email
    DROP CONSTRAINT core_organization_email_pkey,
    DROP COLUMN scope,
    ADD PRIMARY KEY (tenant_id);
