package config

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestASettingOverItsLimitIsRefusedBeforeTheDatabase(t *testing.T) {
	gin.SetMode(gin.TestMode)
	// Nil stores: a refused call must answer before it reaches the database.
	tenant, global := &TenantConfigHandler{}, &GlobalConfigHandler{}
	for name, call := range map[string]gin.HandlerFunc{
		"add tenant":    tenant.AddTenantConfig,
		"update tenant": func(c *gin.Context) { tenant.UpdateTenantConfig(c, uuid.New()) },
		"add global":    global.AddGlobalConfig,
		"update global": func(c *gin.Context) { global.UpdateGlobalConfig(c, uuid.New()) },
	} {
		for body, want := range map[string]string{
			`{"name":"` + strings.Repeat("é", 51) + `"}`:              `"field":"name","limit":50,`,
			`{"name":"n","value":"` + strings.Repeat("é", 256) + `"}`: `"field":"value","limit":255,`,
		} {
			t.Run(name, func(t *testing.T) {
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
				c.Set(auth.AUTH_TENANT_ID_KEY, "t1")
				c.Set(auth.AUTH_USER_ID, "u1")
				c.Set(auth.AUTH_CLAIMS, map[string]interface{}{"SUPER_ADMIN": true, "CUSTOMER_ADMIN": true})
				call(c)
				require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
				require.Contains(t, w.Body.String(), want)
			})
		}
	}
}

func TestASettingAtItsLimitIsAccepted(t *testing.T) {
	value := strings.Repeat("é", 255)
	require.NoError(t, checkConfig(strings.Repeat("é", 50), &value))
	require.NoError(t, checkConfig("n", nil))
}
