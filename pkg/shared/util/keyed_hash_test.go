package util

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestKeyedHashSeparatesOwnersAndPurposes(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	hash := func(salt, info, value string) string {
		h, err := KeyedHash(secret, salt, info, value)
		require.NoError(t, err)
		require.Len(t, h, 32)
		return string(h)
	}
	base := hash("acme", "email", "ana@acme.com")
	require.Equal(t, base, hash("acme", "email", "ana@acme.com"))
	require.NotEqual(t, base, hash("globex", "email", "ana@acme.com"))
	require.NotEqual(t, base, hash("acme", "network", "ana@acme.com"))
	require.NotEqual(t, base, hash("acme", "email", "bob@acme.com"))
}
