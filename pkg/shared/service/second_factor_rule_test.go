package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/auth"
)

type settingsOf struct {
	values   map[string]string
	err      error
	member   repository.CoreUserTenantMembership
	platform []string
	rolesErr error
}

func (s settingsOf) GetSharedUserTenantMembership(_ context.Context, arg repository.GetSharedUserTenantMembershipParams) (repository.CoreUserTenantMembership, error) {
	if s.rolesErr != nil {
		return repository.CoreUserTenantMembership{}, s.rolesErr
	}
	if arg.TenantID != "t1" || arg.UserID != "u1" || s.member.Status == "" {
		return repository.CoreUserTenantMembership{}, pgx.ErrNoRows
	}
	return s.member, nil
}

func (s settingsOf) GetSharedUserByID(_ context.Context, id string) (repository.CoreUser, error) {
	if id != "u1" {
		return repository.CoreUser{}, pgx.ErrNoRows
	}
	return repository.CoreUser{ID: id, Roles: s.platform}, nil
}

func (s settingsOf) ListTenantConfigValues(_ context.Context, arg repository.ListTenantConfigValuesParams) ([]repository.ListTenantConfigValuesRow, error) {
	var rows []repository.ListTenantConfigValuesRow
	for _, name := range arg.Names {
		if v, ok := s.values[name]; ok && arg.TenantID == "t1" {
			rows = append(rows, repository.ListTenantConfigValuesRow{Name: name, Value: pgtype.Text{String: v, Valid: true}})
		}
	}
	return rows, s.err
}

type sessionOf struct {
	auth.AuthProvider
	user *auth.AuthenticatedUser
	info *auth.AALInfo
	err  error
}

func (s sessionOf) VerifyToken(*gin.Context) (*auth.AuthenticatedUser, error) { return s.user, nil }
func (s sessionOf) GetSessionAALInfo(*gin.Context) (*auth.AALInfo, error)     { return s.info, s.err }

// call sends a request on tenantID through a session middleware.
func call(t *testing.T, mw gin.HandlerFunc, tenantID, method, path string) (int, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set(auth.AUTH_TENANT_ID_KEY, tenantID) }, mw)
	r.NoRoute(func(c *gin.Context) { c.Status(http.StatusOK) })
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w.Code, w.Body.String()
}

