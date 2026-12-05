//go:build testutils

package mailer_test

import (
	"context"
	"errors"
	netmail "net/mail"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
	"github.com/cto-up/core-lib/pkg/shared/mailer/mailtest"
)

// accountsFunc is a connection store that only reads.
type accountsFunc func(ctx context.Context, tenantID, id string) (mailer.Account, error)

func (f accountsFunc) Account(ctx context.Context, tenantID, id string) (mailer.Account, error) {
	return f(ctx, tenantID, id)
}
func (accountsFunc) List(context.Context, string) ([]mailer.Connection, error) { return nil, nil }
func (accountsFunc) Create(context.Context, string, string, mailer.Account) (string, error) {
	return "", errors.New("read only")
}
func (accountsFunc) Delete(context.Context, string, string) error { return errors.New("read only") }

func lastDelivery(t *testing.T, store *db.Store) (account, status, errorClass string) {
	t.Helper()
	require.NoError(t, store.ConnPool.QueryRow(context.Background(),
		`SELECT account, status, coalesce(error_class, '') FROM core_email_deliveries ORDER BY created_at DESC LIMIT 1`).
		Scan(&account, &status, &errorClass))
	return
}

func TestSendSystemPicksTheOrganizationsAccount(t *testing.T) {
	ctx := context.Background()
	store := testutils.NewTestStore(t)
	require.NoError(t, mailer.SetDeliveryLog(store, make([]byte, 32)))

	platform := mailtest.New(t, "noreply@platform.test", false)
	platform.AsPlatform(t)
	acme := mailtest.New(t, "team@acme.test", false)
	accounts := accountsFunc(func(_ context.Context, tenantID, id string) (mailer.Account, error) {
		if tenantID != "acme" || id != "conn-acme" {
			return mailer.Account{}, errors.New("no such connection")
		}
		return acme.Account, nil
	})
	mailer.RegisterConnections(accounts)
	t.Cleanup(func() { mailer.RegisterConnections(nil) })
	_, err := store.ConnPool.Exec(ctx, `INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id)
		SELECT id, id, id, false, 'owner' FROM unnest(ARRAY['acme', 'gone', 'waiting']) id`)
	require.NoError(t, err)
	_, err = store.ConnPool.Exec(ctx, `INSERT INTO core_organization_email (tenant_id, connection_id, pending_id, reply_to, updated_by) VALUES
		('acme', 'conn-acme', NULL, 'hello@acme.test', 'u'), ('gone', 'conn-deleted', NULL, NULL, 'u'),
		('waiting', NULL, 'conn-acme', 'hello@waiting.test', 'u')`)
	require.NoError(t, err)

	send := func(tenant, kind string) error {
		return mailer.SendSystem(ctx, mailer.Message{Kind: kind, TenantID: tenant, To: []string{"ana@globex.test"}, Subject: "s", Body: "b"})
	}
	check := func(t *testing.T, tenant, kind string, own bool, replyTo string) {
		t.Helper()
		before := [2]int{len(platform.Messages()), len(acme.Messages())}
		require.NoError(t, send(tenant, kind))
		srv, was, account := platform, before[0], mailer.SystemRef
		if own {
			srv, was, account = acme, before[1], "conn-acme"
		}
		require.Len(t, srv.Messages(), was+1)
		require.Equal(t, before[0]+before[1]+1, len(platform.Messages())+len(acme.Messages()))
		m := srv.Messages()[was]
		require.Equal(t, srv.Account.From, m.From)
		if replyTo == "" {
			require.NotContains(t, m.Data, "Reply-To")
		} else {
			require.Contains(t, m.Data, "Reply-To: <"+replyTo+">")
		}
		got, status, _ := lastDelivery(t, store)
		require.Equal(t, account, got)
		require.Equal(t, mailer.StatusAccepted, status)
	}

	for _, kind := range []string{"core.tenant_invitation", "core.membership_added", "office.meeting_invitation", "agent.notification"} {
		t.Run("own account: "+kind, func(t *testing.T) { check(t, "acme", kind, true, "hello@acme.test") })
	}
	for _, kind := range []string{"core.password_reset", "core.password_set", "core.magic_link", "core.email_verification",
		"core.signup_attempt", "core.inactive_warning", "core.admin_closure", "core.added_next_year"} {
		t.Run("platform: "+kind, func(t *testing.T) { check(t, "acme", kind, false, "") })
	}
	t.Run("an organization that chose nothing", func(t *testing.T) { check(t, "other", "core.tenant_invitation", false, "") })
	t.Run("no organization", func(t *testing.T) { check(t, "", "office.meeting_invitation", false, "") })
	t.Run("an account nobody confirmed is not used", func(t *testing.T) {
		check(t, "waiting", "core.tenant_invitation", false, "hello@waiting.test")
	})

	t.Run("a refused login is not sent by the platform", func(t *testing.T) {
		acme.Account.Password = "changed"
		good := acme.Account
		mailer.RegisterConnections(accountsFunc(func(context.Context, string, string) (mailer.Account, error) {
			a := good
			a.Password = "old"
			return a, nil
		}))
		defer mailer.RegisterConnections(accounts)
		was := len(platform.Messages())
		require.ErrorContains(t, send("acme", "core.tenant_invitation"), "535")
		require.Len(t, platform.Messages(), was)
		account, status, _ := lastDelivery(t, store)
		require.Equal(t, "conn-acme", account)
		require.Equal(t, mailer.StatusFailed, status)
	})

	t.Run("an unreadable connection is a failed row with its id", func(t *testing.T) {
		was := len(platform.Messages())
		require.ErrorIs(t, send("gone", "core.tenant_invitation"), mailer.ErrAccountUnavailable)
		require.Len(t, platform.Messages(), was)
		account, status, class := lastDelivery(t, store)
		require.Equal(t, "conn-deleted", account)
		require.Equal(t, mailer.StatusFailed, status)
		require.Equal(t, "account_unavailable", class)
	})

	t.Run("a product without connections", func(t *testing.T) {
		mailer.RegisterConnections(nil)
		defer mailer.RegisterConnections(accounts)
		check(t, "acme", "core.tenant_invitation", false, "")
	})
}

