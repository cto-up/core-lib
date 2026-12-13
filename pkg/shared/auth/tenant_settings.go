package auth

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// CanEditTenantSettings refuses, with a 403, a write to the tenant's own
// settings from anyone who does not run the tenant. Every such handler outside
// /admin-api calls it: the auth middleware gates only /api/v1/users, /admin-api
// and /superadmin-api by role. An API token carries its creator's current
// roles, so a token passes only when an admin made it.
func CanEditTenantSettings(c *gin.Context) bool {
	if IsSuperAdmin(c) || IsAdmin(c) || IsCustomerAdmin(c) || IsActingReseller(c) {
		return true
	}
	c.JSON(http.StatusForbidden, gin.H{
		"status":  http.StatusForbidden,
		"code":    "tenant_settings_admin_required",
		"message": "Need to be a CUSTOMER_ADMIN of this tenant to change its settings",
	})
	return false
}
