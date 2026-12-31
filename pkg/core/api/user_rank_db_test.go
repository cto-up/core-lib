//go:build testutils

package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	access "github.com/cto-up/core-lib/pkg/shared/service"
)

func (w *writtenIdentities) BuildGlobalRoleClaims(roles []string) map[string]interface{} {
	return map[string]interface{}{"global_roles": roles}
}

func (w *writtenIdentities) RemoveTenantMembershipClaim(_ context.Context, uid, _ string) error {
	w.claims = append(w.claims, uid)
	return nil
}

// office#1473: nobody changes a person who outranks them, on the platform's own
// address or inside an organization.
func TestNobodyChangesAPersonWhoOutranksThem_Integration(t *testing.T) {
	store := testutils.NewTestStore(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := store.ConnPool.Exec(t.Context(), sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id) VALUES ('t1', 't1', 't1', false, 'owner')`)
	reset := func() {
		exec(`DELETE FROM core_user_tenant_memberships`)
		exec(`DELETE FROM core_users`)
		for id, roles := range map[string][]string{"super": {"SUPER_ADMIN", "ADMIN"}, "admin": {"ADMIN"}, "cust": {}, "user": {}} {
			exec(`INSERT INTO core_users (id, email, profile, roles) VALUES ($1, $2, '{}', $3)`, id, id+"@example.com", roles)
			member := "USER"
			if id == "cust" {
				member = "CUSTOMER_ADMIN"
			}
			exec(`INSERT INTO core_user_tenant_memberships (user_id, tenant_id, status, joined_at, roles) VALUES ($1, 't1', 'active', NOW(), $2)`, id, []string{member})
		}
	}

	ops := &userOps{store: store, userService: access.NewSharedUserService(store, nil)}
	members := NewTenantMembershipHandler(store, acceptingProvider{})
	edit := func(roles string) (string, func(*gin.Context, TenantScope, string)) {
		return `{"id":"x","name":"New","email":"mine@example.com","roles":[` + roles + `]}`,
			func(c *gin.Context, s TenantScope, id string) { ops.updateUser(c, s, id) }
	}
	type write struct {
		body string
		run  func(*gin.Context, TenantScope, string)
	}
	writeOf := func(body string, run func(*gin.Context, TenantScope, string)) write { return write{body, run} }
	onPlatform := map[string]write{
		"edit":        writeOf(edit(`"ADMIN"`)),
		"give a role": {run: func(c *gin.Context, s TenantScope, id string) { ops.assignRole(c, s, id, core.ADMIN) }},
		"take a role": {run: func(c *gin.Context, s TenantScope, id string) { ops.unassignRole(c, s, id, core.ADMIN) }},
		"turn off":    {`{"name":"DISABLED","value":true}`, func(c *gin.Context, s TenantScope, id string) { ops.updateUserStatus(c, s, id) }},
	}
	inTenant := map[string]write{
		"edit":        writeOf(edit(`"USER"`)),
		"give a role": {run: func(c *gin.Context, s TenantScope, id string) { ops.assignRole(c, s, id, core.CUSTOMERADMIN) }},
		"take a role": {run: func(c *gin.Context, s TenantScope, id string) { ops.unassignRole(c, s, id, core.CUSTOMERADMIN) }},
		"turn off":    {`{"name":"DISABLED","value":true}`, func(c *gin.Context, s TenantScope, id string) { ops.updateUserStatus(c, s, id) }},
		"delete":      {run: func(c *gin.Context, s TenantScope, id string) { ops.deleteUser(c, s, id) }},
		"remove":      {run: func(c *gin.Context, s TenantScope, id string) { ops.removeUserFromTenant(c, s, id) }},
		"change the member's role": {`{"role":"CUSTOMER_ADMIN"}`, func(c *gin.Context, _ TenantScope, id string) {
			c.Params = gin.Params{{Key: "tenantId", Value: "t1"}, {Key: "userId", Value: id}}
			members.UpdateMemberRole(c)
		}},
		"remove the member": {run: func(c *gin.Context, _ TenantScope, id string) {
			c.Params = gin.Params{{Key: "tenantId", Value: "t1"}, {Key: "userId", Value: id}}
			members.RemoveMemberFromTenant(c)
		}},
	}

	for _, tc := range []struct {
		name, tenant string
		writes       map[string]write
		caller       core.Role
		target       string
		allowed      bool
	}{
		{"platform: an ADMIN, a super admin", "", onPlatform, core.ADMIN, "super", false},
		{"platform: an ADMIN, another ADMIN", "", onPlatform, core.ADMIN, "admin", true},
		{"platform: a super admin, another", "", onPlatform, core.SUPERADMIN, "super", true},
		{"organization: its administrator, a super admin", "t1", inTenant, core.CUSTOMERADMIN, "super", false},
		{"organization: its administrator, an ADMIN", "t1", inTenant, core.CUSTOMERADMIN, "admin", false},
		{"organization: an ADMIN, a super admin", "t1", inTenant, core.ADMIN, "super", false},
		{"organization: its administrator, a member", "t1", inTenant, core.CUSTOMERADMIN, "user", true},
		{"organization: its administrator, another", "t1", inTenant, core.CUSTOMERADMIN, "cust", true},
		{"organization: a super admin, another", "t1", inTenant, core.SUPERADMIN, "super", true},
	} {
		for name, w := range tc.writes {
			t.Run(tc.name+", "+name, func(t *testing.T) {
				reset()
				client := &writtenIdentities{}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(w.body))
				c.Request.Header.Set("Content-Type", "application/json")
				c.Set(auth.AUTH_USER_ID, "caller")
				c.Set(auth.AUTH_TENANT_ID_KEY, tc.tenant)
				c.Set(auth.AUTH_CLAIMS, map[string]interface{}{string(tc.caller): true})
				w.run(c, func(*gin.Context) (scoped, error) {
					return scoped{id: tc.tenant, authClient: func(*gin.Context) (auth.AuthClient, error) { return client, nil }}, nil
				}, tc.target)
				c.Writer.WriteHeaderNow()
				if tc.allowed {
					require.Less(t, rec.Code, 300, rec.Body.String())
					return
				}
				require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
				require.Empty(t, client.claims)
				require.Empty(t, client.accounts)
			})
		}
	}
}

// office#1491: an administrator's reset email goes to a member at their own
// address, never to somebody who outranks them, and not again at once.
func TestAnAdministratorsResetEmailIsChecked_Integration(t *testing.T) {
	store := testutils.NewTestStore(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := store.ConnPool.Exec(t.Context(), sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id, is_reseller) VALUES ('r1', 'r1', 'r1', false, 'owner', true)`)
	exec(`INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id, reseller_id) VALUES ('t1', 't1', 't1', false, 'owner', 'r1')`)
	for id, roles := range map[string][]string{"super": {"SUPER_ADMIN"}, "user": {}, "outsider": {}} {
		exec(`INSERT INTO core_users (id, email, profile, roles) VALUES ($1, $2, '{}', $3)`, id, id+"@example.com", roles)
		if id != "outsider" {
			exec(`INSERT INTO core_user_tenant_memberships (user_id, tenant_id, status, joined_at, roles) VALUES ($1, 't1', 'active', NOW(), '{USER}')`, id)
		}
	}
	tenant, err := store.GetTenantByTenantID(t.Context(), "t1")
	require.NoError(t, err)
	users := access.NewSharedUserService(store, nil)
	request := func(sessionTenant, email string, claims map[string]interface{}) (*gin.Context, *httptest.ResponseRecorder) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "http://t1.ctoup.localhost/", strings.NewReader(`{"email":"`+email+`"}`))
		c.Set(auth.AUTH_TENANT_ID_KEY, sessionTenant)
		c.Set(auth.AUTH_CLAIMS, claims)
		return c, rec
	}
	admin := map[string]interface{}{string(core.CUSTOMERADMIN): true}
	reseller := map[string]interface{}{string(core.CUSTOMERADMIN): true, auth.TENANT_IS_RESELLER: true}

	// Neither handler has a provider: one that went on to send would panic.
	for _, tc := range []struct {
		name, target, email string
		want                int
		says                string
	}{
		{"another address than the member's", "user", "victim@example.com", http.StatusBadRequest, "Invalid email"},
		{"somebody who is no member", "outsider", "outsider@example.com", http.StatusNotFound, "user not found"},
		{"somebody who outranks them", "super", "super@example.com", http.StatusForbidden, "rights over this user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := request("r1", tc.email, reseller)
			(&UserHandler{store: store, userService: users}).ResetPasswordRequestBySuperAdmin(c, tenant.ID, tc.target)
			require.Equal(t, tc.want, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), tc.says)
			c, rec = request("t1", tc.email, admin)
			(&UserAdminHandler{userOps{store: store, userService: users}}).ResetPasswordRequestByAdmin(c, tc.target)
			require.Equal(t, tc.want, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), tc.says)
		})
	}
	t.Run("a member, then again at once", func(t *testing.T) {
		c, rec := request("t1", "", admin)
		user, ok := mayResetPassword(c, store, users, "t1", "user", "User@example.com")
		require.True(t, ok, rec.Body.String())
		require.Equal(t, "user@example.com", user.Email)
		c, rec = request("t1", "", admin)
		_, ok = mayResetPassword(c, store, users, "t1", "user", "user@example.com")
		require.False(t, ok)
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
	})
}
