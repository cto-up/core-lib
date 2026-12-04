// Package mailer is the platform's one email sender: a tenant's own email_smtp
// connection (workflow send_email, the agent's send_email tool) and the
// platform relay (password resets, invitations, approvals, alerts) both go
// through Send.
//
// It began in tooling-lib, where it merged the workflow node's and the agent
// tool's two copies (ADR 059 §4). It moved here (ADR 090) because system mail
// lives in core-lib, which cannot import tooling-lib, and a second sender for
// system mail meant no single place to record that a mail left.
//
// Which files a message carries is each engine's own vocabulary, so each engine
// resolves its own files and hands over []Attachment. Everything downstream of
// that — the ceiling, the MIME, the TLS mode, the transport — is here, once.
package mailer

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	netmail "net/mail"
	"regexp"
	"strings"

	"github.com/wneessen/go-mail"

	"github.com/cto-up/core-lib/pkg/shared/egress"
	"github.com/cto-up/core-lib/pkg/shared/mailer/internal/roots"
)

// MaxAttachmentBytes bounds one message's attachments.
//
// Checked here rather than left to the server, so the failure names the total
// and the limit instead of arriving as a 552 from a remote mid-send, after the
// connection is open and part of the message has gone.
const MaxAttachmentBytes = 20 << 20

// Account is the connection's half of the arrangement: where to send, as whom,
// and with what login.
//
// The fields are the email_smtp connection's, because that is the row both
// engines already spend. ImplicitTLS is the one translation: the connection
// spells the transport as a bool, and the two transports are implicit TLS on
// 465 or STARTTLS everywhere else. There is no third option — plaintext is not
// offered, and cert verification is never disabled.
type Account struct {
	Host     string
	Port     int
	Username string
	Password string
	// AccessToken, when set, signs in by XOAUTH2 in place of Password.
	AccessToken string
	From        string
	FromName    string
	ImplicitTLS bool
	// HELODomain sets the EHLO name when the relay insists on a specific one.
	// Empty lets go-mail use the local hostname.
	HELODomain string
	// Ref is what the delivery log records as the account: "system" for the
	// platform relay, else the email_smtp connection id.
	Ref string
}

// AccountFromCreds reads a resolved email_smtp connection, or a mailbox somebody
// signed in to at their provider.
//
// Both engines resolved this map field-for-field in their own copy; the key
// names are the connection type's, not either engine's.
func AccountFromCreds(creds map[string]any) (Account, error) {
	a := Account{
		Host:        CredString(creds, "host"),
		Port:        CredInt(creds, "port", 587),
		Username:    CredString(creds, "username"),
		Password:    CredString(creds, "password"),
		AccessToken: CredString(creds, "access_token"),
		From:        CredString(creds, "from"),
		FromName:    CredString(creds, "from_name"),
		ImplicitTLS: CredBool(creds, "tls"),
		HELODomain:  CredString(creds, "helo_domain"),
	}
	if a.AccessToken != "" {
		a.Host, a.Port = CredString(creds, "smtp_host"), CredInt(creds, "smtp_port", 587)
	}
	if a.Host == "" {
		return a, fmt.Errorf("this connection has no SMTP server set")
	}
	if a.From == "" {
		return a, fmt.Errorf("this connection has no from address set")
	}
	return a, nil
}

// Attachment is one file to travel with the message, already resolved by
// whichever engine is sending.
//
// Open is a function rather than an io.Reader so that nothing is read — and no
// stream is left dangling — when the message turns out to be malformed, or when
// an earlier attachment has already pushed the total over the ceiling.
type Attachment struct {
	Name string
	Size int64
	Open func(context.Context) (io.ReadCloser, error)
	// Inline EMBEDS the file in the body instead of hanging it off the message,
	// so an HTML body can show it with <img src="cid:NAME"> where NAME is this
	// Name. The Content-ID is the name, which is why the two must agree: a body
	// referencing a cid nothing embeds renders a broken image, and that is the
	// only way this can fail — silently, at the reader.
	//
	// One flag on one list rather than a second list on Message, so the ceiling
	// below counts embedded and attached files in a single sweep and neither
	// engine grows a parallel path for the same bytes.
	Inline bool
}

