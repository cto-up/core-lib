-- +goose Up
-- What came back after the relay took an email (office#504), and the emails
-- that were not sent on purpose.
ALTER TABLE core_email_deliveries DROP CONSTRAINT core_email_deliveries_status_check;
ALTER TABLE core_email_deliveries ADD CONSTRAINT core_email_deliveries_status_check
    CHECK (status IN ('accepted', 'rejected', 'failed', 'bounced', 'complained', 'suppressed'));

CREATE INDEX idx_core_email_deliveries_message ON core_email_deliveries (message_id)
    WHERE message_id IS NOT NULL;
CREATE INDEX idx_core_email_deliveries_platform ON core_email_deliveries (created_at)
    WHERE account = 'system';

-- The platform's sender, one row. Shared by every replica.
CREATE TABLE core_mail_sender (
    id BOOLEAN PRIMARY KEY DEFAULT true CHECK (id),
    -- The week's figures count from here at the earliest: "Open again" moves it.
    counted_from TIMESTAMPTZ NOT NULL DEFAULT 'epoch',
    warned_at TIMESTAMPTZ,
    stopped_at TIMESTAMPTZ,
    stopped_reason TEXT CHECK (stopped_reason IN ('bounces', 'complaints', 'person')),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO core_mail_sender DEFAULT VALUES;

-- +goose Down
DROP TABLE IF EXISTS core_mail_sender;
DROP INDEX IF EXISTS idx_core_email_deliveries_platform;
DROP INDEX IF EXISTS idx_core_email_deliveries_message;
DELETE FROM core_email_deliveries WHERE status IN ('bounced', 'complained', 'suppressed');
ALTER TABLE core_email_deliveries DROP CONSTRAINT core_email_deliveries_status_check;
ALTER TABLE core_email_deliveries ADD CONSTRAINT core_email_deliveries_status_check
    CHECK (status IN ('accepted', 'rejected', 'failed'));
