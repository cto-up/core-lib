//go:build testutils

package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/service"
)

// limitIdentities is a provider that accepts everything and counts what it made.
type limitIdentities struct {
	auth.AuthClient
	created int
}

func (i *limitIdentities) CreateUser(_ context.Context, u *auth.UserToCreate) (*auth.UserRecord, error) {
	i.created++
	return &auth.UserRecord{UID: uuid.NewString(), Email: u.GetEmail()}, nil
}

func (*limitIdentities) DeleteUser(context.Context, string) error { return nil }

func (*limitIdentities) SetCustomUserClaims(context.Context, string, map[string]interface{}) error {
	return nil
}

func (*limitIdentities) RemoveTenantMembershipClaim(context.Context, string, string) error {
	return nil
}

func (*limitIdentities) PasswordResetLinkWithSettings(context.Context, string, *auth.ActionCodeSettings) (string, error) {
	return "", &auth.AuthError{Code: auth.ErrorCodeUserNotFound}
}

type limitTenants struct {
	auth.TenantManager
	writes int
}

func (m *limitTenants) CreateTenant(_ context.Context, cfg *auth.TenantConfig) (*auth.Tenant, error) {
	m.writes++
	return &auth.Tenant{ID: cfg.Subdomain + "-1234567890123456789"}, nil
}

func (m *limitTenants) UpdateTenant(context.Context, string, *auth.TenantConfig) (*auth.Tenant, error) {
	m.writes++
	return &auth.Tenant{}, nil
}

func (*limitTenants) DeleteTenant(context.Context, string) error { return nil }

type limitProvider struct {
	auth.AuthProvider
	client  *limitIdentities
	tenants *limitTenants
}

func (limitProvider) GetProviderName() string                { return "kratos" }
func (p limitProvider) GetAuthClient() auth.AuthClient       { return p.client }
func (p limitProvider) GetTenantManager() auth.TenantManager { return p.tenants }
func (p limitProvider) GetAuthClientForSubdomain(context.Context, string) (auth.AuthClient, error) {
	return p.client, nil
}

type limitFixture struct {
	store    *db.Store
	provider limitProvider
	users    *UserHandler
	admin    *UserAdminHandler
}

func newLimitFixture(t *testing.T) *limitFixture {
	store := testutils.NewTestStore(t)
	signupTenant(t, store, "acme")
	p := limitProvider{client: &limitIdentities{}, tenants: &limitTenants{}}
	svc := service.NewSharedUserService(store, nil)
	f := &limitFixture{store: store, provider: p,
		users: &UserHandler{store: store, authProvider: p, userService: svc, mailGuard: openGuard{}},
		admin: &UserAdminHandler{userOps{store: store, authProvider: p, userService: svc}}}
	f.exec(t, `INSERT INTO core_users (id, email, profile, roles) VALUES ('ann', 'ann@example.com', '{"name":"Ann"}', '{}')`)
	f.exec(t, `INSERT INTO core_user_tenant_memberships (user_id, tenant_id, status, joined_at, roles) VALUES ('ann', 'acme', 'active', NOW(), '{USER}')`)
	return f
}

func (f *limitFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	_, err := f.store.ConnPool.Exec(context.Background(), sql, args...)
	require.NoError(t, err)
}

func (f *limitFixture) send(body any, h gin.HandlerFunc) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	return postPublic(func(c *gin.Context) {
		c.Set(auth.AUTH_USER_ID, "ann")
		c.Set(auth.AUTH_CLAIMS, map[string]interface{}{string(core.SUPERADMIN): true, string(core.CUSTOMERADMIN): true})
		h(c)
		c.Writer.WriteHeaderNow()
	}, "acme", "192.0.2.1", string(raw))
}

type refusalBody struct {
	Code, Field, Message string
	Size, Limit          int
}

func requireRefused(t *testing.T, w *httptest.ResponseRecorder) refusalBody {
	t.Helper()
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	var b refusalBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &b))
	return b
}

type limitCase struct {
	field string
	limit int
	// value builds the text of n characters; nil repeats an accented letter.
	value func(n int) string
}

