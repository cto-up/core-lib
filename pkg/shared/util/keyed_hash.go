package util

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
)

// KeyedHash is HMAC-SHA256 of value under a key derived from secret for one
// purpose (info) and one owner (salt, "" for none), so that hashes made for
// different purposes never match each other.
func KeyedHash(secret []byte, salt, info, value string) ([]byte, error) {
	key, err := hkdf.Key(sha256.New, secret, []byte(salt), info, 32)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(value))
	return mac.Sum(nil), nil
}
