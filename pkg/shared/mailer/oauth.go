package mailer

import (
	"errors"
	"fmt"
	"strings"
)

// ErrSignInAgain is an account whose grant the provider no longer honours: a
// person must connect it again.
var ErrSignInAgain = errors.New("connect this mailbox again: its provider no longer accepts the sign-in")

// ErrSignInUnavailable is a token that could not be renewed right now. The next
// email tries again.
var ErrSignInUnavailable = errors.New("the mail provider's sign-in did not answer")

// XOAuth2 signs in with an access token in place of a password. It is the SASL
// client both of our IMAP libraries ask for.
type XOAuth2 struct{ Username, AccessToken string }

func (x XOAuth2) Start() (mechanism string, response []byte, err error) {
	return "XOAUTH2", []byte("user=" + x.Username + "\x01auth=Bearer " + x.AccessToken + "\x01\x01"), nil
}

// Next answers the provider's reason with nothing, which is how it is asked to
// end the exchange with a refusal.
func (x XOAuth2) Next([]byte) ([]byte, error) { return []byte{}, nil }

// Mailbox is where and as whom to read email. AccessToken, when set, takes the
// place of Password.
type Mailbox struct {
	Host        string
	Port        int
	Username    string
	Password    string
	AccessToken string
	ImplicitTLS bool
}

// MailboxFromCreds reads a resolved email_imap connection, or a mailbox
// somebody signed in to at their provider.
func MailboxFromCreds(creds map[string]any) (Mailbox, error) {
	m := Mailbox{
		Host:        CredString(creds, "host"),
		Port:        CredInt(creds, "port", 993),
		Username:    CredString(creds, "username"),
		Password:    CredString(creds, "password"),
		AccessToken: CredString(creds, "access_token"),
	}
	if m.AccessToken != "" {
		m.Host, m.Port = CredString(creds, "imap_host"), CredInt(creds, "imap_port", 993)
	}
	m.ImplicitTLS = CredBool(creds, "tls") || m.Port == 993
	if m.Host == "" {
		return m, errors.New("this connection has no IMAP server set")
	}
	return m, nil
}

// explained adds what to do about a refusal whose words do not say it.
func explained(err error) error {
	if err == nil {
		return nil
	}
	if advice := adviceOn(err.Error()); advice != "" {
		return fmt.Errorf("%w. %s", err, advice)
	}
	return err
}

func withAdvice(answer string) string {
	if advice := adviceOn(answer); advice != "" {
		return answer + ". " + advice
	}
	return answer
}

func adviceOn(answer string) string {
	if strings.Contains(answer, "5.7.139") && strings.Contains(strings.ToLower(answer), "smtpclientauthentication") {
		return "In the Microsoft 365 admin center, open this user, then Mail, then Manage email apps, and turn on Authenticated SMTP."
	}
	return ""
}
