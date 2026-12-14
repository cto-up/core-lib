package config

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/inputlimit"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func capStorage(t *testing.T) {
	t.Helper()
	CapTenantSetting("game.storage.max_bytes", 1000, "bytes")
	t.Cleanup(func() { delete(tenantCaps, "game.storage.max_bytes") })
}

func as(role string) *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set(auth.AUTH_CLAIMS, map[string]interface{}{role: true})
	return c
}

func TestOnlyASuperAdminSetsACappedSettingAboveItsCap(t *testing.T) {
	capStorage(t)
	const name = "game.storage.max_bytes"
	for _, tc := range []struct {
		role, name, value, stored, code string
	}{
		{"CUSTOMER_ADMIN", name, "1000", "", ""},
		{"CUSTOMER_ADMIN", name, "1001", "", inputlimit.CodeTooLarge},
		{"ADMIN", name, " +1001 ", "", inputlimit.CodeTooLarge},
		{"ADMIN", name, "1e9", "", inputlimit.CodeInvalidFormat},
		{"ADMIN", name, "99999999999999999999999", "", inputlimit.CodeInvalidFormat},
		{"ADMIN", name, "", "", ""},
		{"ADMIN", "another.setting", "1e9", "", ""},
		// What a super admin gave may stay or go down.
		{"ADMIN", name, "5000", "5000", ""},
		{"ADMIN", name, "4000", "5000", ""},
		{"ADMIN", name, "5001", "5000", inputlimit.CodeTooLarge},
		{"ADMIN", name, "5000", "lots", inputlimit.CodeTooLarge},
		{"SUPER_ADMIN", name, "5000000", "", ""},
	} {
		err := checkCap(as(tc.role), tc.name, &tc.value, func() (string, error) { return tc.stored, nil })
		require.Equal(t, tc.code, inputlimit.Code(err), "%+v: %v", tc, err)
	}
	require.NoError(t, checkCap(as("ADMIN"), name, nil, nil))
}

func TestAddingACappedSettingAnswersTheLimit(t *testing.T) {
	capStorage(t)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"game.storage.max_bytes","value":"5000"}`))
	c.Set(auth.AUTH_TENANT_ID_KEY, "t1")
	c.Set(auth.AUTH_USER_ID, "u1")
	c.Set(auth.AUTH_CLAIMS, map[string]interface{}{"CUSTOMER_ADMIN": true})
	(&TenantConfigHandler{}).AddTenantConfig(c) // a nil store: refused before the database
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	require.JSONEq(t, `{"code":"too_large","field":"game.storage.max_bytes","size":5000,"limit":1000,
		"message":"game.storage.max_bytes is 5,000 bytes; the limit is 1,000. Nothing was saved. Only a super admin can set more."}`, w.Body.String())
}