func TestAnEmailShowsTheMemberItIsWrittenFor(t *testing.T) {
	ctx := context.Background()
	store := testutils.NewTestStore(t)
	require.NoError(t, mailer.SetDeliveryLog(store, make([]byte, 32)))
	t.Cleanup(mailer.ForgetDeliveryLog)
	platform := mailtest.New(t, "noreply@platform.test", false)
	platform.AsPlatform(t)
	acme := mailtest.New(t, "team@acme.test", false)
	acme.Account.FromName = "Acme"
	mailer.RegisterConnections(accountsFunc(func(context.Context, string, string) (mailer.Account, error) { return acme.Account, nil }))
	t.Cleanup(func() { mailer.RegisterConnections(nil) })
	_, err := store.ConnPool.Exec(ctx, `INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id)
		VALUES ('acme', 'acme', 'acme', false, 'owner')`)
	require.NoError(t, err)
	_, err = store.ConnPool.Exec(ctx, `INSERT INTO core_organization_email (tenant_id, connection_id, reply_to, updated_by) VALUES ('acme', 'conn-acme', 'hello@acme.test', 'u')`)
	require.NoError(t, err)

	for tenant, sent := range map[string]struct {
		server *mailtest.Server
		from   string
	}{
		"acme":  {acme, `From: "Ada" <team@acme.test>`},
		"other": {platform, `From: "Ada" <noreply@platform.test>`},
	} {
		require.NoError(t, mailer.SendSystem(ctx, mailer.Message{Kind: "office.meeting_invitation", TenantID: tenant,
			Author: netmail.Address{Name: "Ada", Address: "ada@acme.test"}, To: []string{"dan@globex.test"}, Subject: "s", Body: "b"}))
		require.Len(t, sent.server.Messages(), 1)
		data := sent.server.Messages()[0].Data
		require.Contains(t, data, sent.from+"\r\n")
		require.Contains(t, data, "Reply-To: <ada@acme.test>\r\n", "before the organization's own")
	}
}