// checkLimits sends base with each field one character over its limit, which is
// refused, then at its limit, which is saved.
func (f *limitFixture) checkLimits(t *testing.T, base func() map[string]any, cases []limitCase, h gin.HandlerFunc) {
	t.Helper()
	for _, tt := range cases {
		t.Run(tt.field, func(t *testing.T) {
			value := tt.value
			if value == nil {
				value = func(n int) string { return strings.Repeat("é", n) }
			}
			body := base()
			body[tt.field] = value(tt.limit + 1)
			got := requireRefused(t, f.send(body, h))
			require.Equal(t, refusalBody{Code: "text_too_long", Field: tt.field, Size: tt.limit + 1, Limit: tt.limit, Message: got.Message}, got)
			body[tt.field] = value(tt.limit)
			w := f.send(body, h)
			require.Less(t, w.Code, 300, w.Body.String())
		})
	}
}

func (f *limitFixture) count(t *testing.T, table string) (n int) {
	t.Helper()
	require.NoError(t, f.store.ConnPool.QueryRow(context.Background(), `SELECT count(*) FROM `+table).Scan(&n))
	return n
}

func emailOf(n int) string {
	return strings.Repeat("e", n-len("@example.com")) + "@example.com"
}

func TestUserTextsAreLimited(t *testing.T) {
	f := newLimitFixture(t)
	n := 0
	newUser := func() map[string]any {
		n++
		return map[string]any{"email": fmt.Sprintf("u%d@example.com", n), "name": "Ann", "roles": []string{"USER"}, "silent": true}
	}
	cases := []limitCase{{field: "name", limit: 100}, {field: "email", limit: 254, value: emailOf}}

	t.Run("add", func(t *testing.T) {
		before := f.count(t, "core_users")
		f.checkLimits(t, newUser, cases, f.admin.AddUser)
		require.Equal(t, before+2, f.count(t, "core_users"))
		require.Equal(t, 2, f.provider.client.created, "a refused user has no sign-in account")
	})
	t.Run("update", func(t *testing.T) {
		f.checkLimits(t, func() map[string]any {
			b := newUser()
			b["id"] = "ann"
			return b
		}, cases, func(c *gin.Context) { f.admin.UpdateUser(c, "ann") })
	})
	t.Run("a name already too long may stay or get shorter", func(t *testing.T) {
		update := func(name string) *httptest.ResponseRecorder {
			return f.send(map[string]any{"id": "ann", "email": "ann@example.com", "name": name, "roles": []string{"USER"}},
				func(c *gin.Context) { f.admin.UpdateUser(c, "ann") })
		}
		f.exec(t, `UPDATE core_users SET profile = jsonb_build_object('name', repeat('a', 130)) WHERE id = 'ann'`)
		require.Equal(t, http.StatusNoContent, update(strings.Repeat("a", 130)).Code)
		require.Equal(t, http.StatusNoContent, update(strings.Repeat("a", 120)).Code)
		requireRefused(t, update(strings.Repeat("a", 121)))
	})
	t.Run("an address that is not one", func(t *testing.T) {
		b := newUser()
		b["email"] = "Ann <ann@example.com>"
		got := requireRefused(t, f.send(b, f.admin.AddUser))
		require.Equal(t, refusalBody{Code: "invalid_format", Field: "email", Message: "email must be a valid address. Nothing was saved."}, got)
	})
}

func TestSignUpAndResetTextsAreLimited(t *testing.T) {
	f := newLimitFixture(t)
	n := 0
	f.checkLimits(t, func() map[string]any {
		n++
		return map[string]any{"email": fmt.Sprintf("s%d@example.com", n), "name": "Ann"}
	}, []limitCase{
		{field: "name", limit: 100}, {field: "function", limit: 100}, {field: "company", limit: 100},
		{field: "phoneNumber", limit: 30}, {field: "email", limit: 254, value: emailOf},
	}, f.users.Signup)
	require.Equal(t, 5, f.provider.client.created)

	t.Run("password reset", func(t *testing.T) {
		f.checkLimits(t, func() map[string]any { return map[string]any{} },
			[]limitCase{{field: "email", limit: 254, value: emailOf}}, f.users.ResetPasswordRequest)
		require.Equal(t, "invalid_format", requireRefused(t, f.send(map[string]any{"email": "nobody"}, f.users.ResetPasswordRequest)).Code)
	})
	t.Run("an address used as a name still signs up", func(t *testing.T) {
		long := strings.Repeat("i", 60) + "@" + strings.Repeat("d", 60) + ".example.com"
		require.Equal(t, http.StatusOK, f.send(map[string]any{"email": long}, f.users.IdentifyUser).Code)
		var name string
		require.NoError(t, f.store.ConnPool.QueryRow(context.Background(), `SELECT profile->>'name' FROM core_users WHERE email = $1`, long).Scan(&name))
		require.Equal(t, long[:100], name)
	})
}

