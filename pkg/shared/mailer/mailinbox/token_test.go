package mailinbox

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
	"github.com/emersion/go-sasl"
	"github.com/stretchr/testify/require"
)

// byToken signs in with XOAUTH2 alone, as Microsoft 365 does.
type byToken struct {
	imapserver.Session
	token string
	said  bool
}

func (s *byToken) AuthenticateMechanisms() []string { return []string{"XOAUTH2"} }

func (s *byToken) Authenticate(mech string) (sasl.Server, error) {
	if mech != "XOAUTH2" {
		return nil, errors.New("not this one")
	}
	return s, nil
}

func (s *byToken) Next(response []byte) ([]byte, bool, error) {
	switch {
	case s.said:
		return nil, false, &imap.Error{Type: imap.StatusResponseTypeNo, Text: "AUTHENTICATE failed"}
	case response == nil:
		return nil, false, nil
	case string(response) == "user="+user+"\x01auth=Bearer "+s.token+"\x01\x01":
		return nil, true, s.Login(user, secret)
	}
	s.said = true
	return []byte(`{"status":"400"}`), false, nil
}

func TestATokenOpensTheMailboxInPlaceOfAPassword(t *testing.T) {
	mem, box := imapmemserver.New(), imapmemserver.NewUser(user, secret)
	require.NoError(t, box.Create(folder, nil))
	mem.AddUser(box)
	server := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return &byToken{Session: mem.NewSession(), token: "good"}, nil, nil
		},
		InsecureAuth: true, Logger: log.New(io.Discard, "", 0),
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	open := func(token string, failed error) error {
		conn, err := net.Dial("tcp", ln.Addr().String())
		require.NoError(t, err)
		s, err := signIn(t.Context(), conn, Mailbox{Host: "mail.acme.test", User: user, Token: func(context.Context) (string, error) { return token, failed }})
		if err == nil {
			s.close()
		}
		return err
	}
	require.NoError(t, open("good", nil))
	refused := open("taken-back", nil)
	require.ErrorIs(t, refused, ErrLoginRefused)
	require.False(t, strings.Contains(refused.Error(), "taken-back"))
	gone := errors.New("sign in again")
	require.ErrorIs(t, open("", gone), gone)
	require.ErrorContains(t, Mailbox{Host: "h", User: user}.check(false), "no password and no token")
}
