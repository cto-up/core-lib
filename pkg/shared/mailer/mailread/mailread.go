// Package mailread reads a received MIME message. It imports no database and no
// configuration, so a program that is not one of our products can use it;
// package mailer offers the same functions to those that are.
package mailread

import (
	"bufio"
	"errors"
	"io"
	"math"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/emersion/go-message"
	// Registers the non-UTF-8 charsets: French mail still arrives as
	// ISO-8859-1 often enough to matter, and undecoded it reads as mojibake.
	_ "github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/textproto"
)

const (
	// MaxParts is how many parts Message returns; it stops reading there.
	MaxParts = 1000
	// maxDepth is how many multiparts may nest. Each level is a reader that
	// reads through all the others, and a stranger chooses how many there are.
	maxDepth       = 100
	maxHeaderBytes = 1 << 20
)

var (
	errHeaderTooBig = errors.New("mailread: the header is over 1 MB")
	errTooDeep      = errors.New("mailread: too many nested parts")
	errTooManyParts = errors.New("mailread: too many parts")
)

// Part is any part of a message that is not its text nor its HTML.
type Part struct {
	// Name is safe to show and to save under: no folder, no control character,
	// never empty, at most 200 bytes. Two parts can have the same one.
	Name string
	// ContentType is the media type alone, in lower case, as the sender states it.
	ContentType string
	// Size is the decoded size, also when Data is left out.
	Size int64
	// Inline is a part that is seen in the body and is no attachment: an image
	// the HTML shows, or a further piece of text without a name.
	Inline bool
	// Data is nil when Size is over the limit, or when the part is in an
	// encoding nobody knows. Otherwise it is the file as it was sent.
	Data []byte
}

// Message reads the text and the HTML like Body, and every other part. A part
// over maxPart bytes is named, with its size and no data. Text in an unknown
// charset is kept, each byte that is not UTF-8 replaced. The caller bounds r.
func Message(r io.Reader, maxPart int64) (text, html string, parts []Part) {
	h, body, err := readHeader(r)
	if err != nil {
		return "", "", nil
	}
	var contentIDs []string
	shown := map[string]bool{}
	_ = walk(h, body, 0, func(h message.Header, raw io.Reader) error {
		kind := mediaType(h)
		if into := bodySlot(h, kind, &text, &html); into != nil {
			// Whatever the error, the entity reads: undecoded at worst.
			e, _ := message.New(h, raw)
			b, _ := io.ReadAll(e.Body)
			*into = strings.ToValidUTF8(string(b), "\uFFFD")
			return nil
		}
		if len(parts) == MaxParts {
			return errTooManyParts
		}
		name := fileName(h)
		p := Part{Name: name, ContentType: kind, Inline: name == "" && (kind == "text/plain" || kind == "text/html")}
		if name == "" {
			p.Name = unnamed(len(parts)+1, kind)
		}
		p.Data, p.Size = decode(h, raw, maxPart)
		if p.Inline && kind == "text/html" {
			addShown(shown, string(p.Data))
		}
		parts = append(parts, p)
		contentIDs = append(contentIDs, strings.Trim(strings.TrimSpace(h.Get("Content-Id")), "<>"))
		return nil
	})
	addShown(shown, html)
	for i := range parts {
		if strings.HasPrefix(parts[i].ContentType, "image/") && shown[contentIDs[i]] {
			parts[i].Inline = true
		}
	}
	return orStripped(text, html), html, parts
}

// Body pulls the human-readable parts out of a MIME message: the first
// text/plain and the first text/html, wherever they nest. A body that cannot be
// parsed yields empty strings rather than an error: the headers are still
// useful, and one malformed message must not stop a mailbox being read.
func Body(r io.Reader) (text, html string) {
	text, html, _ = readBody(r, func(part io.Reader) (string, bool, error) {
		body, err := io.ReadAll(part)
		return string(body), false, err
	})
	return text, html
}

// BodyLimit is Body for a message of any size, or the first bytes of one: text
// and html are at most limit bytes each, and cut says that some of them is
// missing.
func BodyLimit(r io.Reader, limit int) (text, html string, cut bool) {
	return readBody(r, func(part io.Reader) (string, bool, error) {
		// An error here is a part that stops before its end: what came is kept.
		body, err := io.ReadAll(io.LimitReader(part, int64(limit)+1))
		if len(body) <= limit {
			return string(body), err != nil, nil
		}
		end := limit
		for end > 0 && !utf8.RuneStart(body[end]) {
			end--
		}
		return string(body[:end]), true, nil
	})
}