func TestProfileTextsAreLimited(t *testing.T) {
	f := newLimitFixture(t)
	base := func() map[string]any { return map[string]any{"name": "Ann"} }
	f.checkLimits(t, base, []limitCase{
		{field: "name", limit: 100}, {field: "title", limit: 100}, {field: "function", limit: 100},
		{field: "company", limit: 100}, {field: "phoneNumber", limit: 30}, {field: "about", limit: 2000},
	}, f.users.UpdateMeProfile)

	list := func(n, chars int) []string {
		l := make([]string, n)
		for i := range l {
			l[i] = strings.Repeat("é", chars)
		}
		return l
	}
	for _, field := range []string{"interests", "skills", "socialMedias"} {
		t.Run(field, func(t *testing.T) {
			save := func(l []string) *httptest.ResponseRecorder {
				return f.send(map[string]any{"name": "Ann", field: l}, f.users.UpdateMeProfile)
			}
			got := requireRefused(t, save(list(51, 5)))
			require.Equal(t, refusalBody{Code: "too_many_items", Field: field, Size: 51, Limit: 50, Message: got.Message}, got)
			got = requireRefused(t, save(list(1, 101)))
			require.Equal(t, refusalBody{Code: "text_too_long", Field: field, Size: 101, Limit: 100, Message: got.Message}, got)
			require.Equal(t, http.StatusOK, save(list(50, 100)).Code)

			f.exec(t, `UPDATE core_users SET profile = jsonb_build_object('name', 'Ann', $1::text, $2::jsonb) WHERE id = 'ann'`,
				field, `["`+strings.Join(list(60, 120), `","`)+`"]`)
			require.Equal(t, http.StatusOK, save(list(59, 120)).Code, "what was there may stay or get shorter")
			requireRefused(t, save(list(60, 5)))
		})
	}
}

func TestOrganisationTextsAreLimited(t *testing.T) {
	f := newLimitFixture(t)
	h := &TenantHandler{authProvider: f.provider, multiTenantService: service.NewMultitenantService(f.store), store: f.store}
	n := 0
	base := func() map[string]any {
		n++
		return map[string]any{"name": fmt.Sprint("org ", n), "subdomain": fmt.Sprint("org-", n), "tenant_id": "acme",
			"allow_password_sign_up": true, "allow_sign_up": true}
	}
	cases := []limitCase{
		{field: "name", limit: 128},
		{field: "subdomain", limit: 44, value: func(n int) string { return strings.Repeat("s", n) }},
	}
	badSubdomains := func(t *testing.T, h gin.HandlerFunc) {
		t.Helper()
		for _, s := range []string{"", "Acme", "a.b", "a_b", "é"} {
			b := base()
			b["subdomain"] = s
			got := requireRefused(t, f.send(b, h))
			require.Equal(t, refusalBody{Code: "invalid_format", Field: "subdomain",
				Message: "subdomain must be 1 to 44 characters among a-z, 0-9 and -. Nothing was saved."}, got, s)
		}
	}

	t.Run("add", func(t *testing.T) {
		f.checkLimits(t, base, cases, h.AddTenant)
		badSubdomains(t, h.AddTenant)
		require.Equal(t, 2, f.provider.tenants.writes, "refused before anything is created")
		require.Equal(t, 3, f.count(t, "core_tenants"))
		f.exec(t, `DELETE FROM core_tenants WHERE tenant_id <> 'acme'`)
	})
	t.Run("update", func(t *testing.T) {
		acme, err := f.store.GetTenantByTenantID(context.Background(), "acme")
		require.NoError(t, err)
		update := func(c *gin.Context) { h.UpdateTenant(c, acme.ID) }
		f.checkLimits(t, base, cases, update)
		badSubdomains(t, update)

		f.exec(t, `UPDATE core_tenants SET subdomain = 'Old.Name' WHERE id = $1`, acme.ID)
		b := base()
		b["subdomain"] = "Old.Name"
		require.Equal(t, http.StatusNoContent, f.send(b, update).Code, "one that was there may stay")
	})
}

