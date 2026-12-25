package mailinbox

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/cto-up/core-lib/pkg/shared/egress"
	"github.com/cto-up/core-lib/pkg/shared/mailer/mailread"
)

// session is one signed-in connection. The context it was dialled with ends it:
// the client waits for ever on a server that stops answering.
type session struct {
	ctx    context.Context
	client *imapclient.Client
	stop   func() bool
}

func dialTLS(ctx context.Context, m Mailbox) (*session, error) {
	port := m.Port
	if port == 0 {
		port = defaultPort
	}
	dialer := tls.Dialer{NetDialer: egress.MailDialer(), Config: &tls.Config{MinVersion: tls.VersionTLS12}}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(m.Host, strconv.Itoa(port)))
	if err != nil {
		return nil, fmt.Errorf("reach %s: %w", m.Host, err)
	}
	return signIn(ctx, conn, m)
}

func signIn(ctx context.Context, conn net.Conn, m Mailbox) (*session, error) {
	s := &session{ctx: ctx, client: imapclient.New(conn, nil)}
	s.stop = context.AfterFunc(ctx, func() { _ = conn.Close() })
	give := m.Secret
	if m.Token != nil {
		give = m.Token
	}
	secret, err := give(ctx)
	if err != nil {
		s.close()
		return nil, fmt.Errorf("get the mailbox's password or token: %w", err)
	}
	if m.Token != nil {
		err = s.client.Authenticate(xoauth2{m.User, secret})
	} else {
		err = s.client.Login(m.User, secret).Wait()
	}
	if err != nil {
		s.close()
		var refused *imap.Error
		if errors.As(err, &refused) {
			return nil, refusal{ErrLoginRefused, fmt.Errorf("the login to %s was refused: %w", m.Host, err)}
		}
		return nil, s.failed("sign in to "+m.Host, err)
	}
	return s, nil
}

// xoauth2 is the SASL mechanism of Microsoft 365 and Google.
type xoauth2 struct{ user, token string }

func (a xoauth2) Start() (string, []byte, error) {
	return "XOAUTH2", []byte("user=" + a.user + "\x01auth=Bearer " + a.token + "\x01\x01"), nil
}

// Next is asked only when the server says why it refuses.
func (xoauth2) Next([]byte) ([]byte, error) {
	return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Text: "the token was refused"}
}

// refusal is error, which errors.Is finds under a name of this package too.
type refusal struct {
	is error
	error
}

func (r refusal) Unwrap() []error { return []error{r.is, r.error} }

func (s *session) close() {
	s.stop()
	_ = s.client.Close()
}

// failed says that the time was up rather than that a connection closed.
func (s *session) failed(what string, err error) error {
	if ctxErr := s.ctx.Err(); ctxErr != nil {
		err = ctxErr
	}
	return fmt.Errorf("%s: %w", what, err)
}

func (s *session) folders() ([]string, error) {
	list, err := s.client.List("", "*", nil).Collect()
	if err != nil {
		return nil, s.failed("list the folders", err)
	}
	names := make([]string, 0, len(list))
	for _, f := range list {
		if !slices.Contains(f.Attrs, imap.MailboxAttrNoSelect) && !slices.Contains(f.Attrs, imap.MailboxAttrNonExistent) {
			names = append(names, f.Mailbox)
		}
	}
	return names, nil
}

// open is EXAMINE: the server refuses any change through this session.
func (s *session) open(folder string) (*imap.SelectData, error) {
	box, err := s.client.Select(folder, &imap.SelectOptions{ReadOnly: true}).Wait()
	if err != nil {
		failed := s.failed(fmt.Sprintf("open the folder %q", folder), err)
		if refused := (*imap.Error)(nil); errors.As(failed, &refused) {
			return nil, refusal{ErrNoFolder, failed}
		}
		return nil, failed
	}
	if box.UIDValidity == 0 {
		return nil, fmt.Errorf("open the folder %q: this server does not number its emails (UIDVALIDITY), so none could be read once only", folder)
	}
	return box, nil
}

