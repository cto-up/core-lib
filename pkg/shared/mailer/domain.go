package mailer

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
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

// DomainRecords says whether a domain tells receivers who may send for it.
// Without them, much of its email goes to spam.
type DomainRecords struct {
	Domain     string
	SPF, DMARC bool
}

type txtResolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

// LookupDomainRecords is an error when DNS did not say.
func LookupDomainRecords(ctx context.Context, domain string) (DomainRecords, error) {
	return lookupDomainRecords(ctx, net.DefaultResolver, domain)
}

func lookupDomainRecords(ctx context.Context, r txtResolver, domain string) (DomainRecords, error) {
	ctx, cancel := context.WithTimeout(ctx, dnsTimeout)
	defer cancel()
	out := DomainRecords{Domain: domain}
	ascii, err := idna.Lookup.ToASCII(domain)
	if err != nil {
		return out, err
	}
	has := func(name, prefix string) (bool, error) {
		records, err := r.LookupTXT(ctx, name+".")
		if err != nil && !isNotFound(err) {
			return false, err
		}
		return slices.ContainsFunc(records, func(s string) bool {
			return strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), prefix)
		}), nil
	}
	if out.SPF, err = has(ascii, "v=spf1"); err != nil {
		return out, err
	}
	if out.DMARC, err = has("_dmarc."+ascii, "v=dmarc1"); err != nil || out.DMARC {
		return out, err
	}
	// RFC 7489 §6.6.3: a subdomain falls under its organizational domain.
	if parent, perr := publicsuffix.EffectiveTLDPlusOne(ascii); perr == nil && parent != ascii {
		out.DMARC, err = has("_dmarc."+parent, "v=dmarc1")
	}
	return out, err
}

func isNotFound(err error) bool {
	var dns *net.DNSError
	return errors.As(err, &dns) && dns.IsNotFound
}
