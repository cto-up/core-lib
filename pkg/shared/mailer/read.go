package mailer

import (
	"io"

	"github.com/cto-up/core-lib/pkg/shared/mailer/mailread"
)

// Part is a file of a received message, or a piece of its body.
type Part = mailread.Part

// ReadMessage is mailread.Message: the text, the HTML and the other parts of a
// MIME message.
func ReadMessage(r io.Reader, maxPart int64) (text, html string, parts []Part) {
	return mailread.Message(r, maxPart)
}

// ReadBody is mailread.Body: the text and the HTML of a MIME message.
func ReadBody(r io.Reader) (text, html string) { return mailread.Body(r) }

// ReadBodyLimit is mailread.BodyLimit: ReadBody for a message of any size.
func ReadBodyLimit(r io.Reader, limit int) (text, html string, cut bool) {
	return mailread.BodyLimit(r, limit)
}

// StripTags is mailread.StripTags: the plain-text alternative of some HTML.
func StripTags(s string) string { return mailread.StripTags(s) }
