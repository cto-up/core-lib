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
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	access "github.com/cto-up/core-lib/pkg/shared/service"
)

// writtenIdentities records whose access or account a request changed.
type writtenIdentities struct {
	auth.AuthClient
	claims, accounts []string
}

func (w *writtenIdentities) SetCustomUserClaims(_ context.Context, uid string, _ map[string]interface{}) error {
	w.claims = append(w.claims, uid)
	return nil
}

func (w *writtenIdentities) UpdateUser(_ context.Context, uid string, _ *auth.UserToUpdate) (*auth.UserRecord, error) {
	w.accounts = append(w.accounts, uid)
	return &auth.UserRecord{UID: uid}, nil
}

// office#859: an administrator acted on accounts outside their organisation.
func TestAdminActsOnlyOnTheirOwnMembers_Integration(t *testing.T) {
	store := testutils.NewTestStore(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := store.ConnPool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	for _, id := range []string{"t1", "t2"} {
		exec(`INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id) VALUES ($1, $2, $1, false, 'owner')`, id, id)
	}
	user := func(id string, platformRoles ...string) {
		exec(`INSERT INTO core_users (id, email, profile, roles) VALUES ($1, $2, jsonb_build_object('name', $3::text), $4)`,
			id, id+"@example.com", id, append([]string{}, platformRoles...))
	}
	member := func(id, tenant, status string) {
		exec(`INSERT INTO core_user_tenant_memberships (user_id, tenant_id, status, joined_at, roles) VALUES ($1, $2, $3, NOW(), '{USER}')`, id, tenant, status)
	}
	user("ann")
	member("ann", "t1", "active")
	user("gone")
	member("gone", "t1", "inactive")
	user("stranger")
	member("stranger", "t2", "active")
	user("both")
	member("both", "t1", "active")
	member("both", "t2", "active")
	user("platform", "SUPER_ADMIN")
	member("platform", "t1", "active")

	ops := &userOps{store: store, userService: access.NewSharedUserService(store, nil)}
	call := func(role core.Role, body string, run func(*gin.Context, TenantScope)) (int, *writtenIdentities) {
		t.Helper()
		w := &writtenIdentities{}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(auth.AUTH_USER_ID, "admin")
		c.Set(auth.AUTH_CLAIMS, map[string]interface{}{string(role): true})
		run(c, func(*gin.Context) (scoped, error) {
			return scoped{id: "t1", authClient: func(*gin.Context) (auth.AuthClient, error) { return w, nil }}, nil
		})
		c.Writer.WriteHeaderNow()
		return rec.Code, w
	}
	edit := func(path, inBody string) (int, *writtenIdentities) {
		body := `{"id":"` + inBody + `","name":"New","email":"` + inBody + `@example.com","roles":["CUSTOMER_ADMIN"]}`
		return call(core.CUSTOMERADMIN, body, func(c *gin.Context, s TenantScope) { ops.updateUser(c, s, path) })
	}
	disable := func(role core.Role, id string) (int, *writtenIdentities) {
		return call(role, `{"name":"DISABLED","value":true}`, func(c *gin.Context, s TenantScope) { ops.updateUserStatus(c, s, id) })
	}
	text := func(sql, id string) (v string) {
		t.Helper()
		require.NoError(t, store.ConnPool.QueryRow(ctx, sql, id).Scan(&v))
		return v
	}
	const nameOf = `SELECT profile->>'name' FROM core_users WHERE id = $1`

	t.Run("an edit changes the account in the address", func(t *testing.T) {
		code, w := edit("ann", "stranger")
		assert.Equal(t, http.StatusNoContent, code)
		assert.Equal(t, []string{"ann"}, w.claims)
		assert.Equal(t, "New", text(nameOf, "ann"))
		assert.Equal(t, "stranger", text(nameOf, "stranger"))
	})

	for _, id := range []string{"stranger", "gone", "nobody"} {
		t.Run("an edit gives no access to "+id, func(t *testing.T) {
			code, w := edit(id, id)
			assert.Equal(t, http.StatusNotFound, code)
			assert.Empty(t, w.claims)
		})
	}
	assert.Equal(t, "{USER}", text(`SELECT roles::text FROM core_user_tenant_memberships WHERE tenant_id = 't1' AND user_id = $1`, "gone"))

	t.Run("an edit by a super admin keeps the platform roles", func(t *testing.T) {
		code, _ := call(core.SUPERADMIN, `{"id":"platform","name":"New","email":"platform@example.com","roles":["USER"]}`,
			func(c *gin.Context, s TenantScope) { ops.updateUser(c, s, "platform") })
		assert.Equal(t, http.StatusNoContent, code)
		assert.Equal(t, "{SUPER_ADMIN}", text(`SELECT COALESCE(roles::text, 'NULL') FROM core_users WHERE id = $1`, "platform"))
	})

	for id, want := range map[string]int{
		"ann": http.StatusNoContent, "stranger": http.StatusNotFound, "gone": http.StatusNotFound,
		"platform": http.StatusForbidden, "both": http.StatusConflict, "admin": http.StatusForbidden,
	} {
		t.Run("turning off "+id, func(t *testing.T) {
			code, w := disable(core.CUSTOMERADMIN, id)
			assert.Equal(t, want, code)
			if want == http.StatusNoContent {
				assert.Equal(t, []string{id}, w.accounts)
			} else {
				assert.Empty(t, w.accounts)
			}
		})
	}

	t.Run("a super admin turns off a member of several organisations", func(t *testing.T) {
		code, w := disable(core.SUPERADMIN, "both")
		assert.Equal(t, http.StatusNoContent, code)
		assert.Equal(t, []string{"both"}, w.accounts)
	})
}
