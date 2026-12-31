//go:build testutils

package service

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/auth"
)

type claimRecorder struct {
	auth.AuthClient
	set map[string]map[string]interface{}
}

func (r *claimRecorder) SetCustomUserClaims(_ context.Context, uid string, claims map[string]interface{}) error {
	r.set[uid] = claims
	return nil
}

func TestReactivateUserInTenant_Integration(t *testing.T) {
	store := testutils.NewTestStore(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		_, err := store.ConnPool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id) VALUES ('t1', 't1', 't1', false, 'owner')`)
	for id, m := range map[string]struct{ status, role string }{
		"removed":      {"inactive", "USER"},
		"removedAdmin": {"inactive", "ADMIN"},
		"invited":      {"pending", "USER"},
	} {
		exec(`INSERT INTO core_users (id, email, profile, roles) VALUES ($1, $2, '{}', '{}')`, id, id+"@example.com")
		exec(`INSERT INTO core_user_tenant_memberships (user_id, tenant_id, status, joined_at, roles) VALUES ($1, 't1', $2, NOW(), $3)`,
			id, m.status, []string{m.role})
	}
	status := func(uid string) string {
		var s string
		require.NoError(t, store.ConnPool.QueryRow(ctx, `SELECT status FROM core_user_tenant_memberships WHERE user_id = $1`, uid).Scan(&s))
		return s
	}

	gin.SetMode(gin.TestMode)
	customerAdmin, _ := gin.CreateTestContext(httptest.NewRecorder())
	customerAdmin.Request = httptest.NewRequest("POST", "/", nil)
	customerAdmin.Set(auth.AUTH_CLAIMS, map[string]interface{}{string(core.CUSTOMERADMIN): true})

	svc := NewSharedUserService(store, nil)
	identity := &claimRecorder{set: map[string]map[string]interface{}{}}

	t.Run("gives the claim back with the row", func(t *testing.T) {
		require.NoError(t, svc.ReactivateUserInTenant(customerAdmin, identity, "t1", "removed"))
		assert.Equal(t, "active", status("removed"))
		assert.Equal(t, TenantMembershipClaims("t1", []string{"USER"}), identity.set["removed"])
	})

	t.Run("refuses to hand back a role above the caller", func(t *testing.T) {
		err := svc.ReactivateUserInTenant(customerAdmin, identity, "t1", "removedAdmin")
		assert.ErrorIs(t, err, ErrMayNotGrantRoles)
		assert.Equal(t, "inactive", status("removedAdmin"))
		assert.NotContains(t, identity.set, "removedAdmin")
	})

	t.Run("leaves an unanswered invitation alone", func(t *testing.T) {
		err := svc.ReactivateUserInTenant(customerAdmin, identity, "t1", "invited")
		assert.ErrorIs(t, err, ErrNotTenantMember)
		assert.Equal(t, "pending", status("invited"))
	})

	// office#1492
	t.Run("takes a seat only for a member who gave theirs back", func(t *testing.T) {
		RegisterSeatGuard(func(context.Context, string, []core.Role) error { return errors.New("full") })
		t.Cleanup(func() { RegisterSeatGuard(nil) })
		exec(`UPDATE core_user_tenant_memberships SET status = 'inactive' WHERE user_id = 'removed'`)
		identity.set = map[string]map[string]interface{}{}
		assert.ErrorIs(t, svc.ReactivateUserInTenant(customerAdmin, identity, "t1", "removed"), ErrSeatRefused)
		assert.Equal(t, "inactive", status("removed"))
		assert.Empty(t, identity.set)

		exec(`UPDATE core_user_tenant_memberships SET status = 'active' WHERE user_id = 'removed'`)
		assert.NoError(t, svc.ReactivateUserInTenant(customerAdmin, identity, "t1", "removed"))
	})
}