// readBody stops at the first part it cannot decode, where Message goes on: its
// callers were built on what it returns.
func readBody(r io.Reader, read func(part io.Reader) (body string, cut bool, err error)) (text, html string, cut bool) {
	h, raw, err := readHeader(r)
	if err != nil {
		return "", "", false
	}
	err = walk(h, raw, 0, func(h message.Header, raw io.Reader) error {
		e, err := message.New(h, raw)
		if err != nil {
			return err
		}
		kind, _, _ := h.ContentType()
		into := bodySlot(h, kind, &text, &html)
		if into == nil {
			return nil
		}
		body, partCut, err := read(e.Body)
		if err != nil {
			return nil
		}
		*into, cut = body, cut || partCut
		return nil
	})
	// Without a body, a message that stops early is one whose text did not arrive.
	if err != nil && isMultipart(h) && text == "" && html == "" {
		cut = true
	}
	return orStripped(text, html), html, cut
}

// orStripped: a message sent only as HTML still has to answer with some text,
// or the common case of "put the mail in a prompt" gets an empty string.
func orStripped(text, html string) string {
	if text == "" && html != "" {
		return StripTags(html)
	}
	return text
}

// bodySlot is where a part goes when it is the first text or the first HTML,
// and nil for any other.
func bodySlot(h message.Header, kind string, text, html *string) *string {
	if disposition, _, _ := h.ContentDisposition(); disposition == "attachment" {
		return nil
	}
	switch {
	case strings.EqualFold(kind, "text/html") && *html == "":
		return html
	case strings.EqualFold(kind, "text/plain") && *text == "":
		return text
	}
	return nil
}

func readHeader(r io.Reader) (message.Header, io.Reader, error) {
	limited := &headerReader{r: r, left: maxHeaderBytes}
	br := bufio.NewReader(limited)
	h, err := textproto.ReadHeader(br)
	limited.left = math.MaxInt64
	return message.Header{Header: h}, br, err
}

type headerReader struct {
	r    io.Reader
	left int64
}

func (l *headerReader) Read(p []byte) (int, error) {
	if l.left <= 0 {
		return 0, errHeaderTooBig
	}
	n, err := l.r.Read(p[:min(int64(len(p)), l.left)])
	l.left -= int64(n)
	return n, err
}

func isMultipart(h message.Header) bool {
	kind, _, _ := h.ContentType()
	return strings.HasPrefix(kind, "multipart/")
}

// walk visits each part that holds no other part, in order, still encoded.
func walk(h message.Header, body io.Reader, depth int, visit func(message.Header, io.Reader) error) error {
	if !isMultipart(h) {
		return visit(h, body)
	}
	if depth == maxDepth {
		return errTooDeep
	}
	_, params, _ := h.ContentType()
	mr := textproto.NewMultipartReader(body, params["boundary"])
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := walk(message.Header{Header: part.Header}, part, depth+1, visit); err != nil {
			return err
		}
	}
}

// decode undoes the transfer encoding and nothing else: converting the charset
// of an attached file would change the file.
func decode(h message.Header, raw io.Reader, limit int64) ([]byte, int64) {
	file := h.Copy()
	file.Set("Content-Type", "application/octet-stream")
	e, unknown := message.New(file, raw)
	if unknown != nil {
		size, _ := io.Copy(io.Discard, e.Body)
		return nil, size
	}
	// An error is a part that stops before its end: what came is kept.
	data, err := io.ReadAll(io.LimitReader(e.Body, limit+1))
	size := int64(len(data))
	if size <= limit {
		return data, size
	}
	if err == nil {
		rest, _ := io.Copy(io.Discard, e.Body)
		size += rest
	}
	return nil, size
}

// mediaType also reads a header with a mistake after the type, such as a
// parameter given twice.
func mediaType(h message.Header) string {
	kind, _, _ := h.ContentType()
	kind, _, _ = strings.Cut(kind, ";")
	return strings.ToLower(strings.TrimSpace(kind))
}

var contentIDLink = regexp.MustCompile(`(?i)\bcid:([^"'\s<>)]+)`)

func addShown(shown map[string]bool, html string) {
	for _, m := range contentIDLink.FindAllStringSubmatch(html, -1) {
		id := m[1]
		if unescaped, err := url.PathUnescape(id); err == nil {
			id = unescaped
		}
		shown[id] = true
	}
}
