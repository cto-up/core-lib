package mailinbox

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/shared/egress"
)

const (
	user   = "support@acme.test"
	secret = "s3cret"
	folder = "Office"
)

// account is a mailbox on an in-memory server, and what was asked of it.
type account struct {
	t       *testing.T
	addr    string
	mailbox *imapmemserver.User

	mu     sync.Mutex
	opened []string
	bodies int
	onBody func()
	sent   string
}

func newAccount(t *testing.T) *account {
	t.Helper()
	a := &account{t: t, mailbox: imapmemserver.NewUser(user, secret)}
	for _, name := range []string{"INBOX", folder} {
		require.NoError(t, a.mailbox.Create(name, nil))
	}
	mem := imapmemserver.New()
	mem.AddUser(a.mailbox)
	server := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return watched{mem.NewSession(), a}, nil, nil
		},
		InsecureAuth: true,
		Logger:       log.New(io.Discard, "", 0),
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	a.addr = ln.Addr().String()
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	return a
}

type watched struct {
	imapserver.Session
	a *account
}

func (w watched) Select(name string, options *imap.SelectOptions) (*imap.SelectData, error) {
	w.a.mu.Lock()
	w.a.opened = append(w.a.opened, fmt.Sprintf("%s read-only=%v", name, options.ReadOnly))
	w.a.mu.Unlock()
	return w.Session.Select(name, options)
}

func (w watched) Fetch(out *imapserver.FetchWriter, set imap.NumSet, options *imap.FetchOptions) error {
	if len(options.BodySection) == 1 && options.BodySection[0].Specifier == imap.PartSpecifierNone {
		w.a.mu.Lock()
		w.a.bodies++
		onBody := w.a.onBody
		w.a.mu.Unlock()
		if onBody != nil {
			onBody()
		}
	}
	return w.Session.Fetch(out, set, options)
}

func (a *account) box() Mailbox {
	return Mailbox{Host: "mail.acme.test", User: user, Folder: folder,
		Secret: func(context.Context) (string, error) { return secret, nil }}
}

// reader connects without TLS and does not wait between tries.
func (a *account) reader() reader {
	return reader{
		dial: func(ctx context.Context, m Mailbox) (*session, error) {
			conn, err := net.Dial("tcp", a.addr)
			if err != nil {
				return nil, err
			}
			return signIn(ctx, conn, m)
		},
		pause: func(ctx context.Context, _ int) error { return ctx.Err() },
	}
}

func (a *account) read(s Store, h Handler) error {
	return a.reader().read(a.t.Context(), a.box(), s, h)
}

func (a *account) put(name, raw string, arrived time.Time) {
	a.t.Helper()
	_, err := a.mailbox.Append(name, literal{strings.NewReader(raw)}, &imap.AppendOptions{Time: arrived})
	require.NoError(a.t, err)
}

func (a *account) arrive(raws ...string) {
	a.t.Helper()
	for _, raw := range raws {
		a.put(folder, raw, time.Now())
	}
}

// rebuild gives the folder a new UIDVALIDITY, and every email a new number and
// the day of the rebuild.
func (a *account) rebuild(raws ...string) {
	a.t.Helper()
	require.NoError(a.t, a.mailbox.Delete(folder))
	require.NoError(a.t, a.mailbox.Create(folder, nil))
	a.arrive(raws...)
}

type literal struct{ *strings.Reader }

func (l literal) Size() int64 { return l.Reader.Size() }

func email(id string, headers ...string) string {
	return emailOn(time.Now(), id, headers...)
}

func emailOn(day time.Time, id string, headers ...string) string {
	return strings.Join(append(headers,
		"Message-ID: <"+id+"@client.test>",
		"From: Marc <marc@client.test>",
		"Subject: "+id,
		"Date: "+day.Format(time.RFC1123Z),
	), "\r\n") + "\r\n\r\nBonjour " + id
}

type memory struct {
	mu            sync.Mutex
	validity, uid uint32
	seen          map[string]bool
	failSave      error
}

func newMemory() *memory { return &memory{seen: map[string]bool{}} }

func (s *memory) Position(context.Context) (uint32, uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.validity, s.uid, nil
}

func (s *memory) Save(ctx context.Context, validity, uid uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := errors.Join(ctx.Err(), s.failSave); err != nil {
		return err
	}
	s.validity, s.uid = validity, uid
	return nil
}

