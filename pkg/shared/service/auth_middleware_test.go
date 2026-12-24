//go:build testutils

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/shared/auth"
)

// tokenRouter mounts the auth middleware behind a stand-in for TenantMiddleware
// that resolves the request to requestTenant ("" = no tenant context).
func tokenRouter(am *AuthMiddleware, requestTenant string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if requestTenant != "" {
			c.Set(auth.AUTH_TENANT_ID_KEY, requestTenant)
		}
	}, am.MiddlewareFunc())
	r.Any("/api/v1/things", func(c *gin.Context) { c.Status(http.StatusOK) })
	return r
}

// addMember gives a person an active membership, creating tenant and person.
func addMember(t *testing.T, svc *ClientApplicationService, tenantID, userID string, roles ...string) {
	t.Helper()
	addTenant(t, svc, tenantID)
	addPerson(t, svc, userID)
	execSQL(t, svc, `INSERT INTO core_user_tenant_memberships (user_id, tenant_id, status, joined_at, roles)
		VALUES ($1, $2, 'active', NOW(), $3)`, userID, tenantID, roles)
}

func addTenant(t *testing.T, svc *ClientApplicationService, tenantID string) {
	t.Helper()
	execSQL(t, svc, `INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id)
		VALUES ($1, $1, $1, false, 'owner') ON CONFLICT DO NOTHING`, tenantID)
}

func addPerson(t *testing.T, svc *ClientApplicationService, userID string, globalRoles ...string) {
	t.Helper()
	if globalRoles == nil {
		globalRoles = []string{}
	}
	execSQL(t, svc, `INSERT INTO core_users (id, email, profile, roles) VALUES ($1, $2, '{}', $3)`,
		userID, userID+"@example.com", globalRoles)
}

func execSQL(t *testing.T, svc *ClientApplicationService, sql string, args ...any) {
	t.Helper()
	_, err := svc.store.ConnPool.Exec(context.Background(), sql, args...)
	require.NoError(t, err)
}

type sessionProvider struct {
	auth.AuthProvider
	user *auth.AuthenticatedUser
}

func (p sessionProvider) VerifyToken(*gin.Context) (*auth.AuthenticatedUser, error) {
	return p.user, nil
}

func (sessionProvider) GetProviderName() string { return "test" }

func TestAnAPITokenOnlyActsInItsOwnTenant(t *testing.T) {
	svc, _, ctx := setupTestAPITokenService(t)
	app := createTestClientApplication(t, svc)
	addMember(t, svc, app.TenantID.String, "admin-1", "USER")
	token, _, err := svc.CreateAPIToken(ctx, app.ID, app.TenantID.String, "n", "d", 30, "admin-1", []string{"read"})
	require.NoError(t, err)
	am := &AuthMiddleware{apiToken: svc}

	for _, tc := range []struct {
		name          string
		requestTenant string
		want          int
	}{
		{"its own tenant", app.TenantID.String, http.StatusOK},
		{"another tenant", "other-tenant", http.StatusForbidden},
		{"the root domain", "", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/things", nil)
			req.Header.Set(XApiKeyHeader, token)
			tokenRouter(am, tc.requestTenant).ServeHTTP(w, req)
			require.Equal(t, tc.want, w.Code, w.Body.String())
		})
	}
}

func TestAGlobalAPITokenOnlyActsOnTheRootDomain(t *testing.T) {
	svc, _, ctx := setupTestAPITokenService(t)
	app, err := svc.CreateClientApplication(ctx, "", "global", "d", "superadmin-1")
	require.NoError(t, err)
	token, _, err := svc.CreateAPIToken(ctx, app.ID, "", "n", "d", 30, "superadmin-1", []string{"read"})
	require.NoError(t, err)
	am := &AuthMiddleware{apiToken: svc}

	for requestTenant, want := range map[string]int{"": http.StatusOK, "acme": http.StatusForbidden} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/things", nil)
		req.Header.Set(XApiKeyHeader, token)
		tokenRouter(am, requestTenant).ServeHTTP(w, req)
		require.Equal(t, want, w.Code, "request tenant %q: %s", requestTenant, w.Body.String())
	}
}

