-- name: SuppressEmailAddress :exec
INSERT INTO core_email_suppressions (tenant_id, recipient_hmac, reason) VALUES (@tenant_id, @recipient_hmac, @reason)
ON CONFLICT (tenant_id, recipient_hmac) DO UPDATE SET reason = EXCLUDED.reason, since = EXCLUDED.since
WHERE EXCLUDED.reason = 'complained' AND core_email_suppressions.reason = 'bounced';

-- name: ListEmailSuppressions :many
-- What holds an email back: a bounce in its organization, a complaint anywhere.
SELECT recipient_hmac, reason, since FROM core_email_suppressions
WHERE (tenant_id = @tenant_id AND recipient_hmac = ANY(@tenant_hmacs::bytea[]))
   OR (tenant_id = '' AND recipient_hmac = ANY(@platform_hmacs::bytea[])
       AND (reason = 'complained' OR @tenant_id = ''));

-- name: CountRecentEmailsTo :one
-- What left for an address since a moment, of the given kinds.
SELECT count(*)::bigint FROM core_email_deliveries
WHERE tenant_id IS NOT DISTINCT FROM sqlc.narg(tenant_id)::text
  AND recipient_hmac = @recipient_hmac AND kind = ANY(@kinds::text[])
  AND status IN ('accepted', 'bounced', 'complained') AND created_at >= @since;

-- name: GetEmailDelivery :one
SELECT * FROM core_email_deliveries WHERE id = @id AND tenant_id = @tenant_id::text;

-- name: AllowEmailAddress :execrows
-- A complaint is never lifted by an administrator.
DELETE FROM core_email_suppressions
WHERE tenant_id = @tenant_id AND recipient_hmac = @recipient_hmac AND reason = 'bounced';