// Message is what to send. Addresses are already split: each engine's parameter
// takes a different shape (a comma string, a JSON array) and AddressList is here
// for the ones that take the comma form.
type Message struct {
	// Kind names what the message is ("core.password_reset",
	// "workflow.send_email"). Required: it is what the delivery log shows in
	// place of the subject.
	Kind   string
	Origin Origin
	// TenantID the mail is sent for. Empty is platform mail that belongs to
	// no tenant.
	TenantID string
	// PlatformFrom replaces the system address when the platform's relay sends
	// it; an organization's own account keeps its own.
	PlatformFrom string
	// Author is the member the email is written for, such as who organises the
	// meeting it invites to: their name is shown over the account's address, and
	// replies reach them. Never their address: a server may refuse or rewrite
	// it, and none says so beforehand.
	Author      netmail.Address
	To          []string
	Cc          []string
	Bcc         []string
	ReplyTo     string
	Subject     string
	Body        string
	HTML        bool
	Attachments []Attachment
	// Calendar is an iCalendar object sent as the last alternative of the
	// body, with its method (RFC 6047 §2.4). A calendar app reads an
	// invitation, an update or a cancellation from that part; a .ics that is
	// only attached is a file to open.
	Calendar *Calendar
	// Headers are written verbatim, after the ones the message builds itself.
	// A name or value carrying CR or LF is refused: it would let the value
	// write headers of its own.
	Headers map[string]string
}

// Calendar is an iCalendar object and its iTIP method (REQUEST, CANCEL…),
// which must be the METHOD written in ICS.
type Calendar struct {
	Method string
	ICS    []byte
}

// Origin is the run a message was sent from, when there is one.
type Origin struct {
	Type string // OriginWorkflowRun | OriginAgentRun
	ID   string
}

const (
	OriginWorkflowRun = "workflow_run"
	OriginAgentRun    = "agent_run"
)

// SizeError is the attachment ceiling, reported rather than phrased: the engines
// address different readers ("this step" vs a model being told why its tool
// call failed), so each writes its own sentence around these two numbers.
type SizeError struct{ Total, Max int64 }

func (e *SizeError) Error() string {
	return fmt.Sprintf("attachments total %d bytes, over the %d byte limit", e.Total, e.Max)
}

// AttachError is a file that could not be read back at send time — collected,
// or belonging to another tenant. Carries the name so the caller can say which.
type AttachError struct {
	Name string
	Err  error
}

func (e *AttachError) Error() string { return fmt.Sprintf("attaching %s: %v", e.Name, e.Err) }
func (e *AttachError) Unwrap() error { return e.Err }

// Compose builds the MIME message, attachments included.
//
// Everything that can fail without touching the network fails HERE, before
// Client is ever dialled: a bad address, a missing file, an oversized set.
// Sending is the side effect that cannot be taken back, and half a message
// going out before the attachment step notices is the worst of both.
func Compose(ctx context.Context, a Account, m Message) (*mail.Msg, error) {
	if strings.TrimSpace(m.Kind) == "" {
		return nil, fmt.Errorf("the message has no kind")
	}
	msg := mail.NewMsg()
	if a.FromName != "" {
		if err := msg.FromFormat(a.FromName, a.From); err != nil {
			return nil, fmt.Errorf("the from address %q is not valid", a.From)
		}
	} else if err := msg.From(a.From); err != nil {
		return nil, fmt.Errorf("the from address %q is not valid", a.From)
	}
	setMessageID(msg, a.From)

	if len(m.To) == 0 {
		return nil, fmt.Errorf("there is no recipient — the To field resolved to nothing")
	}
	if err := msg.To(m.To...); err != nil {
		return nil, fmt.Errorf("a recipient is not a valid address: %w", err)
	}
	if len(m.Cc) > 0 {
		if err := msg.Cc(m.Cc...); err != nil {
			return nil, fmt.Errorf("a Cc recipient is not a valid address: %w", err)
		}
	}
	if len(m.Bcc) > 0 {
		if err := msg.Bcc(m.Bcc...); err != nil {
			return nil, fmt.Errorf("a Bcc recipient is not a valid address: %w", err)
		}
	}
	if m.ReplyTo != "" {
		if err := msg.ReplyTo(m.ReplyTo); err != nil {
			return nil, fmt.Errorf("the reply-to address %q is not valid", m.ReplyTo)
		}
	}

	for name, value := range m.Headers {
		if err := validHeader(name, value); err != nil {
			return nil, err
		}
		msg.SetGenHeader(mail.Header(name), value)
	}

	msg.Subject(m.Subject)
	if m.HTML {
		// A client that cannot render HTML would otherwise show nothing. The HTML
		// comes last: RFC 2046 makes the last alternative the preferred one.
		msg.SetBodyString(mail.TypeTextPlain, StripTags(m.Body))
		msg.AddAlternativeString(mail.TypeTextHTML, m.Body)
	} else {
		msg.SetBodyString(mail.TypeTextPlain, m.Body)
	}

	if c := m.Calendar; c != nil {
		if !calendarMethod.MatchString(c.Method) {
			return nil, fmt.Errorf("the calendar method %q is not valid", c.Method)
		}
		msg.AddAlternativeString(mail.ContentType("text/calendar; method="+c.Method), string(c.ICS))
	}

	if err := attach(ctx, msg, m.Attachments); err != nil {
		return nil, err
	}
	return msg, nil
}

