//go:build testutils

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/core/db/testutils"
)

func TestAPIKeysThatStopWithTheirCreator_Integration(t *testing.T) {
	store := testutils.NewTestStore(t)
	ctx := context.Background()
	key := func(tenant, by, hash string, revoked bool, expires string) {
		t.Helper()
		_, err := store.ConnPool.Exec(ctx, `WITH app AS (
			INSERT INTO core_client_applications (name, tenant_id, created_by) VALUES ('app', $1, 'owner') RETURNING id
		) INSERT INTO core_api_tokens (client_application_id, name, token_hash, token_prefix, expires_at, created_by, scopes, revoked)
		SELECT id, 'key', $3::text::bytea, $3::text, NOW() + $5::text::interval, $2, '{read}', $4 FROM app`, tenant, by, hash, revoked, expires)
		require.NoError(t, err)
	}
	key("t1", "ann", "a", false, "1 day")
	key("t1", "ann", "b", false, "1 day")
	key("t1", "ann", "c", true, "1 day")
	key("t1", "ann", "d", false, "-1 day")
	key("t2", "ann", "e", false, "1 day")
	key("t1", "bob", "f", false, "1 day")

	impacts, err := NewAPIKeysContributor(store).LeaveImpacts(ctx, "ann", "t1")
	require.NoError(t, err)
	require.Len(t, impacts, 1)
	require.Equal(t, 2, *impacts[0].Count, "not the revoked, the expired, another tenant's or bob's")

	impacts, err = NewAPIKeysContributor(store).LeaveImpacts(ctx, "cid", "t1")
	require.NoError(t, err)
	require.Empty(t, impacts, "no key: nothing is said")
}
