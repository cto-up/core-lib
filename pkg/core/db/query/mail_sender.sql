-- name: GetMailSender :one
SELECT * FROM core_mail_sender;

-- name: LockMailSender :one
SELECT * FROM core_mail_sender FOR UPDATE;

-- name: WarnMailSender :exec
UPDATE core_mail_sender SET warned_at = now(), updated_at = now();

-- name: StopMailSender :exec
UPDATE core_mail_sender SET stopped_at = now(), stopped_reason = @reason, updated_at = now();

-- name: OpenMailSender :exec
UPDATE core_mail_sender
SET stopped_at = NULL, stopped_reason = NULL, warned_at = NULL, counted_from = now(), updated_at = now();

-- name: ListEmailDeliveriesByMessage :many
SELECT id, tenant_id, kind, account, recipient_hmac, status FROM core_email_deliveries
WHERE message_id = ANY(@message_ids::text[]);

-- name: MarkEmailDelivery :execrows
-- A complaint counts over a bounce; the same event twice changes nothing.
UPDATE core_email_deliveries SET status = @status
WHERE id = @id AND (status = 'accepted' OR (status = 'bounced' AND @status = 'complained'));

-- name: CountPlatformEmails :many
-- What left by the platform's sender, and what came back.
SELECT kind, COALESCE(tenant_id, '')::text AS tenant_id,
    count(*)::bigint AS sent,
    count(*) FILTER (WHERE status = 'bounced')::bigint AS bounced,
    count(*) FILTER (WHERE status = 'complained')::bigint AS complained
FROM core_email_deliveries
WHERE account = 'system' AND status IN ('accepted', 'bounced', 'complained') AND created_at >= @since
GROUP BY 1, 2;

-- name: ListConfirmedAddresses :many
-- The addresses whose owner has signed in. An account from before sign-ins
-- were stamped counts: its age is all there is to go by.
SELECT lower(email)::text FROM core_users
WHERE lower(email) = ANY(@addresses::text[])
  AND (last_seen_at IS NOT NULL OR created_at < @tracked_since);

-- name: ListSuperAdminAddresses :many
SELECT DISTINCT email::text FROM core_users
WHERE email IS NOT NULL AND COALESCE(roles, '{}') @> ARRAY['SUPER_ADMIN']::varchar[];

-- name: ListTenantNames :many
SELECT tenant_id, name FROM core_tenants WHERE tenant_id = ANY(@tenant_ids::text[]);
