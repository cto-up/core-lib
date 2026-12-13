package inputlimit

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
)

func TestText(t *testing.T) {
	assert.NoError(t, Text("name", strings.Repeat("é", 100), 100))
	err := Text("name", strings.Repeat("é", 12_400), 10_000)
	assert.EqualError(t, err, "name is 12,400 characters; the limit is 10,000. Nothing was saved. Shorten it and send it again.")
	assert.Equal(t, CodeTextTooLong, Code(fmt.Errorf("service.Create: %w", err)))
}

func TestTextEdit_LetsATextAlreadyTooLongGetShorter(t *testing.T) {
	assert.NoError(t, TextEdit("name", "aaaa", "aaaaa", 3))
	assert.NoError(t, TextEdit("name", "aaaaa", "aaaaa", 3))
	assert.Error(t, TextEdit("name", "aaaaaa", "aaaaa", 3))
}

func TestItems(t *testing.T) {
	assert.NoError(t, Items("skills", 50, 50))
	err := Items("skills", 51, 50)
	assert.EqualError(t, err, "skills has 51 items; the limit is 50. Nothing was saved. Send fewer.")
	assert.Equal(t, CodeTooManyItems, Code(err))
}

func TestInvalidText(t *testing.T) {
	assert.NoError(t, NoHidden("a", "b"))
	assert.Equal(t, CodeInvalidText, Code(NoHidden("a", "b\x00")))
	assert.Equal(t, CodeInvalidText, Code(&pgconn.PgError{Code: "22P05"}))
	assert.Empty(t, Code(errors.New("other")))
}

func TestInvalidFormat(t *testing.T) {
	err := InvalidFormatError{Field: "email", Rule: "must be a valid address"}
	assert.EqualError(t, err, "email must be a valid address. Nothing was saved.")
	assert.Equal(t, CodeInvalidFormat, Code(fmt.Errorf("service.Create: %w", err)))
}
