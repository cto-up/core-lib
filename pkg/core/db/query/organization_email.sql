-- name: GetOrganizationEmail :one
SELECT * FROM core_organization_email WHERE tenant_id = @tenant_id;