func TestClientApplicationAndTokenTextsAreLimited(t *testing.T) {
	f := newLimitFixture(t)
	h := NewClientApplicationHandler(f.store, service.NewClientApplicationService(f.store))
	ctx := context.Background()
	named := func() map[string]any {
		return map[string]any{"name": "app", "description": "what it is for", "active": true,
			"clientApplicationId": uuid.New(), "tokenPrefix": "x", "expiresAt": time.Now().AddDate(0, 0, 30)}
	}
	cases := []limitCase{{field: "name", limit: 100}, {field: "description", limit: 500}}

	t.Run("add", func(t *testing.T) { f.checkLimits(t, named, cases, h.CreateClientApplication) })
	var app uuid.UUID
	require.NoError(t, f.store.ConnPool.QueryRow(ctx, `SELECT id FROM core_client_applications LIMIT 1`).Scan(&app))
	t.Run("update", func(t *testing.T) {
		update := func(c *gin.Context) { h.UpdateClientApplication(c, app) }
		f.checkLimits(t, named, cases, update)
		f.exec(t, `UPDATE core_client_applications SET description = repeat('a', 600) WHERE id = $1`, app)
		b := named()
		b["description"] = strings.Repeat("a", 600)
		require.Less(t, f.send(b, update).Code, 300, "one that was there may stay")
	})
	t.Run("token", func(t *testing.T) {
		f.checkLimits(t, named, cases, func(c *gin.Context) { h.CreateAPIToken(c, app) })
	})
	t.Run("revoke", func(t *testing.T) {
		var token uuid.UUID
		require.NoError(t, f.store.ConnPool.QueryRow(ctx, `SELECT id FROM core_api_tokens LIMIT 1`).Scan(&token))
		f.checkLimits(t, func() map[string]any { return map[string]any{} }, []limitCase{{field: "reason", limit: 500}},
			func(c *gin.Context) { h.RevokeAPIToken(c, app, token) })
	})
}

func TestTranslationTextsAreLimited(t *testing.T) {
	f := newLimitFixture(t)
	h := NewTranslationHandler(f.store)
	base := func() map[string]any {
		return map[string]any{"entity_type": "page", "entity_id": uuid.New(), "language": "fr", "field": "title", "value": "Bonjour"}
	}
	f.checkLimits(t, base, []limitCase{{field: "field", limit: 180}, {field: "value", limit: 180}, {field: "language", limit: 10}}, h.CreateTranslation)
	require.Equal(t, 3, f.count(t, "core_translations"))
	var id uuid.UUID
	require.NoError(t, f.store.ConnPool.QueryRow(context.Background(), `SELECT id FROM core_translations LIMIT 1`).Scan(&id))
	t.Run("update", func(t *testing.T) {
		f.checkLimits(t, base, []limitCase{{field: "value", limit: 180}}, func(c *gin.Context) { h.UpdateTranslation(c, id) })
	})
}

func TestReasonsForLeavingAreLimited(t *testing.T) {
	f := newLimitFixture(t)
	h := NewMembershipLifecycleHandler(f.store, f.provider)
	reason := []limitCase{{field: "reason", limit: 500}}
	reset := func() {
		f.exec(t, `UPDATE core_users SET deletion_scheduled_at = NULL, deletion_reason = NULL`)
		f.exec(t, `INSERT INTO core_users (id, email, profile, roles) VALUES ('bob', 'bob@example.com', '{"name":"Bob"}', '{}') ON CONFLICT DO NOTHING`)
		f.exec(t, `DELETE FROM core_user_tenant_memberships`)
		f.exec(t, `INSERT INTO core_user_tenant_memberships (user_id, tenant_id, status, joined_at, roles)
			VALUES ('ann', 'acme', 'active', NOW(), '{USER}'), ('bob', 'acme', 'active', NOW(), '{USER}')`)
	}
	for name, tt := range map[string]gin.HandlerFunc{
		"close my account":  h.ScheduleMyAccountDeletion,
		"leave":             h.LeaveTenant,
		"close a member's":  func(c *gin.Context) { f.admin.ScheduleMemberAccountDeletion(c, "bob") },
		"take a member out": func(c *gin.Context) { f.admin.LeaveTenantForMember(c, "bob") },
	} {
		t.Run(name, func(t *testing.T) {
			reset()
			f.checkLimits(t, func() map[string]any { return map[string]any{"confirmEmail": "ann@example.com"} }, reason, tt)
		})
	}
}
