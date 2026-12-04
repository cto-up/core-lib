package egress

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheck(t *testing.T) {
	for _, refused := range []string{
		"127.0.0.1:25", "10.0.0.5:587", "192.168.1.2:993", "172.16.0.1:25", "169.254.169.254:80",
		"100.64.0.1:25", "0.0.0.0:25", "224.0.0.1:25", "[::1]:25", "[fe80::1%en0]:25", "[fd00::1]:25",
		"[::ffff:10.0.0.5]:25", "smtp.acme.com:25",
	} {
		require.ErrorIs(t, check(refused), ErrRefused, refused)
	}
	for _, ok := range []string{"8.8.8.8:587", "100.128.0.1:25", "[2001:4860:4860::8888]:993"} {
		require.NoError(t, check(ok), ok)
	}
}

// The name is public to whoever reads it and private once resolved, which is
// what a check on the name would let through.
func TestDialerChecksWhatTheNameResolvesTo(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	_, port, _ := strings.Cut(ln.Addr().String(), ":")

	_, err = Dialer(false).DialContext(context.Background(), "tcp", "localhost:"+port)
	require.ErrorIs(t, err, ErrRefused)

	conn, err := Dialer(true).DialContext(context.Background(), "tcp", "localhost:"+port)
	require.NoError(t, err)
	_ = conn.Close()
}
