// Package mailinbox reads the new emails of one folder of a mailbox and hands
// each to a handler, without marking them read. It imports nothing of a
// product: no table, no connection, no job (office#507). Where it stands is
// kept by the caller's Store. SaveSent is the only thing it writes: a copy of
// an email its caller sent.
//
// Two things are the caller's: one lock for each Store, so that two Reads never
// run on it at once, and a handler that recognises a MessageID it has already
// handled, since a stop at the wrong moment hands the same email over again.
//
// Limits: 25 MB an email, 5 tries of a handler and 1 minute a try, 10 minutes a
// Read, 30 days of email looked at again after a mailbox is rebuilt.
package mailinbox

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cto-up/core-lib/pkg/shared/mailer/mailread"
)

const (
	// MaxMessage is the largest email whose content is read.
	MaxMessage = 25 << 20
	// MaxTries is how often a handler that fails is given the same email.
	MaxTries = 5
	// Memory is how long a Store must keep what MarkSeen gave it. After the
	// mailbox is rebuilt, email older than this is not handed over.
	Memory = 30 * 24 * time.Hour

	maxField       = 255 // characters of a host, a user and a folder
	defaultPort    = 993
	foldersTimeout = time.Minute
	readTimeout    = 10 * time.Minute
	claimTimeout   = time.Minute
	storeTimeout   = 10 * time.Second
)

// ErrLater is what a Handler's error wraps when it is not about the email.
var ErrLater = errors.New("not now, try again later")

// Read and Folders answer an error that wraps one of these when the server is
// there and says no: what to correct is then the settings.
var (
	ErrLoginRefused = errors.New("the login was refused")
	ErrNoFolder     = errors.New("there is no such folder, or it cannot be opened")
)

// Mailbox is one folder of an account, reached by IMAP over TLS. Port 0 is 993.
// Secret gives the password when it is needed. Token, when set, gives an
// OAuth access token in its place (SASL XOAUTH2: Microsoft 365 and Google).
type Mailbox struct {
	Host   string
	Port   int
	User   string
	Secret func(context.Context) (string, error)
	Token  func(context.Context) (string, error)
	Folder string
}

// Store remembers where the reading of one folder stands: one Store for each
// folder and handler.
//
// Two Reads must not run on the same Store at the same time: between Seen and
// MarkSeen, both would hand over the same email. The caller holds a lock.
type Store interface {
	// Position is what Save was last given, and 0, 0 before that.
	Position(ctx context.Context) (uidValidity, lastUID uint32, err error)
	Save(ctx context.Context, uidValidity, lastUID uint32) error
	Seen(ctx context.Context, messageIDHash string) (bool, error)
	// MarkSeen is kept for Memory, and is no error the second time.
	MarkSeen(ctx context.Context, messageIDHash string) error
}

// Handler is the feature emails belong to.
type Handler interface {
	Name() string
	// Automatic asks for the email no person wrote, and for our own.
	Automatic() bool
	// Claim takes the email, or answers false to leave it. Which error it
	// answers decides whether the email can be lost:
	//
	//   - one that wraps ErrLater, when the email is not the cause: a service
	//     that is down, slow or refuses everybody. Read stops there, and the next
	//     one starts with the same email, however often it takes.
	//   - any other, when this email itself cannot be handled. It is tried
	//     MaxTries times, then given up so that the next ones are read.
	//
	// ctx ends after a minute, which counts as a failed try: a handler that was
	// waiting for a service must wrap ErrLater then too.
	Claim(ctx context.Context, m Mail) (bool, error)
}

// Mail is an email as its sender wrote it: nothing in it is proven, From least
// of all.
type Mail struct {
	// MessageID, InReplyTo and References are without their angle brackets.
	// MessageID is empty when the sender gave none.
	MessageID  string
	InReplyTo  []string
	References []string

	// From has no Address when the sender's cannot be read.
	From mail.Address
	// ReplyTo is where the sender wants the answer, the first address if there
	// are several. It is empty when there is none that can be read.
	ReplyTo mail.Address
	// Subject and the names above hold no line end nor other control character.
	Subject string
	// Date is the sender's, or the arrival when there is none.
	Date time.Time
	// Arrived is when the mailbox took the email, which its sender cannot choose:
	// count and limit by it, not by Date. A provider that rebuilds a mailbox may
	// give every email the day of the rebuild.
	Arrived time.Time

	// Automatic is an email no person wrote, or that this mailbox sent.
	Automatic bool

	// Size is the size of the whole email. Over MaxMessage, TooLarge is true and
	// there is no Text nor Attachments: say so rather than show an empty email.
	Size     int64
	TooLarge bool

	Text        string
	Attachments []mailread.Part
}

// Folders lists the folders that can be read, as the server names them.
func Folders(ctx context.Context, m Mailbox) ([]string, error) {
	return live.folders(ctx, m)
}

// Read hands every email that arrived since the last Read to h, oldest first.
// The first Read of a Store only takes the position: the emails already there
// are not handed over.
//
// An email h fails on MaxTries times is given up, and the next ones are read;
// Read then answers an error that says so. Any other error, ErrLater and the end
// of ctx among them, stops the reading, and the next Read goes on from the same
// email.
func Read(ctx context.Context, m Mailbox, s Store, h Handler) error {
	return live.read(ctx, m, s, h)
}

func (m Mailbox) check(withFolder bool) error {
	fields := []struct{ name, value string }{{"host", m.Host}, {"user", m.User}}
	if withFolder {
		fields = append(fields, struct{ name, value string }{"folder", m.Folder})
	}
	for _, f := range fields {
		if strings.TrimSpace(f.value) == "" {
			return fmt.Errorf("the mailbox has no %s", f.name)
		}
		if n := utf8.RuneCountInString(f.value); n > maxField {
			return fmt.Errorf("the mailbox's %s is %d characters; the limit is %d", f.name, n, maxField)
		}
	}
	if m.Port < 0 || m.Port > 65535 {
		return fmt.Errorf("the mailbox's port is %d; it goes from 1 to 65535, and is usually 993", m.Port)
	}
	if m.Secret == nil && m.Token == nil {
		return errors.New("the mailbox has no password and no token")
	}
	return nil
}
