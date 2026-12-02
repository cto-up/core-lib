//go:build testutils

package service_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/service"
)

type roleClaims struct {
	auth.AuthClient
	err error
	set []map[string]interface{}
}

func (f *roleClaims) GetUser(_ context.Context, uid string) (*auth.UserRecord, error) {
	return &auth.UserRecord{UID: uid}, nil
}

func (f *roleClaims) SetCustomUserClaims(_ context.Context, _ string, claims map[string]interface{}) error {
	if f.err != nil {
		return f.err
	}
	f.set = append(f.set, claims)
	return nil
}

// office#422: assignRole and unassignRole on a tenant's member.
func TestTenantRolesReachTheIdentity_Integration(t *testing.T) {
	store := testutils.NewTestStore(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := store.ConnPool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id)
		VALUES ('t1', 't1', 't1', false, 'owner')`)
	for _, status := range []string{"active", "pending"} {
		exec(`INSERT INTO core_users (id, email, profile, roles) VALUES ($1, $2, '{}', '{}')`, status, status+"@example.com")
	}
	users := service.NewSharedUserService(store, nil)

	start := func(roles ...string) (*gin.Context, *roleClaims) {
		exec(`DELETE FROM core_user_tenant_memberships`)
		for _, status := range []string{"active", "pending"} {
			exec(`INSERT INTO core_user_tenant_memberships (user_id, tenant_id, status, joined_at, roles) VALUES ($1, 't1', $2, NOW(), $3)`, status, status, roles)
		}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/", nil)
		c.Set(auth.AUTH_CLAIMS, map[string]interface{}{string(core.CUSTOMERADMIN): true})
		return c, &roleClaims{}
	}
	rolesOf := func(userID string) []string {
		t.Helper()
		m, err := store.GetSharedUserTenantMembership(ctx, repository.GetSharedUserTenantMembershipParams{UserID: userID, TenantID: "t1"})
		require.NoError(t, err)
		return m.Roles
	}
	told := func(roles ...string) []map[string]interface{} {
		return []map[string]interface{}{{"tenant_memberships": map[string]interface{}{"tenant_id": "t1", "roles": roles}}}
	}

	t.Run("assigning keeps the other roles", func(t *testing.T) {
		c, client := start("USER")
		require.NoError(t, users.AssignRole(c, client, "t1", "active", core.CUSTOMERADMIN))
		assert.Equal(t, []string{"USER", "CUSTOMER_ADMIN"}, rolesOf("active"))
		assert.Equal(t, told("USER", "CUSTOMER_ADMIN"), client.set)
	})

	t.Run("unassigning keeps the other roles", func(t *testing.T) {
		c, client := start("USER", "CUSTOMER_ADMIN")
		require.NoError(t, users.UnassignRole(c, client, "t1", "active", core.CUSTOMERADMIN))
		assert.Equal(t, []string{"USER"}, rolesOf("active"))
		assert.Equal(t, told("USER"), client.set)
	})

	t.Run("a role already held is still written to an identity that missed it", func(t *testing.T) {
		c, client := start("CUSTOMER_ADMIN")
		require.NoError(t, users.AssignRole(c, client, "t1", "active", core.CUSTOMERADMIN))
		assert.Equal(t, told("CUSTOMER_ADMIN"), client.set)
	})

	t.Run("only an active member", func(t *testing.T) {
		c, client := start("USER")
		assert.ErrorIs(t, users.AssignRole(c, client, "t1", "pending", core.CUSTOMERADMIN), service.ErrNotTenantMember)
		assert.ErrorIs(t, users.UnassignRole(c, client, "t1", "nobody", core.USER), service.ErrNotTenantMember)
		assert.Equal(t, []string{"USER"}, rolesOf("pending"))
		assert.Empty(t, client.set)
	})

	t.Run("a refusal by the identity provider leaves the row as it was", func(t *testing.T) {
		c, client := start("USER")
		client.err = errors.New("kratos is down")
		assert.ErrorIs(t, users.AssignRole(c, client, "t1", "active", core.CUSTOMERADMIN), client.err)
		assert.Equal(t, []string{"USER"}, rolesOf("active"))
	})
}