func (s *memory) Seen(_ context.Context, hash string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seen[hash], nil
}

func (s *memory) MarkSeen(ctx context.Context, hash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s.seen[hash] = true
	return nil
}

// inbox is a handler that claims everything, unless claim says otherwise.
type inbox struct {
	automatic bool
	claim     func(m Mail) (bool, error)
	got       []Mail
}

func (h *inbox) Name() string    { return "inbox" }
func (h *inbox) Automatic() bool { return h.automatic }
func (h *inbox) Claim(_ context.Context, m Mail) (bool, error) {
	h.got = append(h.got, m)
	if h.claim != nil {
		return h.claim(m)
	}
	return true, nil
}

func (h *inbox) subjects() []string {
	subjects := []string{}
	for _, m := range h.got {
		subjects = append(subjects, m.Subject)
	}
	return subjects
}

// started is a store whose first Read is done.
func started(t *testing.T, a *account) *memory {
	t.Helper()
	s := newMemory()
	require.NoError(t, a.read(s, &inbox{}))
	return s
}

func TestNewEmailIsHandedOverOnceAndStaysUnread(t *testing.T) {
	a := newAccount(t)
	a.arrive(email("before"))
	a.put("INBOX", email("elsewhere"), time.Now())
	s, h := newMemory(), &inbox{}

	require.NoError(t, a.read(s, h))
	assert.Empty(t, h.got, "the emails already there are not new")

	a.arrive(email("one"), email("two"))
	require.NoError(t, a.read(s, h))
	require.NoError(t, a.read(s, h))
	assert.Equal(t, []string{"one", "two"}, h.subjects())

	status, err := a.mailbox.Status(folder, &imap.StatusOptions{NumUnseen: true})
	require.NoError(t, err)
	assert.EqualValues(t, 3, *status.NumUnseen)
	assert.Equal(t, []string{"Office read-only=true"}, slices.Compact(a.opened))
}

func TestFirstReadOfAnEmptyFolder(t *testing.T) {
	a := newAccount(t)
	s, h := started(t, a), &inbox{}
	a.arrive(email("one"))
	require.NoError(t, a.read(s, h))
	assert.Equal(t, []string{"one"}, h.subjects())
}

func TestMailCarriesWhatAReplyNeeds(t *testing.T) {
	a := newAccount(t)
	s, h := started(t, a), &inbox{}
	a.arrive("Message-ID: <3@client.test>\r\nIn-Reply-To: <2@acme.test>\r\n" +
		"References: <1@client.test>\r\n <2@acme.test>\r\n" +
		"From: =?iso-8859-1?Q?Zo=E9?= <zoe@client.test>\r\nSubject: =?utf-8?Q?R=C3=A9ponse?=\r\n" +
		"Date: Tue, 01 Dec 2026 10:00:00 +0100\r\n" +
		"Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nVoici.\r\n" +
		"--b\r\nContent-Type: application/pdf\r\nContent-Transfer-Encoding: base64\r\n" +
		"Content-Disposition: attachment; filename=\"../facture.pdf\"\r\n\r\n" +
		base64.StdEncoding.EncodeToString([]byte("%PDF")) + "\r\n--b--\r\n")

	require.NoError(t, a.read(s, h))

	require.Len(t, h.got, 1)
	m := h.got[0]
	assert.Equal(t, "3@client.test", m.MessageID)
	assert.Equal(t, []string{"2@acme.test"}, m.InReplyTo)
	assert.Equal(t, []string{"1@client.test", "2@acme.test"}, m.References)
	assert.Equal(t, "Zoé", m.From.Name)
	assert.Equal(t, "zoe@client.test", m.From.Address)
	assert.Equal(t, "Réponse", m.Subject)
	assert.True(t, m.Date.Equal(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)))
	assert.Equal(t, "Voici.", m.Text)
	require.Len(t, m.Attachments, 1)
	assert.Equal(t, "facture.pdf", m.Attachments[0].Name)
	assert.Equal(t, "%PDF", string(m.Attachments[0].Data))
}

