//go:build testutils

package service

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
	"github.com/cto-up/core-lib/pkg/shared/mailer/mailtest"
)

func TestAnOrganizationsDailyLimit(t *testing.T) {
	ctx := context.Background()
	store := testutils.NewTestStore(t)
	require.NoError(t, mailer.SetDeliveryLog(store, make([]byte, 32)))
	t.Cleanup(mailer.ForgetDeliveryLog)
	clock := time.Date(2026, 12, 5, 23, 50, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	mailer.SetClock(now)

	platform := mailtest.New(t, "noreply@platform.test", false)
	platform.AsPlatform(t)
	acme := mailtest.New(t, "team@acme.test", false)
	mailer.RegisterConnections(&oneAccount{account: acme.Account})
	t.Cleanup(func() { mailer.RegisterConnections(nil) })
	for _, sql := range []string{
		`INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id) VALUES ('acme', 'Acme', 'acme', false, 'ana')`,
		`INSERT INTO core_users (id, email, profile, roles) VALUES ('ana', 'ana@acme.test', '{}', '{}')`,
		`INSERT INTO core_user_tenant_memberships (user_id, tenant_id, roles, status, joined_at) VALUES ('ana', 'acme', '{CUSTOMER_ADMIN}', 'active', now())`,
		`INSERT INTO core_organization_email (tenant_id, connection_id, confirmed_at, updated_by) VALUES ('acme', 'connection-1', now(), 'ana')`,
	} {
		_, err := store.ConnPool.Exec(ctx, sql)
		require.NoError(t, err)
	}
	settings := NewOrganizationEmailService(store)
	settings.now = now
	today := func() int {
		t.Helper()
		got, err := settings.Get(ctx, acmeEmail)
		require.NoError(t, err)
		return got.SentToday
	}
	message := func(kind string, people int) mailer.Message {
		m := mailer.Message{Kind: kind, TenantID: "acme", Subject: "x", Body: "x"}
		for i := range people {
			m.To = append(m.To, fmt.Sprintf("p%d@x.test", i))
		}
		return m
	}
	reminder := func(people int) error { return mailer.SendSystem(ctx, message("lms.reminder", people)) }

	require.NoError(t, reminder(3), "no limit, as before")
	require.Equal(t, 3, today(), "one for each recipient")

	var refusal *OrganizationEmailRefusal
	require.ErrorAs(t, settings.SetDailyMax(ctx, acmeEmail, -1), &refusal)
	require.NoError(t, settings.SetDailyMax(ctx, acmeEmail, 10))
	require.NoError(t, mailer.Send(ctx, acme.Account, message("workflow.send_email", 5)), "a workflow by the same connection")
	require.Equal(t, 8, today())

	acme.Refuse("MAIL FROM", "451 later")
	require.Error(t, reminder(2))
	acme.Refuse("MAIL FROM", "")
	require.Equal(t, 8, today(), "what the server refused does not count")

	err := reminder(3)
	require.ErrorIs(t, err, mailer.ErrDailyLimit)
	require.ErrorContains(t, err, "daily limit of 10 emails")
	require.Len(t, platform.Messages(), 1)
	require.Equal(t, []string{"ana@acme.test"}, platform.Messages()[0].To)
	require.Contains(t, platform.Messages()[0].Data, "daily limit of 10 emails")
	var status, class string
	require.NoError(t, store.ConnPool.QueryRow(ctx, `SELECT status, error_class FROM core_email_deliveries WHERE kind = 'lms.reminder' ORDER BY created_at DESC LIMIT 1`).Scan(&status, &class))
	require.Equal(t, "suppressed/daily_limit", status+"/"+class)
	require.ErrorIs(t, reminder(3), mailer.ErrDailyLimit)
	require.Len(t, platform.Messages(), 1, "told once")

	var all sync.WaitGroup
	before := len(acme.Messages())
	for range 6 {
		all.Go(func() { _ = reminder(1) })
	}
	all.Wait()
	require.Len(t, acme.Messages(), before+2, "replicas together stay under the limit")
	require.Equal(t, 10, today())

	require.NoError(t, mailer.SendSystem(ctx, message("core.password_reset", 1)), "a password reset leaves by the platform")
	require.NoError(t, mailer.Send(ctx, acme.Account, message(mailer.KindOrganizationEmailTest, 1)), "the settings can still be tested")

	clock = clock.Add(time.Hour)
	require.Zero(t, today(), "another day in UTC")
	require.NoError(t, reminder(10))
	require.ErrorIs(t, reminder(1), mailer.ErrDailyLimit)

	require.NoError(t, settings.SetDailyMax(ctx, acmeEmail, 0))
	require.NoError(t, reminder(1))

	// LMS and the organization use one mailbox: one count, the lower limit.
	_, err = store.ConnPool.Exec(ctx, `INSERT INTO core_organization_email (tenant_id, scope, connection_id, daily_max, updated_by) VALUES ('acme', 'lms', 'connection-1', 14, 'ana')`)
	require.NoError(t, err)
	require.NoError(t, mailer.SendSystem(ctx, message("core.tenant_invitation", 2)))
	require.Equal(t, 13, today())
	require.ErrorIs(t, mailer.SendSystem(ctx, message("core.tenant_invitation", 2)), mailer.ErrDailyLimit)
	require.NoError(t, reminder(1))
	require.Equal(t, 14, today())
}
