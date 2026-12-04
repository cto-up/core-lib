package mailer

import (
	"context"
	"errors"
	"net"
	"time"

	"golang.org/x/net/idna"
)

// dnsTimeout bounds a lookup somebody is waiting for.
const dnsTimeout = 2 * time.Second

// mailResolver is the part of net.Resolver DomainReceivesMail uses.
type mailResolver interface {
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// DomainReceivesMail reports whether domain has a mail server: an MX record,
// or the address that stands in for one (RFC 5321 §5.1). An error means DNS did
// not say; it is not a no.
func DomainReceivesMail(ctx context.Context, domain string) (bool, error) {
	return domainReceivesMail(ctx, net.DefaultResolver, domain)
}

func domainReceivesMail(ctx context.Context, r mailResolver, domain string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, dnsTimeout)
	defer cancel()
	domain, err := idna.Lookup.ToASCII(domain)
	if err != nil {
		return false, err
	}
	// Rooted, so that a search domain of the host never answers for it.
	name := domain + "."
	mx, err := r.LookupMX(ctx, name)
	if len(mx) > 0 {
		// RFC 7505: a single "." says the domain receives no mail.
		return len(mx) > 1 || mx[0].Host != ".", nil
	}
	if err != nil && !isNotFound(err) {
		return false, err
	}
	hosts, err := r.LookupHost(ctx, name)
	if isNotFound(err) {
		return false, nil
	}
	return len(hosts) > 0, err
}

func isNotFound(err error) bool {
	var dns *net.DNSError
	return errors.As(err, &dns) && dns.IsNotFound
}