func TestARequiredServerStopsTheEmailOfAnOrganizationWithout(t *testing.T) {
	ctx := context.Background()
	store := testutils.NewTestStore(t)
	require.NoError(t, mailer.SetDeliveryLog(store, make([]byte, 32)))
	platform := mailtest.New(t, "noreply@platform.test", false)
	platform.AsPlatform(t)
	acme := mailtest.New(t, "team@acme.test", false)
	mailer.RegisterConnections(accountsFunc(func(context.Context, string, string) (mailer.Account, error) {
		return acme.Account, nil
	}))
	t.Cleanup(func() { mailer.RegisterConnections(nil) })
	_, err := store.ConnPool.Exec(ctx, `INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id)
		SELECT id, id, id, false, 'owner' FROM unnest(ARRAY['acme', 'bare', 'waiting']) id`)
	require.NoError(t, err)
	_, err = store.ConnPool.Exec(ctx, `INSERT INTO core_organization_email (tenant_id, connection_id, pending_id, updated_by) VALUES
		('acme', 'conn-acme', NULL, 'u'), ('waiting', NULL, 'conn-acme', 'u')`)
	require.NoError(t, err)
	send := func(tenant, kind string) error {
		return mailer.SendSystem(ctx, mailer.Message{Kind: kind, TenantID: tenant, To: []string{"ana@globex.test"}, Subject: "s", Body: "b"})
	}
	setRequired(t, ctx, store, "true")

	for _, tenant := range []string{"bare", "waiting"} {
		for _, kind := range []string{"office.meeting_invitation", "lms.reminder", "care.circle_message", "agent.approval"} {
			t.Run(tenant+" does not send "+kind, func(t *testing.T) {
				was := len(platform.Messages())
				err := send(tenant, kind)
				require.ErrorIs(t, err, mailer.ErrNoOrganizationServer)
				require.ErrorIs(t, err, mailer.ErrOrganizationAccount)
				require.Len(t, platform.Messages(), was)
				_, status, class := lastDelivery(t, store)
				require.Equal(t, mailer.StatusFailed, status)
				require.Equal(t, "no_mail_server", class)
				require.False(t, mailer.CanSendSystem(ctx, tenant, kind))
			})
		}
		for _, kind := range []string{"core.tenant_invitation", "core.membership_added", "core.password_reset"} {
			t.Run(tenant+" still sends "+kind+" by the platform", func(t *testing.T) {
				was := len(platform.Messages())
				require.NoError(t, send(tenant, kind))
				require.Len(t, platform.Messages(), was+1)
			})
		}
	}
	t.Run("an organization with its server is unchanged", func(t *testing.T) {
		was := len(acme.Messages())
		require.NoError(t, send("acme", "office.meeting_invitation"))
		require.Len(t, acme.Messages(), was+1)
	})
	t.Run("off, an organization without a server uses the platform", func(t *testing.T) {
		setRequired(t, ctx, store, "false")
		was := len(platform.Messages())
		require.NoError(t, send("bare", "office.meeting_invitation"))
		require.Len(t, platform.Messages(), was+1)
	})
	t.Run("a product without connections cannot honour it", func(t *testing.T) {
		setRequired(t, ctx, store, "true")
		mailer.RegisterConnections(nil)
		require.False(t, mailer.OrganizationServerRequired(ctx))
		require.NoError(t, send("bare", "office.meeting_invitation"))
	})
}

// setRequired sets the platform's setting that each organization sends by its own server.
func setRequired(t *testing.T, ctx context.Context, store *db.Store, value string) {
	t.Helper()
	_, err := store.ConnPool.Exec(ctx, `INSERT INTO core_global_configs (name, value, user_id) VALUES ($1, $2, 'admin')
		ON CONFLICT (name) DO UPDATE SET value = EXCLUDED.value`, mailer.OrganizationServerRequiredConfig, value)
	if err != nil {
		t.Fatal(err)
	}
}

