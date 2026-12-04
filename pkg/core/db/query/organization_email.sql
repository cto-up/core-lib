-- name: GetOrganizationEmail :one
SELECT * FROM core_organization_email WHERE tenant_id = @tenant_id;

-- name: LockOrganizationEmail :one
-- The organization's row, made if there is none, until the transaction ends.
INSERT INTO core_organization_email (tenant_id, updated_by) VALUES (@tenant_id, @updated_by)
ON CONFLICT (tenant_id) DO UPDATE SET updated_at = now()
RETURNING *;

-- name: SaveOrganizationEmail :exec
UPDATE core_organization_email SET
    connection_id = @connection_id, pending_id = @pending_id, pending_code_hmac = @pending_code_hmac,
    pending_expires_at = @pending_expires_at, pending_attempts = @pending_attempts, owned_ids = @owned_ids,
    reply_to = @reply_to, confirmed_at = @confirmed_at, tests_since = @tests_since, tests_sent = @tests_sent,
    updated_by = @updated_by
WHERE tenant_id = @tenant_id;

-- name: ForgetOwnedConnection :exec
UPDATE core_organization_email SET owned_ids = array_remove(owned_ids, @connection_id::text)
WHERE tenant_id = @tenant_id;

-- name: ConnectionCarriesOrganizationEmail :one
SELECT EXISTS (SELECT 1 FROM core_organization_email WHERE tenant_id = @tenant_id
    AND (connection_id = @connection_id::text OR (pending_id = @connection_id::text AND pending_expires_at > now())));

-- name: GetUserAddress :one
SELECT email::text FROM core_users WHERE id = @id AND email IS NOT NULL;
