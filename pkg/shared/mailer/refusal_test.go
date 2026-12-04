//go:build testutils

package mailer_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
	"github.com/cto-up/core-lib/pkg/shared/mailer/mailtest"
)

func TestRefusalNamesWhatTheServerSaid(t *testing.T) {
	srv := mailtest.New(t, "team@acme.test", false)
	send := func(a mailer.Account) (string, string) {
		t.Helper()
		err := mailer.Send(context.Background(), a, mailer.Message{Kind: "x.test", To: []string{"ana@acme.test"}, Subject: "s", Body: "b"})
		require.Error(t, err)
		return mailer.Refusal(err)
	}

	wrong := srv.Account
	wrong.Password = "wrong"
	class, answer := send(wrong)
	require.Equal(t, "auth", class)
	require.Contains(t, answer, "535")

	closed := srv.Account
	closed.Port = 1
	class, _ = send(closed)
	require.Equal(t, "dial", class)

	srv.Refuse("MAIL FROM", "550 5.7.1 not your address")
	class, answer = send(srv.Account)
	require.Equal(t, "sender_rejected", class)
	require.Contains(t, answer, "not your address")

	c := config.Current()
	c.Network.AllowPrivateMailHosts = false
	config.Set(c)
	class, _ = send(srv.Account)
	require.Equal(t, "host_refused", class)
}
