package mailinbox

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/mail"
	"regexp"
	"strings"
	"unicode"

	"github.com/emersion/go-message"
	gomail "github.com/emersion/go-message/mail"
	"github.com/emersion/go-message/textproto"
)

var headerFields = []string{
	"Message-ID", "In-Reply-To", "References", "From", "Reply-To", "Subject", "Date",
	"Auto-Submitted", "Precedence", "List-Id", "Received",
}

func readHeaders(raw []byte, user string) (Mail, string) {
	// A header cut at the limit has no empty line after it.
	fields, _ := textproto.ReadHeader(bufio.NewReader(bytes.NewReader(append(bytes.Clone(raw), "\r\n\r\n"...))))
	h := gomail.Header{Header: message.Header{Header: fields}}

	m := Mail{
		InReplyTo:  messageIDs(h.Get("In-Reply-To")),
		References: messageIDs(h.Get("References")),
		ReplyTo:    address(h, "Reply-To"),
	}
	if ids := messageIDs(h.Get("Message-Id")); len(ids) > 0 {
		m.MessageID = ids[0]
	}
	if m.From = address(h, "From"); m.From.Address == "" {
		name, _ := h.Text("From")
		m.From.Name = oneLine(name)
	}
	subject, _ := h.Subject()
	m.Subject = oneLine(subject)
	m.Date, _ = h.Date()
	m.Automatic = automatic(h) || strings.EqualFold(m.From.Address, strings.TrimSpace(user))
	return m, hash(h, m.MessageID, raw)
}

// hash tells one email from another. Some machines give every email the same
// Message-ID, so the date and the sender count too; without a Message-ID, all
// the headers do, Received among them.
func hash(h gomail.Header, messageID string, raw []byte) string {
	if messageID != "" {
		raw = []byte(messageID + "\n" + h.Get("Date") + "\n" + h.Get("From"))
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func automatic(h gomail.Header) bool {
	submitted, _, _ := strings.Cut(h.Get("Auto-Submitted"), ";")
	submitted, _, _ = strings.Cut(submitted, "(")
	submitted = strings.TrimSpace(submitted)
	return submitted != "" && !strings.EqualFold(submitted, "no") ||
		strings.EqualFold(strings.TrimSpace(h.Get("Precedence")), "bulk") ||
		h.Has("List-Id")
}

var bracketed = regexp.MustCompile(`<([^<>]+)>`)

// messageIDs is looser than RFC 5322, as the identifiers in real email are. A
// long one is folded over two lines.
func messageIDs(field string) []string {
	var ids []string
	for _, m := range bracketed.FindAllStringSubmatch(field, -1) {
		if id := strings.Join(strings.Fields(strings.ToValidUTF8(m[1], "\uFFFD")), ""); id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return strings.Fields(strings.ToValidUTF8(field, "\uFFFD"))
	}
	return ids
}

// maxAddress is the longest address SMTP can carry.
const maxAddress = 254

// address is the first address of a field, or none when it cannot be read.
func address(h gomail.Header, field string) mail.Address {
	list, err := h.AddressList(field)
	if err != nil || len(list) == 0 {
		return mail.Address{}
	}
	a := *list[0]
	if len(a.Address) > maxAddress || a.Address != oneLine(a.Address) {
		return mail.Address{}
	}
	return mail.Address{Name: oneLine(a.Name), Address: a.Address}
}

// oneLine leaves out what an encoded word can hide, such as a line end that
// would add a header to the answer.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
}
