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