// An email about a login follows its recipient, not its kind (office#523).
func TestAnEmailAboutALoginFollowsItsRecipient(t *testing.T) {
	ctx := context.Background()
	store := testutils.NewTestStore(t)
	require.NoError(t, mailer.SetDeliveryLog(store, make([]byte, 32)))
	platform := mailtest.New(t, "noreply@platform.test", false)
	platform.AsPlatform(t)
	acme := mailtest.New(t, "team@acme.test", false)
	accounts := accountsFunc(func(context.Context, string, string) (mailer.Account, error) { return acme.Account, nil })
	mailer.RegisterConnections(accounts)
	t.Cleanup(func() { mailer.RegisterConnections(nil) })
	for _, sql := range []string{
		`INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id)
			SELECT id, id, id, false, 'owner' FROM unnest(ARRAY['acme', 'beta']) id`,
		`INSERT INTO core_organization_email (tenant_id, connection_id, updated_by, account_emails) VALUES ('acme', 'conn-acme', 'u', true)`,
		`INSERT INTO core_users (id, email, profile, roles) VALUES
			('ana', 'Ana.Perso@gmail.test', '{}', '{}'), ('bob', 'bob@acme.test', '{}', '{}'),
			('carla', 'carla@acme.test', '{}', '{}'), ('dan', 'dan@acme.test', '{}', '{}'),
			('root', 'root@acme.test', '{}', '{SUPER_ADMIN}')`,
		`INSERT INTO core_user_tenant_memberships (user_id, tenant_id, roles, status, joined_at) VALUES
			('ana', 'acme', '{USER}', 'active', now()), ('bob', 'acme', '{USER}', 'active', now()), ('bob', 'beta', '{USER}', 'active', now()),
			('carla', 'acme', '{CUSTOMER_ADMIN}', 'active', now()), ('dan', 'acme', '{USER}', 'active', now()),
			('dan', 'beta', '{USER}', 'inactive', now()), ('root', 'acme', '{USER}', 'active', now())`,
	} {
		_, err := store.ConnPool.Exec(ctx, sql)
		require.NoError(t, err)
	}
	send := func(kind string, to ...string) error {
		return mailer.SendSystem(ctx, mailer.Message{Kind: kind, TenantID: "acme", To: to, Subject: "s", Body: "b"})
	}
	byServer := func(t *testing.T, kind string, own bool, to ...string) {
		t.Helper()
		ours, theirs := len(platform.Messages()), len(acme.Messages())
		require.NoError(t, send(kind, to...))
		if own {
			require.Len(t, acme.Messages(), theirs+1, "expected the organization's server")
			require.Len(t, platform.Messages(), ours)
		} else {
			require.Len(t, platform.Messages(), ours+1, "expected the platform")
			require.Len(t, acme.Messages(), theirs)
		}
	}

	for _, kind := range []string{"core.password_reset", "core.password_set", "core.magic_link", "core.email_verification",
		"core.inactive_warning", "core.admin_closure", "core.added_next_year"} {
		t.Run("a member of acme only: "+kind, func(t *testing.T) { byServer(t, kind, true, "ana.perso@gmail.test") })
	}
	t.Run("a person who left her other organization counts as in one", func(t *testing.T) {
		byServer(t, "core.password_reset", true, "dan@acme.test")
	})
	for name, to := range map[string]string{
		"a person in two organizations": "bob@acme.test", "an administrator": "carla@acme.test",
		"a platform administrator": "root@acme.test", "not a member": "eve@acme.test",
	} {
		t.Run(name+" gets the platform", func(t *testing.T) { byServer(t, "core.password_reset", false, to) })
	}
	t.Run("one recipient who does not qualify sends all by the platform", func(t *testing.T) {
		byServer(t, "core.password_reset", false, "ana.perso@gmail.test", "bob@acme.test")
	})
	t.Run("a sign-up attempt always goes by the platform", func(t *testing.T) {
		byServer(t, "core.signup_attempt", false, "ana.perso@gmail.test")
	})
	t.Run("a reset the platform sends names the organization it was asked from", func(t *testing.T) {
		byServer(t, "core.password_reset", false, "bob@acme.test")
		require.Contains(t, platform.Messages()[len(platform.Messages())-1].Data, "Subject: s (acme)")
		byServer(t, "core.password_reset", true, "ana.perso@gmail.test")
		require.Contains(t, acme.Messages()[len(acme.Messages())-1].Data, "Subject: s\r\n")
	})
	t.Run("an organization that did not opt in", func(t *testing.T) {
		_, err := store.ConnPool.Exec(ctx, `UPDATE core_organization_email SET account_emails = false`)
		require.NoError(t, err)
		byServer(t, "core.password_reset", false, "ana.perso@gmail.test")
		t.Run("unless the platform requires its server", func(t *testing.T) {
			setRequired(t, ctx, store, "true")
			defer setRequired(t, ctx, store, "false")
			byServer(t, "core.password_reset", true, "ana.perso@gmail.test")
		})
		_, err = store.ConnPool.Exec(ctx, `UPDATE core_organization_email SET account_emails = true`)
		require.NoError(t, err)
	})
	t.Run("a failing server does not send a reset by the platform", func(t *testing.T) {
		mailer.RegisterConnections(accountsFunc(func(context.Context, string, string) (mailer.Account, error) {
			a := acme.Account
			a.Password = "old"
			return a, nil
		}))
		defer mailer.RegisterConnections(accounts)
		acme.Account.Password = "changed"
		defer func() { acme.Account.Password = "" }()
		ours := len(platform.Messages())
		require.Error(t, send("core.password_reset", "ana.perso@gmail.test"))
		for _, m := range platform.Messages()[ours:] {
			require.NotContains(t, m.To, "ana.perso@gmail.test")
		}
		_, err := store.ConnPool.Exec(ctx, `DELETE FROM core_email_deliveries WHERE kind <> 'core.password_reset'`)
		require.NoError(t, err)
		account, status, class := lastDelivery(t, store)
		require.Equal(t, "conn-acme", account)
		require.Equal(t, mailer.StatusFailed, status)
		require.Equal(t, "auth", class)
	})
}
