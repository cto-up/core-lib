//go:build testutils

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/auth"
)

// identityClaims records what the identity provider is told.
type identityClaims struct {
	auth.AuthClient
	err     error
	set     []map[string]interface{}
	removed []string
}

func (f *identityClaims) SetCustomUserClaims(_ context.Context, _ string, claims map[string]interface{}) error {
	if f.err != nil {
		return f.err
	}
	f.set = append(f.set, claims)
	return nil
}

func (f *identityClaims) RemoveTenantMembershipClaim(_ context.Context, uid, tenantID string) error {
	if f.err != nil {
		return f.err
	}
	f.removed = append(f.removed, uid+"@"+tenantID)
	return nil
}

type identityProvider struct {
	auth.AuthProvider
	client *identityClaims
}

func (p identityProvider) GetAuthClient() auth.AuthClient { return p.client }

// office#422: access is decided from the identity, so a change that stops at
// the row changes nothing.
func TestMemberRoleChangesReachTheIdentity_Integration(t *testing.T) {
	store := testutils.NewTestStore(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := store.ConnPool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id)
		VALUES ('t1', 't1', 't1', false, 'owner')`)
	for _, status := range []string{"active", "pending", "inactive"} {
		exec(`INSERT INTO core_users (id, email, profile, roles) VALUES ($1, $2, '{}', '{}')`, status, status+"@example.com")
	}

	start := func() (*UserTenantMembershipService, *identityClaims) {
		exec(`DELETE FROM core_user_tenant_memberships`)
		for _, status := range []string{"active", "pending", "inactive"} {
			exec(`INSERT INTO core_user_tenant_memberships (user_id, tenant_id, status, joined_at, roles) VALUES ($1, 't1', $2, NOW(), '{USER}')`, status, status)
		}
		client := &identityClaims{}
		return NewUserTenantMembershipServiceWithAuth(store, identityProvider{client: client}), client
	}
	rolesOf := func(userID string) []string {
		t.Helper()
		m, err := store.GetSharedUserTenantMembership(ctx, repository.GetSharedUserTenantMembershipParams{UserID: userID, TenantID: "t1"})
		require.NoError(t, err)
		return m.Roles
	}
	admin := []core.Role{core.CUSTOMERADMIN}

	t.Run("a member's new role is written to the row and the identity", func(t *testing.T) {
		s, client := start()
		require.NoError(t, s.UpdateMemberRoles(ctx, "t1", "active", admin))
		assert.Equal(t, []string{"CUSTOMER_ADMIN"}, rolesOf("active"))
		assert.Equal(t, []map[string]interface{}{{"tenant_memberships": map[string]interface{}{
			"tenant_id": "t1", "roles": []string{"CUSTOMER_ADMIN"},
		}}}, client.set)
	})

	t.Run("an unanswered invitation changes role without granting access", func(t *testing.T) {
		s, client := start()
		require.NoError(t, s.UpdateMemberRoles(ctx, "t1", "pending", admin))
		assert.Equal(t, []string{"CUSTOMER_ADMIN"}, rolesOf("pending"))
		assert.Empty(t, client.set)
	})

	t.Run("someone who is not a member is not found", func(t *testing.T) {
		s, client := start()
		assert.ErrorIs(t, s.UpdateMemberRoles(ctx, "t1", "nobody", admin), ErrNotMember)
		assert.ErrorIs(t, s.UpdateMemberRoles(ctx, "t1", "inactive", admin), ErrNotMember)
		assert.Equal(t, []string{"USER"}, rolesOf("inactive"))
		assert.Empty(t, client.set)
	})

	t.Run("removing a member revokes their access, also when the row is already gone", func(t *testing.T) {
		s, client := start()
		require.NoError(t, s.RemoveMember(ctx, "t1", "active"))
		require.NoError(t, s.RemoveMember(ctx, "t1", "active"))
		assert.Equal(t, []string{"active@t1", "active@t1"}, client.removed)
	})

	t.Run("a refusal by the identity provider leaves the row as it was", func(t *testing.T) {
		s, client := start()
		client.err = errors.New("kratos is down")
		assert.ErrorIs(t, s.UpdateMemberRoles(ctx, "t1", "active", admin), client.err)
		assert.ErrorIs(t, s.RemoveMember(ctx, "t1", "active"), client.err)
		assert.Equal(t, []string{"USER"}, rolesOf("active"))
	})
}
