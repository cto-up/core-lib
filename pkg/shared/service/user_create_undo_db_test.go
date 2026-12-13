//go:build testutils

package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/inputlimit"
)

// identities is a provider that refuses an address it already has, as Kratos does.
type identities struct {
	auth.AuthClient
	byEmail  map[string]string
	onCreate func()
}

func (i *identities) CreateUser(_ context.Context, u *auth.UserToCreate) (*auth.UserRecord, error) {
	if _, taken := i.byEmail[u.GetEmail()]; taken {
		return nil, &auth.AuthError{Code: auth.ErrorCodeEmailAlreadyExists}
	}
	uid := "id-" + u.GetEmail()
	i.byEmail[u.GetEmail()] = uid
	if i.onCreate != nil {
		i.onCreate()
	}
	return &auth.UserRecord{UID: uid, Email: u.GetEmail()}, nil
}

func (i *identities) DeleteUser(ctx context.Context, uid string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	delete(i.byEmail, strings.TrimPrefix(uid, "id-"))
	return nil
}

func (i *identities) SetCustomUserClaims(context.Context, string, map[string]interface{}) error {
	return nil
}

// office#823. The identity stayed in the provider, so the address could never
// sign up again.
func TestCreateUser_AFailedWriteLeavesNoIdentity(t *testing.T) {
	store := testutils.NewTestStore(t)
	ctx := context.Background()
	exec := func(sql string) {
		_, err := store.ConnPool.Exec(ctx, sql)
		require.NoError(t, err)
	}
	exec(`INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id) VALUES ('t1', 't1', 't1', false, 'owner')`)
	svc := NewSharedUserService(store, nil)
	create := func(ctx context.Context, i *identities, tenant, email string) error {
		_, err := svc.CreateUser(ctx, i, tenant, core.NewUser{Email: email, Name: "Ann", Roles: []core.Role{core.USER}}, nil)
		return err
	}
	signsUpAfter := func(t *testing.T, i *identities, email string) {
		t.Helper()
		require.Empty(t, i.byEmail)
		i.onCreate = nil
		require.NoError(t, create(ctx, i, "t1", email))
		require.Len(t, i.byEmail, 1)
	}

	t.Run("the write fails", func(t *testing.T) {
		i := &identities{byEmail: map[string]string{}}
		require.ErrorContains(t, create(ctx, i, strings.Repeat("t", 200), "write@example.com"), "SQLSTATE")
		signsUpAfter(t, i, "write@example.com")
	})

	t.Run("the commit fails", func(t *testing.T) {
		exec(`CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused at commit'; END $$`)
		exec(`CREATE CONSTRAINT TRIGGER refuse AFTER INSERT ON core_users DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION refuse()`)
		i := &identities{byEmail: map[string]string{}}
		require.ErrorContains(t, create(ctx, i, "t1", "commit@example.com"), "refused at commit")
		exec(`DROP TRIGGER refuse ON core_users`)
		signsUpAfter(t, i, "commit@example.com")
	})

	t.Run("the request is over", func(t *testing.T) {
		gone, leave := context.WithCancel(ctx)
		i := &identities{byEmail: map[string]string{}, onCreate: leave}
		require.ErrorIs(t, create(gone, i, "t1", "gone@example.com"), context.Canceled)
		signsUpAfter(t, i, "gone@example.com")
	})

	t.Run("an identity that was there stays", func(t *testing.T) {
		i := &identities{byEmail: map[string]string{"old@example.com": "id-old@example.com"}}
		require.True(t, auth.IsEmailAlreadyExists(create(ctx, i, "t1", "old@example.com")))
		require.Len(t, i.byEmail, 1)
	})

	t.Run("a hidden character creates nothing", func(t *testing.T) {
		i := &identities{byEmail: map[string]string{}}
		_, err := svc.CreateUser(ctx, i, "t1", core.NewUser{Email: "nul@example.com", Name: "a\x00b"}, nil)
		require.True(t, errors.Is(err, inputlimit.ErrInvalidText))
		require.Empty(t, i.byEmail)
	})
}