func TestAutomaticEmailGoesOnlyToWhoAsksForIt(t *testing.T) {
	a := newAccount(t)
	person, bounces := started(t, a), started(t, a)
	a.arrive(
		email("away", "Auto-Submitted: auto-replied (vacation)"),
		email("bulk", "Precedence: Bulk"),
		email("list", "List-Id: <news.client.test>"),
		"From: Support <Support@acme.test>\r\nSubject: ours\r\nMessage-ID: <o@acme.test>\r\n\r\nBonjour",
		email("person", "Auto-Submitted: no"),
	)
	h := &inbox{}
	require.NoError(t, a.read(person, h))
	assert.Equal(t, []string{"person"}, h.subjects())
	assert.Equal(t, 1, a.bodies, "the content of an email left aside is not read")

	h = &inbox{automatic: true}
	require.NoError(t, a.read(bounces, h))
	assert.Equal(t, []string{"away", "bulk", "list", "ours", "person"}, h.subjects())
	assert.True(t, h.got[0].Automatic)
	assert.False(t, h.got[4].Automatic)
}

func TestNothingIsKeptOfAnEmailNobodyClaims(t *testing.T) {
	a := newAccount(t)
	s := started(t, a)
	a.arrive(email("one"))
	h := &inbox{claim: func(Mail) (bool, error) { return false, nil }}
	require.NoError(t, a.read(s, h))
	require.NoError(t, a.read(s, h))
	assert.Len(t, h.got, 1)
	assert.Empty(t, s.seen)
}

func TestARebuiltMailboxNeitherDoublesNorSkips(t *testing.T) {
	a := newAccount(t)
	old := emailOn(time.Now().Add(-Memory-24*time.Hour), "last year")
	before, one, two := email("before"), email("one"), email("two")
	a.arrive(old, before)
	s, h := started(t, a), &inbox{}
	a.arrive(one)
	require.NoError(t, a.read(s, h))

	a.rebuild(two, old, before, one)
	require.NoError(t, a.read(s, h))
	assert.Equal(t, []string{"one", "two"}, h.subjects())

	a.arrive(email("three"))
	require.NoError(t, a.read(s, h))
	assert.Equal(t, []string{"one", "two", "three"}, h.subjects())
}

func TestAStopWhileReadingARebuiltMailboxLosesNothing(t *testing.T) {
	a := newAccount(t)
	s := started(t, a)
	a.rebuild(email("one"), email("two"), email("three"))

	ctx, stop := context.WithCancel(t.Context())
	h := &inbox{claim: func(Mail) (bool, error) { stop(); return true, nil }}
	require.ErrorIs(t, a.reader().read(ctx, a.box(), s, h), context.Canceled)
	assert.Equal(t, []string{"one"}, h.subjects())

	h.claim = nil
	require.NoError(t, a.read(s, h))
	assert.Equal(t, []string{"one", "two", "three"}, h.subjects())
}

func TestAFailingHandlerIsTriedFiveTimesAtMost(t *testing.T) {
	a := newAccount(t)
	s := started(t, a)
	a.arrive(email("bad"), email("good"), email("late"))
	late := 0
	h := &inbox{claim: func(m Mail) (bool, error) {
		if m.Subject == "late" {
			late++
		}
		if m.Subject == "bad" || (m.Subject == "late" && late < MaxTries) {
			return false, errors.New("the board is full")
		}
		return true, nil
	}}

	err := a.read(s, h)
	require.ErrorContains(t, err, "inbox failed 5 times on 1 of the emails")
	require.ErrorContains(t, err, "the board is full")
	bad, last := slices.Repeat([]string{"bad"}, MaxTries), slices.Repeat([]string{"late"}, MaxTries)
	want := slices.Concat(bad, []string{"good"}, last)
	assert.Equal(t, want, h.subjects())

	require.NoError(t, a.read(s, h))
	assert.Equal(t, want, h.subjects(), "given up for good")
}

func TestAStopBetweenTriesKeepsTheEmail(t *testing.T) {
	a := newAccount(t)
	s := started(t, a)
	a.arrive(email("one"))
	ctx, stop := context.WithCancel(t.Context())
	h := &inbox{claim: func(Mail) (bool, error) { stop(); return false, errors.New("stopped") }}
	require.ErrorIs(t, a.reader().read(ctx, a.box(), s, h), context.Canceled)

	h = &inbox{}
	require.NoError(t, a.read(s, h))
	assert.Equal(t, []string{"one"}, h.subjects())
}

