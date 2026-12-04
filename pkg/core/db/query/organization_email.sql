-- name: GetOrganizationEmail :one
SELECT * FROM core_organization_email WHERE tenant_id = @tenant_id AND scope = @scope;

-- name: ListOrganizationEmails :many
SELECT * FROM core_organization_email WHERE tenant_id = @tenant_id ORDER BY scope;

-- name: LockOrganizationEmail :one
-- The organization's row, made if there is none, until the transaction ends.
INSERT INTO core_organization_email (tenant_id, scope, updated_by) VALUES (@tenant_id, @scope, @updated_by)
ON CONFLICT (tenant_id, scope) DO UPDATE SET updated_at = now()
RETURNING *;

-- name: SaveOrganizationEmail :exec
UPDATE core_organization_email SET
    connection_id = @connection_id, pending_id = @pending_id, pending_code_hmac = @pending_code_hmac,
    pending_expires_at = @pending_expires_at, pending_attempts = @pending_attempts, owned_ids = @owned_ids,
    reply_to = @reply_to, confirmed_at = @confirmed_at, tests_since = @tests_since, tests_sent = @tests_sent,
    daily_max = @daily_max, sent_on = @sent_on, sent_today = @sent_today, updated_by = @updated_by
WHERE tenant_id = @tenant_id AND scope = @scope;

-- name: ForgetOwnedConnection :exec
UPDATE core_organization_email SET owned_ids = array_remove(owned_ids, @connection_id::text)
WHERE tenant_id = @tenant_id;

-- name: ConnectionCarriesOrganizationEmail :one
SELECT EXISTS (SELECT 1 FROM core_organization_email WHERE tenant_id = @tenant_id
    AND (connection_id = @connection_id::text OR (pending_id = @connection_id::text AND pending_expires_at > now())));

-- name: GetUserAddress :one
SELECT email::text FROM core_users WHERE id = @id AND email IS NOT NULL;

-- name: OrganizationEmailRefused :exec
UPDATE core_organization_email SET
    strikes = strikes + @added::int, failing_since = COALESCE(failing_since, @moment::timestamptz),
    last_error = @last_error::text, last_answer = sqlc.narg(last_answer)::text, not_sent = not_sent + 1
WHERE tenant_id = @tenant_id AND connection_id = @connection_id::text;

-- name: ClaimOrganizationEmailAlert :many
-- One caller gets the rows, one for each scope that uses the account: the one
-- that tells the administrators.
UPDATE core_organization_email SET alerted_at = @moment
WHERE tenant_id = @tenant_id AND connection_id = @connection_id::text AND strikes >= @enough
  AND (alerted_at IS NULL OR alerted_at <= @quiet_since)
RETURNING scope;

-- name: OrganizationEmailWorks :exec
UPDATE core_organization_email SET
    strikes = 0, failing_since = NULL, last_error = NULL, last_answer = NULL, not_sent = 0, alerted_at = NULL
WHERE tenant_id = @tenant_id AND connection_id = @connection_id::text AND strikes > 0;

-- name: ListTenantAdministrators :many
SELECT DISTINCT u.email::text FROM core_user_tenant_memberships m
JOIN core_users u ON u.id = m.user_id
WHERE m.tenant_id = @tenant_id AND m.status = 'active' AND u.email IS NOT NULL
  AND m.roles && ARRAY['CUSTOMER_ADMIN', 'ADMIN']::text[];

-- name: LockOrganizationEmailAccount :many
SELECT scope, daily_max, sent_on, sent_today, limit_told_on FROM core_organization_email
WHERE tenant_id = @tenant_id AND connection_id = @connection_id::text ORDER BY scope FOR UPDATE;

-- name: CountOrganizationEmails :exec
UPDATE core_organization_email SET sent_on = @today::date, sent_today = @sent_today, limit_told_on = sqlc.narg(limit_told_on)
WHERE tenant_id = @tenant_id AND connection_id = @connection_id::text;

-- name: ReleaseOrganizationEmails :exec
-- Reserved, and then refused by the server.
UPDATE core_organization_email SET sent_today = GREATEST(sent_today - @released::int, 0)
WHERE tenant_id = @tenant_id AND connection_id = @connection_id::text AND sent_on = @today::date;

-- name: CountEmailsByAccount :one
SELECT count(*) FROM core_email_deliveries
WHERE tenant_id = @tenant_id::text AND account = @account AND created_at >= @since
  AND status IN ('accepted', 'bounced', 'complained');
