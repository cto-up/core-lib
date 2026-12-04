// Package humancheck is a proof of work a browser solves before a public form
// may make the platform write to an address: the client finds the number whose
// hash, with the salt, is the challenge. Nothing is stored to issue one; a
// caller records the ID of each proof it accepts so that it works once.
package humancheck

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/cto-up/core-lib/pkg/shared/util"
)

const (
	// MaxNumber bounds the search: half of it on average, under two seconds on
	// a slow phone.
	MaxNumber = 50_000
	// TTL leaves time to fill a form.
	TTL = 10 * time.Minute
)

// ErrInvalid is a proof that is missing, wrong, forged or expired.
var ErrInvalid = errors.New("the check against bots was not solved")

// Challenge is what the browser has to solve.
type Challenge struct {
	Salt      string
	Challenge string
	Signature string
	MaxNumber int
}

type proof struct {
	Salt      string `json:"salt"`
	Challenge string `json:"challenge"`
	Signature string `json:"signature"`
	Number    int    `json:"number"`
}

// New issues a challenge that expires after TTL.
func New(secret []byte, now time.Time) (Challenge, error) {
	random := make([]byte, 12)
	_, _ = rand.Read(random)
	n, err := rand.Int(rand.Reader, big.NewInt(MaxNumber))
	if err != nil {
		return Challenge{}, err
	}
	salt := strconv.FormatInt(now.Add(TTL).Unix(), 10) + "." + hex.EncodeToString(random)
	challenge := digest(salt, int(n.Int64()))
	signature, err := sign(secret, salt, challenge)
	if err != nil {
		return Challenge{}, err
	}
	return Challenge{Salt: salt, Challenge: challenge, Signature: signature, MaxNumber: MaxNumber}, nil
}

// Verify checks a proof (base64 of its JSON) and returns the ID to record as
// used, with the time after which it is refused anyway.
func Verify(secret []byte, encoded string, now time.Time) (id string, expires time.Time, err error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", time.Time{}, ErrInvalid
	}
	var p proof
	if json.Unmarshal(raw, &p) != nil {
		return "", time.Time{}, ErrInvalid
	}
	want, err := sign(secret, p.Salt, p.Challenge)
	if err != nil {
		return "", time.Time{}, err
	}
	if !hmac.Equal([]byte(want), []byte(p.Signature)) || digest(p.Salt, p.Number) != p.Challenge {
		return "", time.Time{}, ErrInvalid
	}
	until, _, _ := strings.Cut(p.Salt, ".")
	unix, err := strconv.ParseInt(until, 10, 64)
	if err != nil {
		return "", time.Time{}, ErrInvalid
	}
	expires = time.Unix(unix, 0)
	if !now.Before(expires) {
		return "", time.Time{}, ErrInvalid
	}
	return p.Challenge, expires, nil
}

func digest(salt string, number int) string {
	sum := sha256.Sum256([]byte(salt + ":" + strconv.Itoa(number)))
	return hex.EncodeToString(sum[:])
}

func sign(secret []byte, salt, challenge string) (string, error) {
	mac, err := util.KeyedHash(secret, "", "human-check", salt+":"+challenge)
	if err != nil {
		return "", fmt.Errorf("humancheck: %w", err)
	}
	return hex.EncodeToString(mac), nil
}
