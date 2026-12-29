//go:build testutils

package config

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/service"
)

type factorProvider struct {
	auth.AuthProvider
	info    auth.AALInfo
	without []string
}

func (p factorProvider) GetSessionAALInfo(*gin.Context) (*auth.AALInfo, error) { return &p.info, nil }
func (p factorProvider) WithoutSecondFactor(context.Context, []string) ([]string, error) {
	return p.without, nil
}

func TestSecondFactorSettings_Integration(t *testing.T) {
	store := testutils.NewTestStore(t)
	ctx := context.Background()
	gin.SetMode(gin.TestMode)

	given := factorProvider{info: auth.AALInfo{Current: "aal2", Available: "aal2", IsAAL2Recent: true}}
	none := factorProvider{info: auth.AALInfo{Current: "aal1", Available: "aal1"}}
	do := func(p factorProvider, token bool, body string, call func(h *TenantConfigHandler, c *gin.Context)) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		c.Set(auth.AUTH_TENANT_ID_KEY, "t1")
		c.Set(auth.AUTH_USER_ID, "admin")
		c.Set(auth.AUTH_CLAIMS, map[string]interface{}{string(core.CUSTOMERADMIN): true})
		if token {
			c.Set("api_token", "x")
		}
		call(NewTenantConfigHandler(store, p), c)
		c.Writer.WriteHeaderNow()
		return w
	}
	add := func(h *TenantConfigHandler, c *gin.Context) { h.AddTenantConfig(c) }

	for _, name := range []string{service.SettingMFARequired, service.SettingMFARequiredForAdmins} {
		on := `{"name":"` + name + `","value":"true"}`
		w := do(none, false, on, add)
		require.Equal(t, http.StatusForbidden, w.Code, "without a second factor of one's own")
		require.Contains(t, w.Body.String(), `"session_aal2_required"`)
		require.Equal(t, http.StatusForbidden, do(given, true, on, add).Code, "with an API key")
		require.Equal(t, http.StatusUnprocessableEntity, do(given, false, `{"name":"`+name+`","value":"yes"}`, add).Code)

		w = do(given, false, on, add)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var row struct {
			ID uuid.UUID `json:"id"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &row))

		update := func(h *TenantConfigHandler, c *gin.Context) { h.UpdateTenantConfig(c, row.ID) }
		remove := func(h *TenantConfigHandler, c *gin.Context) { h.DeleteTenantConfig(c, row.ID) }
		require.Equal(t, http.StatusForbidden, do(none, false, `{"name":"`+name+`","value":"false"}`, update).Code)
		require.Equal(t, http.StatusForbidden, do(none, false, `{"name":"other","value":"x"}`, update).Code, "a rename lifts it too")
		require.Equal(t, http.StatusForbidden, do(none, false, "", remove).Code)
		require.Equal(t, http.StatusNoContent, do(given, false, "", remove).Code)
	}
	require.Equal(t, http.StatusCreated, do(none, false, `{"name":"other","value":"x"}`, add).Code, "any other setting is as before")

	exec := func(sql string, args ...any) {
		_, err := store.ConnPool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id) VALUES ('t1', 't1', 't1', false, 'o')`)
	for _, m := range []struct{ id, status, role, global, kind string }{
		{"boss", "active", "CUSTOMER_ADMIN", "", "person"},
		{"ops", "active", "USER", "SUPER_ADMIN", "person"},
		{"ada", "active", "USER", "", "person"},
		{"gone", "inactive", "CUSTOMER_ADMIN", "", "person"},
		{"robot", "active", "USER", "", "agent"},
	} {
		exec(`INSERT INTO core_users (id, email, profile, roles, kind) VALUES ($1::text, CASE WHEN $3::text = 'agent' THEN NULL ELSE $1::text || '@x.test' END, '{}', array_remove(ARRAY[$2::text], '')::varchar[], $3::text)`, m.id, m.global, m.kind)
		exec(`INSERT INTO core_user_tenant_memberships (user_id, tenant_id, status, joined_at, roles) VALUES ($1, 't1', $2, NOW(), ARRAY[$3])`, m.id, m.status, m.role)
	}
	some := given
	some.without = []string{"ada", "ops"}
	w := do(some, false, "", func(h *TenantConfigHandler, c *gin.Context) { h.GetSecondFactorCoverage(c) })
	require.JSONEq(t, `{"members":3,"members_without":2,"administrators":2,"administrators_without":1}`, w.Body.String())
}