func TestAnOutageLosesNothingAndKeepsTheOrder(t *testing.T) {
	for name, rebuilt := range map[string]bool{"new emails": false, "a rebuilt mailbox": true} {
		t.Run(name, func(t *testing.T) {
			a := newAccount(t)
			s := started(t, a)
			emails := []string{email("one"), email("two"), email("three")}
			if rebuilt {
				a.rebuild(emails...)
			} else {
				a.arrive(emails...)
			}
			down, handled := true, []string{}
			h := &inbox{claim: func(m Mail) (bool, error) {
				if down && m.Subject != "one" {
					return false, fmt.Errorf("office does not answer: %w", ErrLater)
				}
				handled = append(handled, m.Subject)
				return true, nil
			}}

			const reads = MaxTries + 2
			for range reads {
				require.ErrorIs(t, a.read(s, h), ErrLater)
			}
			assert.Equal(t, append([]string{"one"}, slices.Repeat([]string{"two"}, reads)...), h.subjects(),
				"one try a Read, and nothing past the email it stopped at")

			down = false
			require.NoError(t, a.read(s, h))
			require.NoError(t, a.read(s, h))
			assert.Equal(t, []string{"one", "two", "three"}, handled)
		})
	}
}

func TestAStopSpendsNoTry(t *testing.T) {
	a := newAccount(t)
	s := started(t, a)
	a.arrive(email("one"))
	for range MaxTries + 2 {
		ctx, stop := context.WithCancel(t.Context())
		h := &inbox{claim: func(Mail) (bool, error) { stop(); return false, ctx.Err() }}
		require.ErrorIs(t, a.reader().read(ctx, a.box(), s, h), context.Canceled)
		assert.Len(t, h.got, 1)
	}
	assert.Empty(t, s.seen)

	h := &inbox{}
	require.NoError(t, a.read(s, h))
	assert.Equal(t, []string{"one"}, h.subjects())
}

func TestAnEmailGivenUpIsSaidEvenWhenAnOutageFollows(t *testing.T) {
	a := newAccount(t)
	s := started(t, a)
	a.arrive(email("bad"), email("good"))
	h := &inbox{claim: func(m Mail) (bool, error) {
		if m.Subject == "bad" {
			return false, errors.New("cannot be handled")
		}
		return false, ErrLater
	}}
	err := a.read(s, h)
	require.ErrorIs(t, err, ErrLater)
	require.ErrorContains(t, err, "inbox failed 5 times on 1 of the emails")
}

func TestReplyTo(t *testing.T) {
	long := strings.Repeat("a", maxAddress-len("@b.test")) + "@b.test"
	for name, c := range map[string]struct {
		header        string
		name, address string
	}{
		"absent":                    {"X-None: 1", "", ""},
		"a contact form":            {"Reply-To: =?utf-8?Q?Zo=C3=A9?= <zoe@client.test>", "Zoé", "zoe@client.test"},
		"several":                   {"Reply-To: a@client.test, b@client.test", "", "a@client.test"},
		"unreadable":                {"Reply-To: call me <", "", ""},
		"a line end in the name":    {"Reply-To: =?utf-8?Q?Zo=0D=0ABcc=3A_x=40evil.test?= <zoe@client.test>", "ZoBcc: x@evil.test", "zoe@client.test"},
		"a line end in the address": {"Reply-To: =?utf-8?Q?a=0D=0ABcc:x?=@evil.test", "", ""},
		"the longest":               {"Reply-To: " + long, "", long},
		"too long":                  {"Reply-To: a" + long, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAccount(t)
			s, h := started(t, a), &inbox{}
			a.arrive(email("form", c.header))
			require.NoError(t, a.read(s, h))
			require.Len(t, h.got, 1)
			assert.Equal(t, c.name, h.got[0].ReplyTo.Name)
			assert.Equal(t, c.address, h.got[0].ReplyTo.Address)
			assert.Equal(t, "marc@client.test", h.got[0].From.Address)
		})
	}
}

func TestASubjectCannotAddAHeader(t *testing.T) {
	a := newAccount(t)
	s, h := started(t, a), &inbox{}
	a.arrive("Subject: =?utf-8?Q?hi=0D=0ABcc:_x@evil.test?=\r\n\r\nhi")
	require.NoError(t, a.read(s, h))
	assert.Equal(t, []string{"hiBcc: x@evil.test"}, h.subjects())
}

