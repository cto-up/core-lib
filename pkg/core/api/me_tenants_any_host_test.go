package core

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// office#59: the any-host membership list is outside the auth middleware, so
// it must refuse a caller without a session before touching anything.
func TestMyTenantsAnyHostRefusesACallerWithoutASession(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/public-api/v1/me/tenants", nil)

	(&TenantMembershipHandler{}).ListMyTenantsAnyHost(c)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}