func TestAnAPITokensScopesBoundWhatItMayChange(t *testing.T) {
	svc, _, ctx := setupTestAPITokenService(t)
	app := createTestClientApplication(t, svc)
	addMember(t, svc, app.TenantID.String, "admin-1", "USER")
	newToken := func(scopes ...string) string {
		token, _, err := svc.CreateAPIToken(ctx, app.ID, app.TenantID.String, "n", "d", 30, "admin-1", scopes)
		require.NoError(t, err)
		return token
	}
	readOnly, writer, admin := newToken("read"), newToken("read", "write"), newToken("admin")
	am := &AuthMiddleware{apiToken: svc}

	for _, tc := range []struct {
		name   string
		token  string
		method string
		want   int
	}{
		{"read token reads", readOnly, http.MethodGet, http.StatusOK},
		{"read token writes", readOnly, http.MethodPost, http.StatusForbidden},
		{"read token deletes", readOnly, http.MethodDelete, http.StatusForbidden},
		{"write token writes", writer, http.MethodPost, http.StatusOK},
		{"admin token writes", admin, http.MethodPut, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, "/api/v1/things", nil)
			req.Header.Set(XApiKeyHeader, tc.token)
			tokenRouter(am, app.TenantID.String).ServeHTTP(w, req)
			require.Equal(t, tc.want, w.Code, w.Body.String())
		})
	}
}

func TestASessionIsNotBoundByTokenScopes(t *testing.T) {
	am := &AuthMiddleware{authProvider: sessionProvider{user: &auth.AuthenticatedUser{
		UserID: "u1", TenantID: "t1", Claims: map[string]interface{}{},
	}}}
	w := httptest.NewRecorder()
	tokenRouter(am, "t1").ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/things", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// office#1133: a removed member's key kept working, with no role.
func TestAnAPITokenFollowsItsCreatorsMembership(t *testing.T) {
	svc, _, ctx := setupTestAPITokenService(t)
	app := createTestClientApplication(t, svc)
	tenant := app.TenantID.String
	addMember(t, svc, tenant, "ann", "CUSTOMER_ADMIN")
	addPerson(t, svc, "root", "SUPER_ADMIN")
	addMember(t, svc, "reseller", "rae", "CUSTOMER_ADMIN")
	addMember(t, svc, "reseller", "rob", "USER")
	addMember(t, svc, "elsewhere", "eve", "CUSTOMER_ADMIN")
	execSQL(t, svc, `UPDATE core_tenants SET is_reseller = true WHERE tenant_id = 'reseller'`)
	execSQL(t, svc, `UPDATE core_tenants SET reseller_id = 'reseller' WHERE tenant_id = $1`, tenant)

	keys := map[string]string{}
	for _, by := range []string{"ann", "root", "rae", "rob", "eve"} {
		key, _, err := svc.CreateAPIToken(ctx, app.ID, tenant, "n", "d", 30, by, []string{"read"})
		require.NoError(t, err)
		keys[by] = key
	}
	router := tokenRouter(&AuthMiddleware{apiToken: svc}, tenant)
	status := func(by string) int {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/things", nil)
		req.Header.Set(XApiKeyHeader, keys[by])
		router.ServeHTTP(w, req)
		return w.Code
	}
	setStatus := func(s string) {
		execSQL(t, svc, `UPDATE core_user_tenant_memberships SET status = $1 WHERE user_id = 'ann'`, s)
	}

	require.Equal(t, http.StatusOK, status("ann"), "an active member")
	setStatus("inactive")
	require.Equal(t, http.StatusForbidden, status("ann"), "removed")
	setStatus("active")
	require.Equal(t, http.StatusOK, status("ann"), "put back")

	require.Equal(t, http.StatusOK, status("root"), "a super admin needs no membership")
	require.Equal(t, http.StatusOK, status("rae"), "an administrator of the tenant's reseller")
	require.Equal(t, http.StatusForbidden, status("rob"), "a plain member of the reseller")
	require.Equal(t, http.StatusForbidden, status("eve"), "an administrator of another tenant")

	// The key may be good: the caller must retry, not replace it.
	execSQL(t, svc, `ALTER TABLE core_user_tenant_memberships RENAME TO gone`)
	require.Equal(t, http.StatusServiceUnavailable, status("ann"), "the membership cannot be read")
	execSQL(t, svc, `ALTER TABLE core_api_tokens RENAME TO gone_too`)
	require.Equal(t, http.StatusServiceUnavailable, status("ann"), "the key cannot be read")
}
