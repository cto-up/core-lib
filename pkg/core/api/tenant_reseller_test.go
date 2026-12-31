package core

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/shared/auth"
)

// office#1490: a reseller creates organizations of its own, never another's.
func TestTheResellerOfANewOrganization(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reseller := map[string]interface{}{auth.TENANT_IS_RESELLER: true, string(core.CUSTOMERADMIN): true}
	super := map[string]interface{}{string(core.SUPERADMIN): true}
	name := func(s string) *string { return &s }
	for _, tc := range []struct {
		name      string
		claims    map[string]interface{}
		requested *string
		want      string
		refused   bool
	}{
		{"a reseller that says nothing", reseller, nil, "r1", false},
		{"a reseller that sends an empty id", reseller, name(""), "r1", false},
		{"a reseller that names itself", reseller, name("r1"), "r1", false},
		{"a reseller that names another", reseller, name("r2"), "", true},
		{"a super admin that says nothing", super, nil, "", false},
		{"a super admin that names one", super, name("r2"), "r2", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Set(auth.AUTH_CLAIMS, tc.claims)
			c.Set(auth.AUTH_TENANT_ID_KEY, "r1")
			got, err := resellerOfNew(c, tc.requested)
			require.Equal(t, tc.refused, err != nil)
			require.Equal(t, tc.want, got.String)
			require.Equal(t, tc.want != "", got.Valid)
		})
	}

	t.Run("refused before anything is created", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"Acme","subdomain":"acme","allow_password_sign_up":true,"allow_sign_up":false,"reseller_id":"r2"}`))
		c.Set(auth.AUTH_CLAIMS, reseller)
		c.Set(auth.AUTH_TENANT_ID_KEY, "r1")
		(&TenantHandler{}).AddTenant(c) // no provider: going further would panic
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	})
}
