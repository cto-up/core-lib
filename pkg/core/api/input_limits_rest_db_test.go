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
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/service"
)

// office#864: the values office#807 left without a limit.

func (f *limitFixture) tenants() *TenantHandler {
	return &TenantHandler{authProvider: f.provider, multiTenantService: service.NewMultitenantService(f.store), store: f.store}
}

// asAcme is a handler called from acme's own host.
func asAcme(h gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(auth.AUTH_TENANT_ID_KEY, "acme")
		h(c)
	}
}

func TestPictureAddressesAreLimited(t *testing.T) {
	f := newLimitFixture(t)
	address := func(n int) string { return "https://x.test/" + strings.Repeat("a", n-len("https://x.test/")) }
	f.checkLimits(t, func() map[string]any { return map[string]any{"name": "Ann"} }, []limitCase{
		{field: "pictureURL", limit: 2048, value: address}, {field: "backgroundPictureURL", limit: 2048, value: address},
	}, f.users.UpdateMeProfile)
	save := func(url string) *httptest.ResponseRecorder {
		return f.send(map[string]any{"name": "Ann", "pictureURL": url}, f.users.UpdateMeProfile)
	}
	for _, url := range []string{"http://x.test/a.png", "javascript:alert(1)", "a.png", "https://"} {
		got := requireRefused(t, save(url))
		require.Equal(t, "invalid_format", got.Code, url)
		require.Equal(t, "pictureURL", got.Field, url)
	}
	require.Equal(t, http.StatusOK, save("").Code)
	f.exec(t, `UPDATE core_users SET profile = '{"name":"Ann","pictureURL":"/images/a.jpeg"}' WHERE id = 'ann'`)
	require.Equal(t, http.StatusOK, save("/images/a.jpeg").Code, "one that was there may stay")
}

func TestOrganisationProfileIsLimited(t *testing.T) {
	f := newLimitFixture(t)
	save := asAcme(f.tenants().UpdateTenantProfile)
	f.checkLimits(t, func() map[string]any { return map[string]any{"displayName": "Acme"} },
		[]limitCase{{field: "displayName", limit: 50}, {field: "values", limit: 2000}}, save)

	colour := func(value string) *httptest.ResponseRecorder {
		return f.send(map[string]any{"displayName": "Acme", "darkColors": map[string]any{"primary": value}}, save)
	}
	for _, ok := range []string{"", "#fff", "#06aB12", "222 47% 11%", "210.5 40% 96.1%"} {
		require.Equal(t, http.StatusNoContent, colour(ok).Code, ok)
	}
	for _, bad := range []string{"#12", "blue", "0 0% 0%; } body { display: none", strings.Repeat("1", 3000) + "%"} {
		got := requireRefused(t, colour(bad))
		require.Equal(t, "invalid_format", got.Code, bad)
		require.Equal(t, "darkColors.primary", got.Field, bad)
	}
	f.exec(t, `UPDATE core_tenants SET profile = jsonb_build_object('displayName', repeat('a', 128), 'darkColors', '{"primary":"blue"}'::jsonb) WHERE tenant_id = 'acme'`)
	old := map[string]any{"displayName": strings.Repeat("a", 128), "darkColors": map[string]any{"primary": "blue"}}
	require.Equal(t, http.StatusNoContent, f.send(old, save).Code, "what was there may stay")
}

func TestOrganisationFeaturesAreLimited(t *testing.T) {
	f := newLimitFixture(t)
	acme, err := f.store.GetTenantByTenantID(context.Background(), "acme")
	require.NoError(t, err)
	save := func(features map[string]bool) *httptest.ResponseRecorder {
		return f.send(features, func(c *gin.Context) { f.tenants().UpdateTenantFeatures(c, acme.ID) })
	}
	many := func(n int) map[string]bool {
		m := map[string]bool{}
		for i := range n {
			m[fmt.Sprint("f", i)] = true
		}
		return m
	}

	t.Run("an app that lists none", func(t *testing.T) {
		got := requireRefused(t, save(map[string]bool{strings.Repeat("é", 51): true}))
		require.Equal(t, refusalBody{Code: "text_too_long", Field: "features", Size: 51, Limit: 50, Message: got.Message}, got)
		got = requireRefused(t, save(many(101)))
		require.Equal(t, refusalBody{Code: "too_many_items", Field: "features", Size: 101, Limit: 100, Message: got.Message}, got)
		require.Equal(t, http.StatusNoContent, save(map[string]bool{strings.Repeat("é", 50): true}).Code)
		require.Equal(t, http.StatusNoContent, save(many(100)).Code)
	})
	t.Run("an app that lists its features", func(t *testing.T) {
		f.exec(t, `UPDATE core_tenants SET features = '{"gone": true}' WHERE tenant_id = 'acme'`)
		RegisterTenantFeatures("agent", "workflow")
		t.Cleanup(func() { knownTenantFeatures = nil })
		got := requireRefused(t, save(map[string]bool{"agent": true, "nope": true}))
		require.Equal(t, "invalid_format", got.Code)
		require.Equal(t, "features", got.Field)
		require.Contains(t, got.Message, `"nope"`)
		require.Equal(t, http.StatusNoContent, save(map[string]bool{"agent": true, "gone": false}).Code, "one that was there may stay")
	})
}