func TestTwoReadersShareAStore(t *testing.T) {
	a := newAccount(t)
	s := started(t, a)
	a.arrive(email("one"), email("two"), email("three"))

	// The first is stopped while it hands over the second email.
	ctx, stop := context.WithCancel(t.Context())
	first := &inbox{claim: func(m Mail) (bool, error) {
		if m.Subject == "two" {
			stop()
		}
		return true, nil
	}}
	require.ErrorIs(t, a.reader().read(ctx, a.box(), s, first), context.Canceled)
	second := &inbox{}
	require.NoError(t, a.read(s, second))
	assert.Equal(t, []string{"one", "two"}, first.subjects())
	assert.Equal(t, []string{"three"}, second.subjects())
}

// A second reader that runs under the first, as with no lock: what the first
// finished is not handed over again.
func TestAReaderBehindAnotherSkipsWhatItFinished(t *testing.T) {
	a := newAccount(t)
	s := started(t, a)
	a.arrive(email("one"), email("two"))
	first, second := &inbox{}, &inbox{}
	var started atomic.Bool
	a.onBody = func() {
		if !started.Swap(true) {
			assert.NoError(t, a.read(s, second))
		}
	}
	require.NoError(t, a.read(s, first))
	assert.Equal(t, []string{"one", "two"}, second.subjects())
	assert.Equal(t, []string{"one"}, first.subjects(), "between Seen and MarkSeen both have it: the caller's lock prevents that")
}

func TestAnEmailIsNotLostWhenThePositionCannotBeSaved(t *testing.T) {
	a := newAccount(t)
	s, h := started(t, a), &inbox{}
	a.arrive(email("one"), email("two"))
	s.failSave = errors.New("no space")
	require.ErrorContains(t, a.read(s, h), "no space")
	s.failSave = nil
	require.NoError(t, a.read(s, h))
	assert.Equal(t, []string{"one", "two"}, h.subjects())
}

func TestAMachineThatRepeatsItsMessageID(t *testing.T) {
	a := newAccount(t)
	s, h := started(t, a), &inbox{}
	scan := func(day int) string {
		return fmt.Sprintf("Message-ID: <scan@printer>\r\nFrom: scan@client.test\r\nDate: %02d Dec 2026 10:00:00 +0000\r\n\r\nscan", day)
	}
	bare := func(second int) string {
		return fmt.Sprintf("Received: by mx.test; 01 Dec 2026 10:00:%02d +0000\r\nSubject: alarm\r\n\r\nalarm", second)
	}
	a.arrive(scan(1), scan(2), scan(2), bare(1), bare(2))
	require.NoError(t, a.read(s, h))
	assert.Len(t, h.got, 4, "the same email delivered twice is one")
}

func TestAnEmailOverTheLimitIsNamedWithoutItsContent(t *testing.T) {
	a := newAccount(t)
	s, h := started(t, a), &inbox{}
	at, over := email("at"), email("over")
	at += strings.Repeat("a", MaxMessage-len(at))
	over += strings.Repeat("a", MaxMessage+1-len(over))
	a.arrive(at, over)

	require.NoError(t, a.read(s, h))

	require.Equal(t, []string{"at", "over"}, h.subjects())
	assert.False(t, h.got[0].TooLarge)
	assert.NotEmpty(t, h.got[0].Text)
	assert.True(t, h.got[1].TooLarge)
	assert.EqualValues(t, MaxMessage+1, h.got[1].Size)
	assert.Empty(t, h.got[1].Text)
	assert.Equal(t, 1, a.bodies)
}

func TestReadInSeveralRequests(t *testing.T) {
	a := newAccount(t)
	s, h := started(t, a), &inbox{}
	var want []string
	for i := range headersAtOnce + 1 {
		want = append(want, fmt.Sprintf("n%d", i))
		a.arrive(email(want[i]))
	}
	require.NoError(t, a.read(s, h))
	assert.Equal(t, want, h.subjects())
}

func TestFoldersCanBeListedBeforeOneIsChosen(t *testing.T) {
	a := newAccount(t)
	require.NoError(t, a.mailbox.Create("Reçus", nil))
	m := a.box()
	m.Folder = ""
	names, err := a.reader().folders(t.Context(), m)
	require.NoError(t, err)
	assert.Equal(t, []string{"INBOX", "Office", "Reçus"}, names)
	assert.Empty(t, a.opened)
}

func TestWhatStopsAReadIsSaidInWords(t *testing.T) {
	a := newAccount(t)
	wrong := a.box()
	wrong.Secret = func(context.Context) (string, error) { return "wrong", nil }
	err := a.reader().read(t.Context(), wrong, newMemory(), &inbox{})
	assert.ErrorContains(t, err, "the login to mail.acme.test was refused")

	missing := a.box()
	missing.Folder = "Gone"
	err = a.reader().read(t.Context(), missing, newMemory(), &inbox{})
	assert.ErrorContains(t, err, `open the folder "Gone"`)
}