// calendarMethod keeps the method a bare token: it is written in a header.
var calendarMethod = regexp.MustCompile(`^[A-Z]+$`)

// validHeader refuses a field name outside RFC 5322's printable set or a value
// with a line break in it.
func validHeader(name, value string) error {
	if name == "" {
		return fmt.Errorf("a header has no name")
	}
	for _, r := range name {
		if r <= ' ' || r > '~' || r == ':' {
			return fmt.Errorf("the header name %q is not valid", name)
		}
	}
	if strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("the header %s carries a line break", name)
	}
	return nil
}

// attach streams each file into a MIME part, refusing the whole set the moment
// it goes over the ceiling.
//
// The sizes are the ones the caller already knows from the store's metadata, so
// the refusal happens before a single byte is read.
func attach(ctx context.Context, msg *mail.Msg, as []Attachment) error {
	var total int64
	for _, at := range as {
		total += at.Size
		if total > MaxAttachmentBytes {
			return &SizeError{Total: total, Max: MaxAttachmentBytes}
		}
	}
	for _, at := range as {
		rc, err := at.Open(ctx)
		if err != nil {
			return &AttachError{Name: at.Name, Err: err}
		}
		// Both readers consume the stream; go-mail buffers it to build the MIME
		// part, which is why the size ceiling above is the real guard.
		if at.Inline {
			// go-mail writes the embed's own Content-ID as <name>, which is
			// what an <img src="cid:name"> in the body resolves against — the
			// header carries the angle brackets, the cid: URL does not
			// (RFC 2392). Nothing to pass: setting it by hand here would only
			// duplicate the default, and would bypass the filename sanitising
			// the default applies, so a name the writer cleans up would stop
			// matching the cid the body names.
			err = msg.EmbedReader(at.Name, rc)
		} else {
			err = msg.AttachReader(at.Name, rc)
		}
		_ = rc.Close()
		if err != nil {
			return &AttachError{Name: at.Name, Err: err}
		}
	}
	return nil
}

// Client dials as this account.
//
// TLS is mandatory in both branches. go-mail's own default is TLSMandatory, so
// a connection whose `tls` is false gets STARTTLS — not plaintext, which this
// platform does not offer at all.
func (a Account) Client() (*mail.Client, error) {
	opts := []mail.Option{mail.WithPort(a.Port)}
	switch {
	case a.AccessToken != "":
		opts = append(opts, mail.WithSMTPAuth(mail.SMTPAuthXOAUTH2), mail.WithUsername(a.Username), mail.WithPassword(a.AccessToken))
	case a.Username == "":
		opts = append(opts, mail.WithSMTPAuth(mail.SMTPAuthNoAuth))
	default:
		opts = append(opts,
			// Auto-discover rather than a fixed mechanism: providers disagree
			// about PLAIN versus LOGIN, and picking one turns a working
			// credential into an authentication failure on half of them.
			mail.WithSMTPAuth(mail.SMTPAuthAutoDiscover),
			mail.WithUsername(a.Username),
			mail.WithPassword(a.Password),
		)
	}
	tlsConfig := &tls.Config{ServerName: a.Host, MinVersion: tls.VersionTLS12, RootCAs: roots.Pool}
	opts = append(opts, mail.WithTLSConfig(tlsConfig))
	dialer := egress.MailDialer()
	if a.Ref == SystemRef {
		// The operator's own relay may be on the private network.
		dialer = egress.Dialer(true)
	}
	if a.ImplicitTLS {
		// Not WithSSL: with a dialer of ours go-mail would take the link for a
		// clear one and refuse PLAIN. It recognises a *tls.Conn by itself.
		secure := tls.Dialer{NetDialer: dialer, Config: tlsConfig}
		opts = append(opts, mail.WithDialContextFunc(secure.DialContext), mail.WithTLSPolicy(mail.TLSOpportunistic))
	} else {
		opts = append(opts, mail.WithDialContextFunc(dialer.DialContext), mail.WithTLSPolicy(mail.TLSMandatory))
	}
	if a.HELODomain != "" {
		opts = append(opts, mail.WithHELO(a.HELODomain))
	}
	return mail.NewClient(a.Host, opts...)
}

