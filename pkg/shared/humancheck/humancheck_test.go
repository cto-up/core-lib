package humancheck

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

var secret = []byte("01234567890123456789012345678901")

func solve(t *testing.T, c Challenge) proof {
	t.Helper()
	for n := range c.MaxNumber {
		if digest(c.Salt, n) == c.Challenge {
			return proof{Salt: c.Salt, Challenge: c.Challenge, Signature: c.Signature, Number: n}
		}
	}
	t.Fatal("the challenge has no solution")
	return proof{}
}

func encode(p proof) string {
	raw, _ := json.Marshal(p)
	return base64.StdEncoding.EncodeToString(raw)
}

func TestVerify(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	c, err := New(secret, now)
	require.NoError(t, err)
	solved := solve(t, c)

	id, expires, err := Verify(secret, encode(solved), now.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, c.Challenge, id)
	require.Equal(t, now.Add(TTL).Unix(), expires.Unix())

	wrong, longer := solved, solved
	wrong.Number++
	longer.Salt = "9999999999" + solved.Salt[10:]
	longer.Challenge = digest(longer.Salt, longer.Number)
	for name, tc := range map[string]struct {
		proof string
		key   []byte
		at    time.Time
	}{
		"missing":         {"", secret, now},
		"not a proof":     {"aGVsbG8=", secret, now},
		"wrong number":    {encode(wrong), secret, now},
		"a longer expiry": {encode(longer), secret, now},
		"another key":     {encode(solved), []byte("another key of thirty-two bytes!"), now},
		"expired":         {encode(solved), secret, now.Add(TTL)},
	} {
		_, _, err := Verify(tc.key, tc.proof, tc.at)
		require.ErrorIs(t, err, ErrInvalid, name)
	}
}