func (s *session) search(criteria *imap.SearchCriteria) ([]imap.UID, error) {
	found, err := s.client.UIDSearch(criteria, nil).Wait()
	if err != nil {
		return nil, s.failed("look for new emails", err)
	}
	uids := found.AllUIDs()
	slices.Sort(uids)
	return uids, nil
}

// newest is the highest number given so far; not every server says the next one.
func (s *session) newest(box *imap.SelectData) (uint32, error) {
	if box.UIDNext > 0 {
		return uint32(box.UIDNext) - 1, nil
	}
	uids, err := s.search(&imap.SearchCriteria{})
	if err != nil || len(uids) == 0 {
		return 0, err
	}
	return uint32(uids[len(uids)-1]), nil
}

// envelope is what is known of an email before its content is asked for.
type envelope struct {
	uid  uint32
	hash string
	mail Mail
}

// maxHeaders is what is read of one email's headers.
const maxHeaders = 64 << 10

func (s *session) envelopes(uids []imap.UID, user string) ([]envelope, error) {
	found, err := s.fetch(uids, &imap.FetchOptions{
		UID: true, RFC822Size: true, InternalDate: true,
		BodySection: []*imap.FetchItemBodySection{{
			Specifier: imap.PartSpecifierHeader, HeaderFields: headerFields,
			Partial: &imap.SectionPartial{Size: maxHeaders}, Peek: true,
		}},
	}, maxHeaders)
	if err != nil {
		return nil, s.failed("read the emails' headers", err)
	}
	envelopes := make([]envelope, 0, len(found))
	for _, f := range found {
		e := envelope{uid: uint32(f.uid)}
		e.mail, e.hash = readHeaders(f.data, user)
		e.mail.Size, e.mail.Arrived = f.size, f.arrived
		if e.mail.Date.IsZero() {
			e.mail.Date = f.arrived
		}
		envelopes = append(envelopes, e)
	}
	slices.SortFunc(envelopes, func(a, b envelope) int { return cmp.Compare(a.uid, b.uid) })
	return envelopes, nil
}

// content adds the text and the attachments; false is an email deleted since.
func (s *session) content(e *envelope) (bool, error) {
	if e.mail.Size > MaxMessage {
		e.mail.TooLarge = true
		return true, nil
	}
	found, err := s.fetch([]imap.UID{imap.UID(e.uid)}, &imap.FetchOptions{
		UID:         true,
		BodySection: []*imap.FetchItemBodySection{{Peek: true}},
	}, MaxMessage+1)
	if err != nil {
		return false, s.failed("read an email", err)
	}
	if len(found) == 0 {
		return false, nil
	}
	raw := found[0].data
	// The size the server gave is only what it said.
	if len(raw) > MaxMessage {
		e.mail.TooLarge, e.mail.Size = true, max(e.mail.Size, int64(len(raw)))
		return true, nil
	}
	e.mail.Text, _, e.mail.Attachments = mailread.Message(bytes.NewReader(raw), MaxMessage)
	return true, nil
}

type fetched struct {
	uid     imap.UID
	size    int64
	arrived time.Time
	data    []byte
}

// fetch keeps at most limit bytes of each email, whatever the server sends.
func (s *session) fetch(uids []imap.UID, options *imap.FetchOptions, limit int64) ([]fetched, error) {
	cmd := s.client.Fetch(imap.UIDSetNum(uids...), options)
	var all []fetched
	var failed error
	for msg := cmd.Next(); msg != nil; msg = cmd.Next() {
		var f fetched
		for item := msg.Next(); item != nil; item = msg.Next() {
			switch item := item.(type) {
			case imapclient.FetchItemDataUID:
				f.uid = item.UID
			case imapclient.FetchItemDataRFC822Size:
				f.size = item.Size
			case imapclient.FetchItemDataInternalDate:
				f.arrived = item.Time
			case imapclient.FetchItemDataBodySection:
				if item.Literal == nil {
					continue
				}
				data, err := io.ReadAll(io.LimitReader(item.Literal, limit))
				f.data, failed = data, errors.Join(failed, err)
			}
		}
		if slices.Contains(uids, f.uid) {
			all = append(all, f)
		}
	}
	return all, errors.Join(cmd.Close(), failed)
}
