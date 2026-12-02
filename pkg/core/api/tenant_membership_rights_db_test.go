//go:build testutils

package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/core/service"
	"github.com/cto-up/core-lib/pkg/shared/auth"
)

// acceptingClient takes every claim write; what it is told is tested with the
// service.
type acceptingClient struct{ auth.AuthClient }

func (acceptingClient) SetCustomUserClaims(context.Context, string, map[string]interface{}) error {
	return nil
}
func (acceptingClient) RemoveTenantMembershipClaim(context.Context, string, string) error { return nil }

type acceptingProvider struct{ auth.AuthProvider }

func (acceptingProvider) GetAuthClient() auth.AuthClient { return acceptingClient{} }

// office#421: the members routes, through the router, as each kind of caller.
func TestMembersRoutesAreForTheTenantsAdministrators_Integration(t *testing.T) {
	store := testutils.NewTestStore(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := store.ConnPool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	for _, id := range []string{"t1", "t2"} {
		exec(`INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id)
			VALUES ($1, $2, $3, false, 'owner')`, id, id, id)
	}
	for _, id := range []string{"member", "outsider", "legacy-admin", "cust"} {
		exec(`INSERT INTO core_users (id, email, profile, roles) VALUES ($1, $2, '{}', '{}')`, id, id+"@example.com")
	}
	reset := func() {
		exec(`DELETE FROM core_user_tenant_memberships`)
		for _, m := range [][3]string{
			{"member", "t1", "USER"}, {"member", "t2", "USER"},
			{"legacy-admin", "t1", "ADMIN"}, {"cust", "t1", "CUSTOMER_ADMIN"},
		} {
			exec(`INSERT INTO core_user_tenant_memberships (user_id, tenant_id, status, joined_at, roles)
				VALUES ($1, $2, 'active', NOW(), $3)`, m[0], m[1], []string{m[2]})
		}
	}

	gin.SetMode(gin.TestMode)
	h := &TenantMembershipHandler{
		store:             store,
		authProvider:      acceptingProvider{},
		membershipService: service.NewUserTenantMembershipServiceWithAuth(store, acceptingProvider{}),
	}
	// The session is always on t1's host.
	call := func(role core.Role, apiToken bool, method, path, body string) int {
		t.Helper()
		r := gin.New()
		RegisterTenantMembershipRoutes(r, h, func(c *gin.Context) {
			c.Set(auth.AUTH_USER_ID, "cust")
			c.Set(auth.AUTH_TENANT_ID_KEY, "t1")
			c.Set(auth.AUTH_CLAIMS, map[string]interface{}{string(role): true})
			if apiToken {
				c.Set("api_token", repository.CoreApiToken{})
			}
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, "http://t1.example.com/api/v1/tenants/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		return w.Code
	}

	routes := []struct {
		name, method, suffix, body string
		ok                         int
	}{
		{"list", http.MethodGet, "/members", "", http.StatusOK},
		{"invite", http.MethodPost, "/members", `{"email":"outsider@example.com","roles":["USER"]}`, http.StatusCreated},
		{"change role", http.MethodPatch, "/members/member", `{"role":"CUSTOMER_ADMIN"}`, http.StatusOK},
		{"remove", http.MethodDelete, "/members/member", "", http.StatusNoContent},
	}
	callers := []struct {
		name     string
		role     core.Role
		apiToken bool
		t1, t2   bool
	}{
		{"a user", core.USER, false, false, false},
		{"a customer admin", core.CUSTOMERADMIN, false, true, false},
		{"a global admin", core.ADMIN, false, true, true},
		{"a super admin", core.SUPERADMIN, false, true, true},
		{"an admin's API token", core.ADMIN, true, false, false},
	}
	for _, who := range callers {
		for _, route := range routes {
			for tenant, allowed := range map[string]bool{"t1": who.t1, "t2": who.t2} {
				t.Run(who.name+" "+route.name+" "+tenant, func(t *testing.T) {
					reset()
					want := http.StatusForbidden
					if allowed {
						want = route.ok
					}
					assert.Equal(t, want, call(who.role, who.apiToken, route.method, tenant+route.suffix, route.body))
				})
			}
		}
	}

	t.Run("ADMIN is a global role, never a membership", func(t *testing.T) {
		reset()
		assert.Equal(t, http.StatusBadRequest, call(core.SUPERADMIN, false, http.MethodPatch, "t1/members/member", `{"role":"ADMIN"}`))
		assert.Equal(t, http.StatusBadRequest, call(core.SUPERADMIN, false, http.MethodPost, "t1/members", `{"email":"outsider@example.com","roles":["ADMIN"]}`))
	})
	t.Run("a customer admin does not touch a member who outranks them, or remove themselves", func(t *testing.T) {
		reset()
		assert.Equal(t, http.StatusForbidden, call(core.CUSTOMERADMIN, false, http.MethodPatch, "t1/members/legacy-admin", `{"role":"USER"}`))
		assert.Equal(t, http.StatusForbidden, call(core.CUSTOMERADMIN, false, http.MethodDelete, "t1/members/legacy-admin", ""))
		assert.Equal(t, http.StatusForbidden, call(core.CUSTOMERADMIN, false, http.MethodDelete, "t1/members/cust", ""))
	})
}
