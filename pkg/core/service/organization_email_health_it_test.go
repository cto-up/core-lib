//go:build testutils

package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
	"github.com/cto-up/core-lib/pkg/shared/mailer/mailtest"
)

var acmeEmail = OrganizationEmailRef{TenantID: "acme", UserID: "ana"}

// oneAccount is a connection store with one account, which can become unreadable.
type oneAccount struct {
	mailer.Connections
	account mailer.Account
	lost    bool
}

func (o *oneAccount) Account(context.Context, string, string) (mailer.Account, error) {
	if o.lost {
		return mailer.Account{}, errors.New("the key changed")
	}
	return o.account, nil
}
func (o *oneAccount) List(context.Context, string) ([]mailer.Connection, error) { return nil, nil }

func TestAnOrganizationsAccountThatStopsSending(t *testing.T) {
	ctx := context.Background()
	store := testutils.NewTestStore(t)
	require.NoError(t, mailer.SetDeliveryLog(store, make([]byte, 32)))
	t.Cleanup(mailer.ForgetDeliveryLog)
	clock := time.Date(2026, 12, 5, 14, 5, 0, 0, time.UTC)
	mailer.SetClock(func() time.Time { return clock })

	platform := mailtest.New(t, "noreply@platform.test", false)
	platform.AsPlatform(t)
	set := config.Current()
	set.Site.Domain = "office.test"
	config.Set(set)
	acme := mailtest.New(t, "team@acme.test", false)
	connections := &oneAccount{account: acme.Account}
	mailer.RegisterConnections(connections)
	t.Cleanup(func() { mailer.RegisterConnections(nil) })

	for _, sql := range []string{
		`INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id) VALUES ('acme', 'Acme', 'acme', false, 'ana'), ('globex', 'Globex', 'globex', false, 'gus')`,
		`INSERT INTO core_users (id, email, profile, roles) VALUES ('ana', 'ana@acme.test', '{}', '{}'), ('abe', 'abe@acme.test', '{}', '{}'),
			('bob', 'bob@acme.test', '{}', '{}'), ('old', 'old@acme.test', '{}', '{}'), ('gus', 'gus@globex.test', '{}', '{}')`,
		`INSERT INTO core_user_tenant_memberships (user_id, tenant_id, roles, status, joined_at) VALUES ('ana', 'acme', '{CUSTOMER_ADMIN}', 'active', now()),
			('abe', 'acme', '{ADMIN}', 'active', now()), ('bob', 'acme', '{USER}', 'active', now()), ('old', 'acme', '{ADMIN}', 'inactive', now()), ('gus', 'globex', '{ADMIN}', 'active', now())`,
	} {
		_, err := store.ConnPool.Exec(ctx, sql)
		require.NoError(t, err)
	}
	restart := func() {
		t.Helper()
		_, err := store.ConnPool.Exec(ctx, `DELETE FROM core_organization_email`)
		require.NoError(t, err)
		_, err = store.ConnPool.Exec(ctx, `INSERT INTO core_organization_email (tenant_id, connection_id, confirmed_at, updated_by) VALUES ('acme', 'connection-1', now(), 'ana')`)
		require.NoError(t, err)
	}
	send := func() error {
		return mailer.SendSystem(ctx, mailer.Message{Kind: "lms.reminder", TenantID: "acme", To: []string{"lea@x.test"}, Subject: "Reminder", Body: "x"})
	}
	seen := 0
	alerts := func() (out []mailtest.Message) {
		out = platform.Messages()[seen:]
		seen += len(out)
		return out
	}
	settings := NewOrganizationEmailService(store)
	health := func() *OrganizationEmailHealth {
		t.Helper()
		got, err := settings.Get(ctx, acmeEmail)
		require.NoError(t, err)
		return got.Health
	}

	t.Run("three refusals in a row tell the administrators once", func(t *testing.T) {
		restart()
		acme.Refuse("MAIL FROM", "553 sender not allowed")
		defer acme.Refuse("MAIL FROM", "")
		began := clock
		require.Error(t, send())
		clock = clock.Add(time.Minute)
		require.Error(t, send())
		require.Empty(t, alerts())
		require.False(t, health().Failing)

		require.Error(t, send())
		told := alerts()
		var to []string
		for _, m := range told {
			to = append(to, m.To...)
		}
		require.ElementsMatch(t, []string{"ana@acme.test", "abe@acme.test"}, to)
		require.Contains(t, told[0].Data, "https://acme.office.test/admin/organization-email")
		require.Contains(t, told[0].Data, "553")

		got := health()
		require.True(t, got.Failing)
		require.WithinDuration(t, began, *got.Since, 0)
		require.Equal(t, "sender_rejected", got.Error)
		require.Equal(t, 3, got.NotSent)

		clock = clock.Add(23 * time.Hour)
		require.Error(t, send())
		require.Empty(t, alerts())
		clock = clock.Add(2 * time.Hour)
		require.Error(t, send())
		require.Len(t, alerts(), 2)
	})

	t.Run("a refused login tells them at once, and an email that leaves ends it", func(t *testing.T) {
		restart()
		connections.account.Password = "changed"
		require.Error(t, send())
		require.Len(t, alerts(), 2)
		require.Equal(t, "auth", health().Error)

		connections.account.Password = acme.Account.Password
		require.NoError(t, send())
		require.Equal(t, &OrganizationEmailHealth{}, health())

		connections.account.Password = "changed again"
		require.Error(t, send())
		require.Len(t, alerts(), 2, "it stopped again")
		connections.account.Password = acme.Account.Password
	})

	t.Run("a password that cannot be read counts as a refused login", func(t *testing.T) {
		restart()
		connections.lost = true
		defer func() { connections.lost = false }()
		require.ErrorIs(t, send(), mailer.ErrAccountUnavailable)
		require.Len(t, alerts(), 2)
		require.Equal(t, "account_unavailable", health().Error)
	})

	t.Run("a refused recipient, or a caller who gave up, says nothing about the server", func(t *testing.T) {
		restart()
		acme.Refuse("RCPT TO:<lea@x.test>", "550 no such user")
		defer acme.Refuse("RCPT TO:<lea@x.test>", "")
		for range 4 {
			require.Error(t, send())
		}
		gone, cancel := context.WithCancel(ctx)
		cancel()
		for range 4 {
			require.Error(t, mailer.Send(gone, acme.Account, mailer.Message{Kind: "lms.reminder", TenantID: "acme", To: []string{"leo@x.test"}, Subject: "x", Body: "x"}))
		}
		require.Empty(t, alerts())
		require.Equal(t, &OrganizationEmailHealth{}, health())
	})

	t.Run("replicas that fail together send one alert", func(t *testing.T) {
		restart()
		connections.account.Password = "changed"
		defer func() { connections.account.Password = acme.Account.Password }()
		var all sync.WaitGroup
		for range 6 {
			all.Go(func() { _ = send() })
		}
		all.Wait()
		require.Len(t, alerts(), 2)
		require.Equal(t, 6, health().NotSent)
	})

	t.Run("the platform's address has no health", func(t *testing.T) {
		restart()
		require.NoError(t, settings.Reset(ctx, acmeEmail))
		require.Nil(t, health())
	})

	for _, m := range platform.Messages() {
		require.False(t, strings.Contains(m.Data, "lea@x.test"), "an alert names no recipient")
	}
}
