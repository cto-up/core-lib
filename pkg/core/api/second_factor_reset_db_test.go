//go:build testutils

package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/auth"
)

type resettingProvider struct {
	auth.AuthProvider
	info  auth.AALInfo
	reset *[]string
}

func (p resettingProvider) GetSessionAALInfo(*gin.Context) (*auth.AALInfo, error) {
	return &p.info, nil
}
func (p resettingProvider) ResetSecondFactors(_ context.Context, uid string) error {
	*p.reset = append(*p.reset, uid)
	return nil
}

func TestResetMemberSecondFactor_Integration(t *testing.T) {
	store := testutils.NewTestStore(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		_, err := store.ConnPool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	for _, id := range []string{"t1", "t2"} {
		exec(`INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id) VALUES ($1, $1, $1, false, 'o')`, id)
	}
	for _, id := range []string{"admin", "ada", "both", "elsewhere", "platform"} {
		exec(`INSERT INTO core_users (id, email, profile, roles) VALUES ($1::text, $1::text || '@x.test', '{}', CASE WHEN $1::text = 'platform' THEN ARRAY['SUPER_ADMIN'] ELSE '{}' END::varchar[])`, id)
	}
	member := func(id, tenant, role string) {
		exec(`INSERT INTO core_user_tenant_memberships (user_id, tenant_id, status, joined_at, roles) VALUES ($1, $2, 'active', NOW(), ARRAY[$3])`, id, tenant, role)
	}
	member("admin", "t1", "CUSTOMER_ADMIN")
	member("ada", "t1", "USER")
	member("both", "t1", "USER")
	member("both", "t2", "USER")
	member("elsewhere", "t2", "USER")
	member("platform", "t1", "USER")

	given := auth.AALInfo{Current: "aal2", Available: "aal2", IsAAL2Recent: true}
	gin.SetMode(gin.TestMode)
	for name, tc := range map[string]struct {
		target string
		role   core.Role
		info   auth.AALInfo
		code   int
	}{
		"a member":                              {"ada", core.CUSTOMERADMIN, given, http.StatusNoContent},
		"without one's own second factor":       {"ada", core.CUSTOMERADMIN, auth.AALInfo{Current: "aal1", Available: "aal1"}, http.StatusForbidden},
		"one's own":                             {"admin", core.CUSTOMERADMIN, given, http.StatusForbidden},
		"by a plain member":                     {"ada", core.USER, given, http.StatusUnauthorized},
		"a member of another tenant":            {"elsewhere", core.CUSTOMERADMIN, given, http.StatusNotFound},
		"a member of two tenants":               {"both", core.CUSTOMERADMIN, given, http.StatusConflict},
		"a member of two, by a super admin":     {"both", core.SUPERADMIN, given, http.StatusNoContent},
		"a platform administrator, by a tenant": {"platform", core.CUSTOMERADMIN, given, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			logged := func() (n int) {
				require.NoError(t, store.ConnPool.QueryRow(ctx, `SELECT count(*) FROM core_activity WHERE action = 'member.second_factor_reset' AND target_id = $1`, tc.target).Scan(&n))
				return n
			}
			before := logged()
			var reset []string
			h := &UserAdminHandler{userOps{store: store, authProvider: resettingProvider{info: tc.info, reset: &reset}}}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "http://t1.example.com/", nil)
			c.Set(auth.AUTH_USER_ID, "admin")
			c.Set(auth.AUTH_TENANT_ID_KEY, "t1")
			c.Set(auth.AUTH_CLAIMS, map[string]interface{}{string(tc.role): true})
			h.ResetMemberSecondFactor(c, tc.target)
			c.Writer.WriteHeaderNow()
			require.Equal(t, tc.code, w.Code, w.Body.String())

			if tc.code == http.StatusNoContent {
				require.Equal(t, []string{tc.target}, reset)
				require.Equal(t, before+1, logged())
				return
			}
			require.Empty(t, reset)
			require.Equal(t, before, logged())
		})
	}
}
