package mailer_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/cto-up/core-lib/pkg/shared/egress"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
	"github.com/cto-up/core-lib/pkg/shared/mailer/mailtest"
)

func hello(to string) mailer.Message {
	return mailer.Message{Kind: "test.hello", To: []string{to}, Subject: "Hello", Body: "Hi"}
}

func TestSendWithPlainLoginOverBothTransports(t *testing.T) {
	for name, implicit := range map[string]bool{"STARTTLS": false, "implicit TLS": true} {
		t.Run(name, func(t *testing.T) {
			srv := mailtest.New(t, "team@acme.test", implicit)
			require.NoError(t, mailer.Send(context.Background(), srv.Account, hello("ana@globex.test")))
			require.Len(t, srv.Messages(), 1)
			require.Equal(t, []string{"ana@globex.test"}, srv.Messages()[0].To)

			wrong := srv.Account
			wrong.Password = "wrong"
			require.ErrorContains(t, mailer.Send(context.Background(), wrong, hello("ana@globex.test")), "535")
		})
	}
}

func TestATenantsServerOnAPrivateNetworkIsRefused(t *testing.T) {
	for name, implicit := range map[string]bool{"STARTTLS": false, "implicit TLS": true} {
		t.Run(name, func(t *testing.T) {
			srv := mailtest.New(t, "team@acme.test", implicit)
			c := config.Current()
			c.Network.AllowPrivateMailHosts = false
			config.Set(c)

			err := mailer.Send(context.Background(), srv.Account, hello("ana@globex.test"))
			require.ErrorIs(t, err, egress.ErrRefused)

			relay := srv.Account
			relay.Ref = mailer.SystemRef
			require.NoError(t, mailer.Send(context.Background(), relay, hello("ana@globex.test")), "the operator's own relay")
			require.Len(t, srv.Messages(), 1)
		})
	}
}