func TestATenantRequiresASecondFactor(t *testing.T) {
	t.Cleanup(func() { secondFactorSettings.Store(nil) })
	everyone := settingsOf{values: map[string]string{SettingMFARequired: "true"}}
	admins := settingsOf{values: map[string]string{SettingMFARequiredForAdmins: "true"}}
	off := settingsOf{values: map[string]string{SettingMFARequired: "false", SettingMFARequiredForAdmins: ""}}
	none, enrolled := &auth.AALInfo{Current: "aal1", Available: "aal1"}, &auth.AALInfo{Current: "aal1", Available: "aal2"}

	for name, tc := range map[string]struct {
		settings settingsOf
		role     string
		aal      string
		info     *auth.AALInfo
		infoErr  error
		tenant   string
		method   string
		path     string
		code     int
		body     string
	}{
		"everyone: a member with none":           {settings: everyone, role: "USER", info: none, code: 403, body: `"mfa_required"`},
		"everyone: a member who did not give it": {settings: everyone, role: "USER", info: enrolled, code: 403, body: `"session_aal2_required"`},
		"everyone: a member who gave it":         {settings: everyone, role: "USER", aal: "aal2", code: 200},
		"everyone: a write":                      {settings: everyone, role: "USER", info: none, method: "POST", code: 403, body: `"mfa_required"`},
		"admins: a member":                       {settings: admins, role: "USER", info: none, code: 200},
		"admins: a customer admin":               {settings: admins, role: "CUSTOMER_ADMIN", info: none, code: 403, body: `"mfa_required"`},
		"admins: an admin":                       {settings: admins, role: "ADMIN", info: none, code: 403, body: `"mfa_required"`},
		"admins: a super admin":                  {settings: admins, role: "SUPER_ADMIN", info: none, code: 403, body: `"mfa_required"`},
		"admins: an acting reseller":             {settings: admins, role: auth.ACTING_RESELLER, info: none, code: 403, body: `"mfa_required"`},
		"off: an admin":                          {settings: off, role: "CUSTOMER_ADMIN", info: none, code: 200},
		"another tenant's setting":               {settings: everyone, role: "USER", info: none, tenant: "t2", code: 200},
		"the root domain":                        {settings: everyone, role: "SUPER_ADMIN", info: none, tenant: "-", code: 200},
		"a value that is not clearly off":        {settings: settingsOf{values: map[string]string{SettingMFARequired: "yes"}}, role: "USER", info: none, code: 403, body: `"mfa_required"`},
		"the setting cannot be read":             {settings: settingsOf{err: errors.New("down")}, role: "USER", info: none, code: 503},
		"the factors cannot be read":             {settings: everyone, role: "USER", infoErr: errors.New("down"), code: 503},
		"who they are":                           {settings: everyone, role: "USER", info: none, path: "/api/v1/me/profile", code: 200},
		"adding one":                             {settings: everyone, role: "USER", info: none, method: "POST", path: "/api/v1/mfa/settings/init", code: 200},
		"their other organizations":              {settings: everyone, role: "USER", info: none, path: "/api/v1/users/me/tenants", code: 200},
		"changing their profile":                 {settings: everyone, role: "USER", info: none, method: "PUT", path: "/api/v1/me/profile", code: 403, body: `"mfa_required"`},
	} {
		t.Run(name, func(t *testing.T) {
			SetSecondFactorSettings(tc.settings)
			provider := sessionOf{
				user: &auth.AuthenticatedUser{UserID: "u1", AAL: tc.aal, Claims: map[string]interface{}{tc.role: true}},
				info: tc.info, err: tc.infoErr,
			}
			tenant, method, path := tc.tenant, tc.method, tc.path
			switch tenant {
			case "":
				tenant = "t1"
			case "-":
				tenant = ""
			}
			if method == "" {
				method = http.MethodGet
			}
			if path == "" {
				path = "/api/v1/office/things"
			}
			for door, mw := range map[string]gin.HandlerFunc{
				"http":      NewAuthMiddleware(provider, nil, nil).MiddlewareFunc(),
				"websocket": NewWSAuthMiddleware(provider),
			} {
				code, body := call(t, mw, tenant, method, path)
				require.Equal(t, tc.code, code, "%s: %s", door, body)
				require.Contains(t, body, tc.body, door)
			}
		})
	}
}

// office#1472: an app over MCP is no session, so its door asks for the person.
func TestASecondFactorIsRequiredOfAPerson(t *testing.T) {
	t.Cleanup(func() { secondFactorSettings.Store(nil) })
	everyone := map[string]string{SettingMFARequired: "true"}
	admins := map[string]string{SettingMFARequired: "false", SettingMFARequiredForAdmins: "true"}
	in := func(role, status string) repository.CoreUserTenantMembership {
		return repository.CoreUserTenantMembership{Roles: []string{role}, Status: status}
	}
	for name, tc := range map[string]struct {
		settings settingsOf
		tenant   string
		want     bool
		fails    bool
	}{
		"everyone: a member":                  {settings: settingsOf{values: everyone, member: in("USER", "active")}, want: true},
		"everyone: their other organization":  {settings: settingsOf{values: everyone}, tenant: "t2"},
		"admins: a member":                    {settings: settingsOf{values: admins, member: in("USER", "active")}},
		"admins: who administers it":          {settings: settingsOf{values: admins, member: in("CUSTOMER_ADMIN", "active")}, want: true},
		"admins: who used to administer it":   {settings: settingsOf{values: admins, member: in("CUSTOMER_ADMIN", "inactive")}},
		"admins: a super admin, not a member": {settings: settingsOf{values: admins, platform: []string{"SUPER_ADMIN"}}, want: true},
		"neither":                             {settings: settingsOf{member: in("CUSTOMER_ADMIN", "active")}},
		"the setting cannot be read":          {settings: settingsOf{err: errors.New("down")}, fails: true},
		"the roles cannot be read":            {settings: settingsOf{values: admins, rolesErr: errors.New("down")}, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			SetSecondFactorSettings(tc.settings)
			tenant := tc.tenant
			if tenant == "" {
				tenant = "t1"
			}
			required, err := SecondFactorRequiredOf(t.Context(), tenant, "u1")
			require.Equal(t, tc.fails, err != nil)
			require.Equal(t, tc.want, required)
		})
	}
}
