-- name: LockTenantForAgentUsers :one
-- So two requests cannot both be the last one allowed.
SELECT tenant_id FROM core_tenants WHERE tenant_id = @tenant_id FOR UPDATE;

-- name: CreateAgentUser :one
WITH new_membership AS (
    INSERT INTO core_user_tenant_memberships (user_id, tenant_id, roles, status, invited_by, joined_at)
    VALUES (@id, @tenant_id, ARRAY['USER'], 'active', @created_by::text, NOW())
)
INSERT INTO core_users (id, profile, kind)
VALUES (@id, @profile, 'agent')
RETURNING id, profile, created_at;

-- name: ListAgentUsers :many
SELECT u.id, u.profile, u.created_at
FROM core_users u
JOIN core_user_tenant_memberships m ON m.user_id = u.id
WHERE m.tenant_id = @tenant_id AND m.status = 'active' AND u.kind = 'agent'
ORDER BY u.created_at, u.id;

-- name: EndAgentUser :execrows
-- The row stays, so past work keeps its author's name.
UPDATE core_user_tenant_memberships m
SET status = 'inactive', updated_at = NOW()
FROM core_users u
WHERE u.id = m.user_id AND u.kind = 'agent'
  AND m.user_id = @id AND m.tenant_id = @tenant_id AND m.status = 'active';

-- name: IsAgentUser :one
SELECT EXISTS (SELECT 1 FROM core_users WHERE id = @id AND kind = 'agent');