func TestLicenceCodesAreLimited(t *testing.T) {
	f := newLimitFixture(t)
	acme, err := f.store.GetTenantByTenantID(context.Background(), "acme")
	require.NoError(t, err)
	for name, tt := range map[string]struct {
		save   gin.HandlerFunc
		stored string
	}{
		"organisation": {func(c *gin.Context) { f.tenants().UpdateTenantFeatureLicenses(c, acme.ID) },
			`UPDATE core_tenants SET feature_licenses = $1 WHERE tenant_id = 'acme'`},
		"user": {func(c *gin.Context) {
			f.admin.UpdateUserFeatureLicenses(c, "ann", core.UpdateUserFeatureLicensesParams{TenantId: &acme.ID})
		}, `UPDATE core_user_tenant_memberships SET feature_licenses = $1 WHERE user_id = 'ann'`},
	} {
		t.Run(name, func(t *testing.T) {
			f.exec(t, `UPDATE core_tenants SET features = '{"agent": true}' WHERE tenant_id = 'acme'`)
			code := func(n int) map[string]any {
				return map[string]any{"agent": map[string]any{"code": strings.Repeat("é", n)}}
			}
			got := requireRefused(t, f.send(code(101), tt.save))
			require.Equal(t, refusalBody{Code: "text_too_long", Field: "code", Size: 101, Limit: 100, Message: got.Message}, got)
			require.Equal(t, http.StatusNoContent, f.send(code(100), tt.save).Code)

			old, _ := json.Marshal(code(120))
			f.exec(t, tt.stored, string(old))
			require.Equal(t, http.StatusNoContent, f.send(code(120), tt.save).Code, "one that was there may stay")
		})
	}
}

func TestInvitationEmailIsLimited(t *testing.T) {
	f := newLimitFixture(t)
	h := NewTenantMembershipHandler(f.store, f.provider)
	invite := func(email string) *httptest.ResponseRecorder {
		return f.send(map[string]any{"email": email, "roles": []string{"USER"}}, func(c *gin.Context) {
			c.Params = gin.Params{{Key: "tenantId", Value: "acme"}}
			h.InviteUserToTenant(c)
		})
	}
	got := requireRefused(t, invite(emailOf(255)))
	require.Equal(t, refusalBody{Code: "text_too_long", Field: "email", Size: 255, Limit: 254, Message: got.Message}, got)
	require.Equal(t, http.StatusNotFound, invite(emailOf(254)).Code, "taken, and nobody has it")
}

func TestUserSearchIsLimited(t *testing.T) {
	f := newLimitFixture(t)
	search := func(n int) *httptest.ResponseRecorder {
		q := strings.Repeat("é", n)
		return f.send(nil, asAcme(func(c *gin.Context) { f.admin.ListUsers(c, core.ListUsersParams{Q: &q}) }))
	}
	got := requireRefused(t, search(201))
	require.Equal(t, refusalBody{Code: "text_too_long", Field: "q", Size: 201, Limit: 200, Message: got.Message}, got)
	require.Equal(t, http.StatusOK, search(200).Code)
}

