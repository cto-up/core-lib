package mailer

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
)

type fakeDNS struct {
	mx      []*net.MX
	mxErr   error
	hosts   []string
	hostErr error
}

func (f fakeDNS) LookupMX(context.Context, string) ([]*net.MX, error)  { return f.mx, f.mxErr }
func (f fakeDNS) LookupHost(context.Context, string) ([]string, error) { return f.hosts, f.hostErr }

func TestDomainReceivesMail(t *testing.T) {
	none := &net.DNSError{Err: "no such host", IsNotFound: true}
	down := &net.DNSError{Err: "i/o timeout", IsTimeout: true}
	for name, tc := range map[string]struct {
		dns     fakeDNS
		want    bool
		unknown bool
	}{
		"a mail server":                 {dns: fakeDNS{mx: []*net.MX{{Host: "mx.acme.com."}}}, want: true},
		"an address and no MX":          {dns: fakeDNS{mxErr: none, hosts: []string{"192.0.2.1"}}, want: true},
		"a domain that does not exist":  {dns: fakeDNS{mxErr: none, hostErr: none}},
		"a domain that refuses mail":    {dns: fakeDNS{mx: []*net.MX{{Host: "."}}, hosts: []string{"192.0.2.1"}}},
		"DNS down":                      {dns: fakeDNS{mxErr: down}, unknown: true},
		"DNS down on the second lookup": {dns: fakeDNS{mxErr: none, hostErr: down}, unknown: true},
	} {
		got, err := domainReceivesMail(context.Background(), tc.dns, "acme.com")
		require.Equal(t, tc.want, got, name)
		require.Equal(t, tc.unknown, err != nil, name)
	}
}

func TestDomainReceivesMailAsksForTheASCIIForm(t *testing.T) {
	r := &recordingDNS{}
	ok, err := domainReceivesMail(context.Background(), r, "société.example")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "xn--socit-esab.example.", r.asked)
}

type recordingDNS struct {
	fakeDNS
	asked string
}

func (r *recordingDNS) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	r.asked = name
	return []*net.MX{{Host: "mx.example."}}, nil
}

type fakeTXT map[string][]string

func (f fakeTXT) LookupTXT(_ context.Context, name string) ([]string, error) {
	if name == "_dmarc.down.example." {
		return nil, &net.DNSError{Err: "i/o timeout", IsTimeout: true}
	}
	if records, ok := f[name]; ok {
		return records, nil
	}
	return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
}

func TestLookupDomainRecords(t *testing.T) {
	dns := fakeTXT{
		"acme.com.":         {"google-site-verification=x", "v=spf1 include:_spf.acme.com -all"},
		"_dmarc.acme.com.":  {"v=DMARC1; p=none"},
		"mail.acme.com.":    {"v=spf1 -all"},
		"bare.example.":     {"hello"},
		"down.example.":     {"v=spf1 -all"},
		"_dmarc.evil.test.": {"v=DMARC1"},
	}
	for domain, want := range map[string]DomainRecords{
		"acme.com":        {Domain: "acme.com", SPF: true, DMARC: true},
		"mail.acme.com":   {Domain: "mail.acme.com", SPF: true, DMARC: true},
		"bare.example":    {Domain: "bare.example"},
		"missing.example": {Domain: "missing.example"},
	} {
		got, err := lookupDomainRecords(context.Background(), dns, domain)
		require.NoError(t, err, domain)
		require.Equal(t, want, got)
	}
	_, err := lookupDomainRecords(context.Background(), dns, "down.example")
	require.Error(t, err)
}
