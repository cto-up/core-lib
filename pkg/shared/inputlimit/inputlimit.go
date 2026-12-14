// Package inputlimit holds the refusals every app and library answers when an
// input is over its limit (office#763, office#807). Each one gives the field,
// the size sent, the limit and the next step. Sizes are in characters.
package inputlimit

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	CodeTextTooLong     = "text_too_long"
	CodeTooManyItems    = "too_many_items"
	CodeInvalidText     = "invalid_text"
	CodeInvalidFormat   = "invalid_format"
	CodeRequestTooLarge = "request_too_large"
	CodeTooLarge        = "too_large"
)

// TextTooLongError is a text over its limit.
type TextTooLongError struct {
	Field       string
	Size, Limit int
	// Advice is the next step; empty says to shorten the text.
	Advice string
}

func (e TextTooLongError) Error() string {
	return fmt.Sprintf("%s is %s characters; the limit is %s. Nothing was saved. %s",
		e.Field, Thousands(e.Size), Thousands(e.Limit), orDefault(e.Advice, "Shorten it and send it again."))
}

// TooManyItemsError is a list over its limit.
type TooManyItemsError struct {
	Field       string
	Size, Limit int
	// Advice is the next step; empty says to send fewer.
	Advice string
}

func (e TooManyItemsError) Error() string {
	return fmt.Sprintf("%s has %s items; the limit is %s. Nothing was saved. %s",
		e.Field, Thousands(e.Size), Thousands(e.Limit), orDefault(e.Advice, "Send fewer."))
}

// TooLargeError is a number over its limit.
type TooLargeError struct {
	Field       string
	Size, Limit int
	// Unit follows the number, as in "days away".
	Unit string
	// Advice is the next step.
	Advice string
}

func (e TooLargeError) Error() string {
	return fmt.Sprintf("%s is %s %s; the limit is %s. Nothing was saved. %s",
		e.Field, Thousands(e.Size), e.Unit, Thousands(e.Limit), e.Advice)
}

// InvalidFormatError is a text that breaks its field's rule.
type InvalidFormatError struct {
	Field string
	// Rule completes the sentence, as in "must be a valid address".
	Rule string
}

func (e InvalidFormatError) Error() string {
	return fmt.Sprintf("%s %s. Nothing was saved.", e.Field, e.Rule)
}

// ErrInvalidText is a text Postgres cannot store: it holds a NUL.
var ErrInvalidText = errors.New("This text holds a hidden character that cannot be saved. Remove it, or paste it again as plain text.") //nolint:staticcheck // shown to people as is

// IsInvalidText says whether err is ErrInvalidText, or a write that failed on
// such a text, in a text column (22021) or a JSON one (22P05).
func IsInvalidText(err error) bool {
	if errors.Is(err, ErrInvalidText) {
		return true
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "22021" || pgErr.Code == "22P05")
}

// Text refuses a text of more than limit characters.
func Text(field, text string, limit int) error {
	if n := utf8.RuneCountInString(text); n > limit {
		return TextTooLongError{Field: field, Size: n, Limit: limit}
	}
	return nil
}

// TextEdit is Text for a text that replaces current: one already over the
// limit is never blocked from staying as it is or getting shorter.
func TextEdit(field, text, current string, limit int) error {
	if utf8.RuneCountInString(text) <= utf8.RuneCountInString(current) {
		return nil
	}
	return Text(field, text, limit)
}

// Items refuses a list of more than limit entries.
func Items(field string, n, limit int) error {
	if n > limit {
		return TooManyItemsError{Field: field, Size: n, Limit: limit}
	}
	return nil
}

// NoHidden refuses a text that holds a NUL.
func NoHidden(texts ...string) error {
	for _, t := range texts {
		if strings.ContainsRune(t, 0) {
			return ErrInvalidText
		}
	}
	return nil
}

// Code is the refusal's stable code, or "" for any other error. An MCP tool
// answers "<code>: <message>".
func Code(err error) string {
	var long TextTooLongError
	var many TooManyItemsError
	var large TooLargeError
	var format InvalidFormatError
	switch {
	case errors.As(err, &long):
		return CodeTextTooLong
	case errors.As(err, &many):
		return CodeTooManyItems
	case errors.As(err, &large):
		return CodeTooLarge
	case errors.As(err, &format):
		return CodeInvalidFormat
	case IsInvalidText(err):
		return CodeInvalidText
	}
	return ""
}

// Thousands writes 12400 as "12,400".
func Thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
