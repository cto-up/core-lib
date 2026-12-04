package mailer_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/shared/mailer"
	"github.com/cto-up/core-lib/pkg/shared/mailer/mailtest"
)

func greeting() mailer.Message {
	return mailer.Message{Kind: "test.oauth", To: []string{"ana@example.com"}, Subject: "Hello", Body: "Hi"}
}

func TestAnAccessTokenSignsInInPlaceOfAPassword(t *testing.T) {
	server := mailtest.New(t, "team@acme.test", false)
	server.Account.Password, server.Account.AccessToken = "", "ya29.good"
	require.NoError(t, mailer.Send(context.Background(), server.Account, greeting()))
	require.Len(t, server.Messages(), 1)

	stale := server.Account
	stale.AccessToken = "ya29.stale"
	err := mailer.Send(context.Background(), stale, greeting())
	require.ErrorContains(t, err, "bad token")
	require.NotContains(t, err.Error(), "ya29")
	class, answer := mailer.Refusal(err)
	require.Equal(t, "auth", class)
	require.NotContains(t, answer, "ya29")
	require.Len(t, server.Messages(), 1)
}

func TestMicrosoftsSwitchIsNamedInTheError(t *testing.T) {
	server := mailtest.New(t, "team@acme.test", false)
	server.Account.AccessToken = "token"
	server.Refuse("AUTH", "535 5.7.139 Authentication unsuccessful, SmtpClientAuthentication is disabled for the Mailbox.")
	err := mailer.Send(context.Background(), server.Account, greeting())
	require.ErrorContains(t, err, "turn on Authenticated SMTP")
	class, answer := mailer.Refusal(err)
	require.Equal(t, "auth", class)
	require.Contains(t, answer, "turn on Authenticated SMTP")
}

func TestASignedInMailboxSendsAndReadsAtItsTwoServers(t *testing.T) {
	creds := map[string]any{
		"smtp_host": "smtp.gmail.com", "smtp_port": 587, "imap_host": "imap.gmail.com", "imap_port": 993,
		"username": "team@acme.test", "from": "team@acme.test", "access_token": "token",
	}
	account, err := mailer.AccountFromCreds(creds)
	require.NoError(t, err)
	require.Equal(t, mailer.Account{
		Host: "smtp.gmail.com", Port: 587, Username: "team@acme.test", AccessToken: "token", From: "team@acme.test",
	}, account)
	mailbox, err := mailer.MailboxFromCreds(creds)
	require.NoError(t, err)
	require.Equal(t, mailer.Mailbox{
		Host: "imap.gmail.com", Port: 993, Username: "team@acme.test", AccessToken: "token", ImplicitTLS: true,
	}, mailbox)
}

func TestASignInThatEndedIsNotAnUnreadablePassword(t *testing.T) {
	for sentinel, class := range map[error]string{mailer.ErrSignInAgain: "sign_in_again", mailer.ErrSignInUnavailable: "connection"} {
		got, _ := mailer.Refusal(fmt.Errorf("%w: %w", mailer.ErrAccountUnavailable, sentinel))
		require.Equal(t, class, got)
	}
}
