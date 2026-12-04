-- +goose Up
-- What the public forms that make the platform write to an address remember
-- (office#503). Shared state because every replica answers the same form.
CREATE TABLE core_human_checks_used (
    id         text        PRIMARY KEY,
    expires_at timestamptz NOT NULL
);

-- The addresses typed from one network, both as keyed hashes: the limit needs
-- to count them, not to know them. Rows are deleted an hour later.
CREATE TABLE core_public_mail_networks (
    network_hash bytea       NOT NULL,
    email_hash   bytea       NOT NULL,
    first_at     timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (network_hash, email_hash)
);
CREATE INDEX idx_core_public_mail_networks_first_at ON core_public_mail_networks (first_at);

-- +goose Down
DROP TABLE IF EXISTS core_public_mail_networks;
DROP TABLE IF EXISTS core_human_checks_used;