func TestArrivedIsTheMailboxsAndNotTheSenders(t *testing.T) {
	a := newAccount(t)
	s, h := started(t, a), &inbox{}
	arrived := time.Now().Add(-time.Hour).Truncate(time.Second)
	a.put(folder, emailOn(time.Now().Add(-48*time.Hour), "one"), arrived)
	require.NoError(t, a.read(s, h))
	require.Len(t, h.got, 1)
	assert.True(t, h.got[0].Arrived.Equal(arrived), "arrived %v", h.got[0].Arrived)
	assert.False(t, h.got[0].Date.Equal(arrived))
}

func TestARefusalIsToldFromAnOutage(t *testing.T) {
	a := newAccount(t)
	read := func(change func(*Mailbox)) error {
		m := a.box()
		change(&m)
		return a.reader().read(t.Context(), m, newMemory(), &inbox{})
	}
	login := read(func(m *Mailbox) { m.Secret = func(context.Context) (string, error) { return "wrong", nil } })
	require.ErrorIs(t, login, ErrLoginRefused)
	assert.NotErrorIs(t, login, ErrNoFolder)
	missing := read(func(m *Mailbox) { m.Folder = "Gone" })
	require.ErrorIs(t, missing, ErrNoFolder)
	assert.NotErrorIs(t, missing, ErrLoginRefused)
	var refused *imap.Error
	assert.ErrorAs(t, missing, &refused, "what the server said stays there")

	a.addr = "127.0.0.1:1"
	down := read(func(*Mailbox) {})
	require.Error(t, down)
	assert.NotErrorIs(t, down, ErrLoginRefused)
	assert.NotErrorIs(t, down, ErrNoFolder)
}

func TestAServerThatStopsAnsweringIsLeft(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	ctx, stop := context.WithCancel(t.Context())
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_, _ = conn.Write([]byte("* OK [CAPABILITY IMAP4rev1] ready\r\n"))
		// The login arrives and is never answered.
		_, _ = conn.Read(make([]byte, 100))
		stop()
	}()
	a := &account{t: t, addr: ln.Addr().String()}
	err = a.reader().read(ctx, a.box(), newMemory(), &inbox{})
	assert.ErrorIs(t, err, context.Canceled)
}

func TestMailboxIsCheckedFirst(t *testing.T) {
	a := newAccount(t)
	check := func(change func(*Mailbox)) error {
		m := a.box()
		change(&m)
		return m.check(true)
	}
	assert.NoError(t, check(func(m *Mailbox) { m.Folder = strings.Repeat("é", maxField) }))
	assert.ErrorContains(t, check(func(m *Mailbox) { m.Folder = strings.Repeat("é", maxField+1) }), "folder is 256 characters; the limit is 255")
	assert.ErrorContains(t, check(func(m *Mailbox) { m.Folder = " " }), "no folder")
	assert.NoError(t, check(func(m *Mailbox) { m.Port = 65535 }))
	assert.Error(t, check(func(m *Mailbox) { m.Port = 65536 }))
	assert.Error(t, check(func(m *Mailbox) { m.Secret = nil }))
}

func TestReadReachesOnlyThePublicInternet(t *testing.T) {
	a := newAccount(t)
	m := a.box()
	m.Host = "127.0.0.1"
	assert.ErrorIs(t, Read(t.Context(), m, newMemory(), &inbox{}), egress.ErrRefused)
	_, err := Folders(t.Context(), m)
	assert.ErrorIs(t, err, egress.ErrRefused)
}

// The reader is used by programs that have no table and no connection.
func TestReaderImportsNothingOfAProduct(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	require.NoError(t, err)
	deps := strings.Fields(string(out))
	require.Contains(t, deps, "github.com/cto-up/core-lib/pkg/shared/mailer/mailread")
	for _, dep := range deps {
		for _, banned := range []string{"database/sql", "jackc/pgx", "pressly/goose", "gin-gonic/gin", "secret-lib", "core-lib/pkg/core", "integration-lib/pkg/connection", "integration-lib/pkg/integration"} {
			assert.NotContains(t, dep, banned)
		}
	}
}
