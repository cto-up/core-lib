-- +goose Up
-- An AI agent as a member of one organisation: no email, no sign-in (office#520).
ALTER TABLE core_users ADD COLUMN kind VARCHAR(10) NOT NULL DEFAULT 'person'
    CHECK (kind IN ('person', 'agent'));

-- +goose Down
ALTER TABLE core_users DROP COLUMN kind;
