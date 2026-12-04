// Package egress keeps a connection whose host somebody typed on the public
// internet: 169.254.169.254 reaches the cloud's metadata service and localhost
// the database, from inside the network.
//
// The check runs in Dialer.Control, after the resolver and once per address
// tried. A check on the host name is defeated by a DNS record pointing to a
// private address, and resolving it beforehand by one that changes in between.
package egress

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"
	"time"

	"github.com/cto-up/core-lib/pkg/shared/config"
)

// ErrRefused is wrapped by every refusal, to tell it from a network failure.
var ErrRefused = errors.New("this server is not on the public internet")

// cgnat is the carrier-grade NAT range, which clouds use for internal services.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// Dialer connects to public addresses only, unless allowPrivate.
func Dialer(allowPrivate bool) *net.Dialer {
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	if !allowPrivate {
		d.Control = func(_, address string, _ syscall.RawConn) error { return check(address) }
	}
	return d
}

// MailDialer is the dialer for a mail server a tenant chose, SMTP or IMAP.
func MailDialer() *net.Dialer {
	return Dialer(config.Current().Network.AllowPrivateMailHosts)
}

func check(address string) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %q is not an address", ErrRefused, address)
	}
	ip := ap.Addr().Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || cgnat.Contains(ip) {
		return fmt.Errorf("%w: its name leads to %s", ErrRefused, ip)
	}
	return nil
}
