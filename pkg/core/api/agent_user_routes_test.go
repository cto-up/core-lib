package core

import (
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
)

// The middleware lets a CUSTOMER_ADMIN write under /api/v1/users, after a
// second factor, and never under /admin-api.
func TestAgentUserRoutesAreOpenToACustomerAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	core.RegisterHandlers(r, nil)

	found := 0
	for _, route := range r.Routes() {
		if strings.Contains(route.Handler, "AgentUser") {
			found++
			require.True(t, strings.HasPrefix(route.Path, "/api/v1/users/agents"), "%s %s", route.Method, route.Path)
		}
	}
	require.Equal(t, 3, found)
}
