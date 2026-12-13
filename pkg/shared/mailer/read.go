package mailer

import (
	"io"
	"strings"
	"unicode/utf8"

	// Registers the non-UTF-8 charsets: French mail still arrives as
	// ISO-8859-1 often enough to matter, and undecoded it reads as mojibake.
	_ "github.com/emersion/go-message/charset"
	gomessage "github.com/emersion/go-message/mail"
)

// ReadBody pulls the human-readable parts out of a MIME message: the first
// text/plain and the first text/html, wherever they nest. A body that cannot be
// parsed yields empty strings rather than an error: the headers are still
// useful, and one malformed message must not stop a mailbox being read.
func ReadBody(r io.Reader) (text, html string) {
	text, html, _ = readBody(r, func(part io.Reader) (string, bool, error) {
		body, err := io.ReadAll(part)
		return string(body), false, err
	})
	return text, html
}

// ReadBodyLimit is ReadBody for a message of any size, or the first bytes of
// one: text and html are at most limit bytes each, and cut says that some of
// them is missing.
func ReadBodyLimit(r io.Reader, limit int) (text, html string, cut bool) {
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

func readBody(r io.Reader, read func(part io.Reader) (body string, cut bool, err error)) (text, html string, cut bool) {
	mr, err := gomessage.CreateReader(r)
	if err != nil {
		return "", "", false
	}
	for {
		part, err := mr.NextPart()
		if err != nil {
			// Without a body, a message that stops early is one whose text did
			// not arrive.
			cut = cut || (err != io.EOF && text == "" && html == "")
			break
		}
		inline, ok := part.Header.(*gomessage.InlineHeader)
		if !ok {
			continue // an attachment, not something to read
		}
		contentType, _, _ := inline.ContentType()
		var into *string
		switch {
		case strings.EqualFold(contentType, "text/html") && html == "":
			into = &html
		case strings.EqualFold(contentType, "text/plain") && text == "":
			into = &text
		default:
			continue
		}
		body, partCut, err := read(part.Body)
		if err != nil {
			continue
		}
		*into, cut = body, cut || partCut
	}
	// A message sent only as HTML still has to answer with some text, or the
	// common case of "put the mail in a prompt" gets an empty string.
	if text == "" && html != "" {
		text = StripTags(html)
	}
	return text, html, cut
}
