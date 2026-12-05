-- +goose Up
-- An organization may send its members' account emails too (office#523).
ALTER TABLE core_organization_email ADD COLUMN account_emails BOOLEAN NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE core_organization_email DROP COLUMN account_emails;