// Send composes and delivers in one call, which is what both callers want.
// Compose separately only when the message itself is under test.
//
// Recipients that must not be written to now are left out; when nobody is left,
// the error says why: ErrSenderStopped or a *SuppressedError. Nobody is written to
// above an organization's daily limit: ErrDailyLimit.
func Send(ctx context.Context, a Account, m Message) error {
	m, withheld := withhold(ctx, a, m)
	if withheld != nil && len(m.To) == 0 {
		return withheld
	}
	if m.Author.Name != "" {
		a.FromName = m.Author.Name
	}
	if m.ReplyTo == "" {
		m.ReplyTo = m.Author.Address
	}
	msg, err := Compose(ctx, a, m)
	if err != nil {
		record(ctx, a, m, "", err, true)
		return err
	}
	client, err := a.Client()
	if err != nil {
		record(ctx, a, m, "", err, false)
		return fmt.Errorf("reach %s: %w", a.Host, err)
	}
	if a.Ref == SystemRef {
		// Brevo gives this header back with a bounce, whatever Message-ID its
		// relay puts on the email.
		msg.SetGenHeader("X-Mailin-custom", msg.GetMessageID())
	}
	undo, err := reserve(ctx, a, m)
	if err != nil {
		recordOutcome(ctx, a, m, recipients(m), "", suppressedOutcome(err))
		return err
	}
	err = client.DialAndSendWithContext(ctx, msg)
	record(ctx, a, m, msg.GetMessageID(), err, false)
	if err != nil {
		undo()
		return fmt.Errorf("send through %s: %w", a.Host, explained(err))
	}
	return nil
}

// AddressList splits the comma-separated form a single-field parameter takes.
// Empty entries are dropped rather than rejected: "{{ manager }}, {{ deputy }}"
// with no deputy is an ordinary shape, not a mistake.
func AddressList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// setMessageID puts the Message-ID on the sender's domain. go-mail's default
// uses the host name, a container id in production, which spam filters score.
func setMessageID(msg *mail.Msg, from string) {
	domain := strings.TrimRight(from[strings.LastIndex(from, "@")+1:], "> ")
	random := make([]byte, 16)
	_, _ = rand.Read(random)
	msg.SetMessageIDWithValue(hex.EncodeToString(random) + "@" + domain)
}

// Elements whose content is never text a reader sees. Go's regexp has no
// backreferences, hence one pattern per element.
var invisibleElements = []*regexp.Regexp{
	regexp.MustCompile(`(?is)<head\b.*?</head\s*>`),
	regexp.MustCompile(`(?is)<style\b.*?</style\s*>`),
	regexp.MustCompile(`(?is)<script\b.*?</script\s*>`),
}

var lineBreak = regexp.MustCompile(`(?i)<br\s*/?>`)

var anchor = regexp.MustCompile(`(?is)<a\b[^>]*?\bhref\s*=\s*"([^"]*)"[^>]*>(.*?)</a\s*>`)

// linkTargets writes each link as "text (target)", or the target alone when
// the text already is it.
func linkTargets(s string) string {
	return anchor.ReplaceAllStringFunc(s, func(a string) string {
		m := anchor.FindStringSubmatch(a)
		target := strings.TrimPrefix(html.UnescapeString(strings.TrimSpace(m[1])), "mailto:")
		text := strings.TrimSpace(html.UnescapeString(stripMarkup(m[2])))
		if text == "" || text == target {
			return html.EscapeString(target)
		}
		return m[2] + " (" + html.EscapeString(target) + ")"
	})
}

// StripTags produces the plain-text alternative. It is deliberately crude — it
// is a fallback for a client that cannot render HTML at all, not a renderer.
func StripTags(s string) string {
	for _, re := range invisibleElements {
		s = re.ReplaceAllString(s, "")
	}
	s = lineBreak.ReplaceAllString(s, "\n")
	return collapseBlankLines(html.UnescapeString(stripMarkup(linkTargets(s))))
}

func stripMarkup(s string) string {
	var b strings.Builder
	depth := 0
	for _, r := range s {
		switch {
		case r == '<':
			depth++
		case r == '>' && depth > 0:
			depth--
		case depth == 0:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// collapseBlankLines trims each line and keeps at most one blank line in a row,
// so a template's indentation does not become the text's.
func collapseBlankLines(s string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" && (len(out) == 0 || out[len(out)-1] == "") {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func CredString(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// CredInt reads a port. JSON numbers arrive as float64, and a form that stored
// one as text is common enough to be worth accepting rather than failing on.
func CredInt(m map[string]any, key string, fallback int) int {
	switch v := m[key].(type) {
	case float64:
		if v > 0 {
			return int(v)
		}
	case int:
		if v > 0 {
			return v
		}
	case json.Number:
		if n, err := v.Int64(); err == nil && n > 0 {
			return int(n)
		}
	case string:
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &n); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func CredBool(m map[string]any, key string) bool {
	switch v := m[key].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	}
	return false
}