func TestDecisionsWhenLeavingAreLimited(t *testing.T) {
	f := newLimitFixture(t)
	h := NewMembershipLifecycleHandler(f.store, f.provider)
	for name, tt := range map[string]struct {
		save     gin.HandlerFunc
		decision map[string]any
	}{
		"close my account": {h.ScheduleMyAccountDeletion, map[string]any{"tenantId": "acme", "key": "x", "action": "delete"}},
		"leave":            {h.LeaveTenant, map[string]any{"key": "x", "action": "delete"}},
	} {
		t.Run(name, func(t *testing.T) {
			body := func(n int) map[string]any {
				d := make([]any, n)
				for i := range d {
					d[i] = tt.decision
				}
				return map[string]any{"confirmEmail": "ann@example.com", "decisions": d}
			}
			got := requireRefused(t, f.send(body(201), tt.save))
			require.Equal(t, refusalBody{Code: "too_many_items", Field: "decisions", Size: 201, Limit: 200, Message: got.Message}, got)
			w := f.send(body(200), tt.save)
			require.Less(t, w.Code, 300, w.Body.String())
		})
	}
}

func TestTokenLongerThanAYearIsRefused(t *testing.T) {
	f := newLimitFixture(t)
	h := NewClientApplicationHandler(f.store, service.NewClientApplicationService(f.store))
	require.Less(t, f.send(map[string]any{"name": "app", "active": true}, h.CreateClientApplication).Code, 300)
	var app uuid.UUID
	require.NoError(t, f.store.ConnPool.QueryRow(context.Background(), `SELECT id FROM core_client_applications LIMIT 1`).Scan(&app))
	create := func(days int) *httptest.ResponseRecorder {
		return f.send(map[string]any{"name": "t", "clientApplicationId": app, "tokenPrefix": "x",
			"expiresAt": time.Now().AddDate(0, 0, days).Add(time.Hour)},
			func(c *gin.Context) { h.CreateAPIToken(c, app) })
	}
	got := requireRefused(t, create(366))
	require.Equal(t, refusalBody{Code: "too_large", Field: "expiresAt", Size: 366, Limit: 365,
		Message: "expiresAt is 366 days away; the limit is 365. Nothing was saved. Choose an earlier date."}, got)
	require.Zero(t, f.count(t, "core_api_tokens"))
	require.Equal(t, http.StatusCreated, create(365).Code)
}

func TestMemberListComesInPages(t *testing.T) {
	f := newLimitFixture(t)
	f.exec(t, `INSERT INTO core_users (id, email, profile, roles)
		SELECT 'u' || i, 'u' || i || '@example.com', '{"name":"U"}', '{}' FROM generate_series(1, 249) i`)
	// One statement: every row has the same created_at, so only the id orders them.
	f.exec(t, `INSERT INTO core_user_tenant_memberships (user_id, tenant_id, status, joined_at, roles, created_at)
		SELECT 'u' || i, 'acme', 'active', NOW(), '{USER}', '2026-01-01' FROM generate_series(1, 249) i`)
	h := NewTenantMembershipHandler(f.store, f.provider)
	list := func(query string) (ids []string, total string) {
		w := f.send(nil, func(c *gin.Context) {
			c.Request.URL.RawQuery = query
			c.Params = gin.Params{{Key: "tenantId", Value: "acme"}}
			h.ListTenantMembers(c)
		})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var rows []struct {
			UserID string `json:"user_id"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &rows))
		for _, r := range rows {
			ids = append(ids, r.UserID)
		}
		return ids, w.Header().Get("X-Total-Count")
	}

	seen := map[string]bool{}
	for page, want := range map[int]int{1: 100, 2: 100, 3: 50, 4: 0} {
		ids, total := list(fmt.Sprint("page=", page))
		require.Len(t, ids, want, "page %d", page)
		require.Equal(t, "250", total)
		for _, id := range ids {
			seen[id] = true
		}
	}
	require.Len(t, seen, 250, "every member is on a page")

	users := map[string]bool{}
	for page := int32(1); page <= 3; page++ {
		size := int32(5000)
		w := f.send(nil, asAcme(func(c *gin.Context) { f.admin.ListUsers(c, core.ListUsersParams{Page: &page, PageSize: &size}) }))
		var rows []core.User
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &rows))
		require.Len(t, rows, min(100, 350-int(page)*100), "the list of the Members screen, page %d", page)
		for _, u := range rows {
			users[u.Id] = true
		}
	}
	require.Len(t, users, 250)

	for query, want := range map[string]int{"": 100, "pageSize=20": 20, "pageSize=5000": 100, "page=0&pageSize=-1": 100, "page=x": 100} {
		ids, _ := list(query)
		require.Len(t, ids, want, query)
	}
}
