package service

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/shared/auth"
)

// Adding and removing an AI agent is the work of whoever runs the organization.
func TestOnlyAnAdministratorWritesAgentUsers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for role, want := range map[string]bool{"SUPER_ADMIN": true, "ADMIN": true, "CUSTOMER_ADMIN": true, "USER": false} {
		for method, path := range map[string]string{http.MethodPost: "/api/v1/users/agents", http.MethodDelete: "/api/v1/users/agents/a1"} {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(method, path, nil)
			user := &auth.AuthenticatedUser{Claims: map[string]interface{}{role: true}}
			require.Equal(t, want, (&AuthMiddleware{}).checkPermissions(c, user), "%s %s %s", role, method, path)
		}
	}
}

// office#1471: every /superadmin-api/v1/tenant… route, through the middleware.
func TestOnlyAResellersAdministratorReachesItsCustomers(t *testing.T) {
	for _, tc := range []struct {
		role     string
		reseller bool
		want     int
	}{
		{"USER", true, 403}, {"CUSTOMER_ADMIN", true, 200}, {"SUPER_ADMIN", true, 200},
		{"CUSTOMER_ADMIN", false, 403}, {"SUPER_ADMIN", false, 200},
	} {
		for _, path := range []string{"/superadmin-api/v1/tenants", "/superadmin-api/v1/tenants/x/users/y/status", "/superadmin-api/v1/tenant/x/features"} {
			provider := sessionOf{user: &auth.AuthenticatedUser{UserID: "u1", Claims: map[string]interface{}{tc.role: true, auth.TENANT_IS_RESELLER: tc.reseller}}}
			code, body := call(t, NewAuthMiddleware(provider, nil, nil).MiddlewareFunc(), "r", http.MethodGet, path)
			require.Equal(t, tc.want, code, "%+v, %s: %s", tc, path, body)
		}
	}
}
