package util

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/gin-gonic/gin"
)

// serving makes domain the deployment's apex for the test.
func serving(t *testing.T, domain string) {
	t.Helper()
	prev := config.Current()
	next := prev
	next.Site.Domain = domain
	config.Set(next)
	t.Cleanup(func() { config.Set(prev) })
}

// fromProxy is a request a reverse proxy on the Docker bridge relayed.
const fromProxy = "172.17.0.1:41234"

func hostRequest(host string, headers map[string]string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Host = host
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return r
}

func TestParseSite(t *testing.T) {
	tests := []struct {
		name    string
		host    string
		headers map[string]string
		remote  string
		want    RequestHost
		baseURL string
	}{
		{
			name: "subdomain is the label next to a two-part public suffix, with port",
			host: "acme.office.example.co.uk:7001",
			want: RequestHost{Scheme: "http", Subdomain: "office", Domain: "example.co.uk", TLD: "co.uk",
				Hostname: "acme.office.example.co.uk", Port: "7001"},
			baseURL: "http://example.co.uk:7001",
		},
		{
			name:    "registrable domain alone has no subdomain",
			host:    "example.com",
			want:    RequestHost{Scheme: "http", Domain: "example.com", TLD: "com", Hostname: "example.com"},
			baseURL: "http://example.com",
		},
		{
			name:    "IPv6 loopback with port",
			host:    "[::1]:7001",
			want:    RequestHost{Scheme: "http", Domain: "::1", Hostname: "::1", Port: "7001"},
			baseURL: "http://[::1]:7001",
		},
		{
			name:    "IPv4 loopback",
			host:    "127.0.0.1",
			want:    RequestHost{Scheme: "http", Domain: "127.0.0.1", Hostname: "127.0.0.1"},
			baseURL: "http://127.0.0.1",
		},
		{
			name:    "bare localhost with the Vite port",
			host:    "localhost:5173",
			want:    RequestHost{Scheme: "http", Domain: "localhost", Hostname: "localhost", Port: "5173"},
			baseURL: "http://localhost:5173",
		},
		{
			name: "tenant on the local dev domain",
			host: "acme.ctoup.localhost",
			want: RequestHost{Scheme: "http", Subdomain: "acme", Domain: "ctoup.localhost", TLD: "localhost",
				Hostname: "acme.ctoup.localhost"},
			baseURL: "http://ctoup.localhost",
		},
		{
			name: "deep host keeps the label next to the domain",
			host: "bo.corpa.cto.com",
			want: RequestHost{Scheme: "http", Subdomain: "corpa", Domain: "cto.com", TLD: "com",
				Hostname: "bo.corpa.cto.com"},
			baseURL: "http://cto.com",
		},
		{
			name: "a private public suffix is never the domain",
			host: "acme.github.io",
			want: RequestHost{Scheme: "http", Domain: "acme.github.io", TLD: "github.io",
				Hostname: "acme.github.io"},
			baseURL: "http://acme.github.io",
		},
		{
			name: "case and trailing dot are normalised",
			host: "Acme.Example.COM.",
			want: RequestHost{Scheme: "http", Subdomain: "acme", Domain: "example.com", TLD: "com",
				Hostname: "acme.example.com"},
			baseURL: "http://example.com",
		},
		{
			name:    "first hop of X-Forwarded-Proto sets the scheme",
			host:    "acme.example.com",
			headers: map[string]string{"X-Forwarded-Proto": "https, http"},
			remote:  fromProxy,
			want: RequestHost{Scheme: "https", Subdomain: "acme", Domain: "example.com", TLD: "com",
				Hostname: "acme.example.com"},
			baseURL: "https://example.com",
		},
		{
			name:    "Origin wins over Host",
			host:    "api.example.com",
			headers: map[string]string{"Origin": "https://acme.example.com:8443", "X-Forwarded-Proto": "http"},
			want: RequestHost{Scheme: "https", Subdomain: "acme", Domain: "example.com", TLD: "com",
				Hostname: "acme.example.com", Port: "8443"},
			baseURL: "https://example.com:8443",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := hostRequest(tt.host, tt.headers)
			if tt.remote != "" {
				r.RemoteAddr = tt.remote
			}
			got, err := parseSite(r)
			if err != nil {
				t.Fatalf("parseSite: %v", err)
			}
			if got != tt.want {
				t.Errorf("parseSite = %+v, want %+v", got, tt.want)
			}
			if b := got.BaseURL(); b != tt.baseURL {
				t.Errorf("BaseURL = %q, want %q", b, tt.baseURL)
			}
			if strings.Contains(got.BaseURL(), "://.") {
				t.Errorf("BaseURL %q has an empty label", got.BaseURL())
			}
		})
	}
}

func TestParseHostRefusesWhatNamesNoSite(t *testing.T) {
	tests := []struct {
		name    string
		host    string
		headers map[string]string
	}{
		{"opaque Origin", "acme.example.com", map[string]string{"Origin": "null"}},
		{"Origin without scheme", "acme.example.com", map[string]string{"Origin": "acme.example.com"}},
		{"non-numeric port", "acme.example.com:abc", nil},
		{"unclosed IPv6 bracket", "[::1:7001", nil},
		{"no host at all", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := hostRequest(tt.host, tt.headers)
			r.URL.Host = ""
			if _, err := ParseHost(r); err == nil {
				t.Fatal("ParseHost accepted a request naming no usable site")
			}
		})
	}
	if _, err := ParseHost(nil); !errors.Is(err, errNoRequest) {
		t.Errorf("ParseHost(nil) = %v, want errNoRequest", err)
	}
}

func TestParseHostServesOnlyTheDeploymentsSites(t *testing.T) {
	serving(t, "example.com")
	for _, tt := range []struct {
		host   string
		origin string
		served bool
	}{
		{"example.com", "", true},
		{"acme.example.com", "", true},
		{"api.example.com", "https://acme.example.com", true},
		{"localhost:7001", "", true},
		{"acme.ctoup.localhost:5173", "", true},
		{"127.0.0.1:7001", "", true},
		{"[::1]:7001", "", true},
		// office#273: the forged Origin of a non-browser client.
		{"api.example.com", "http://acme.not-ours.example", false},
		{"acme.not-ours.example", "", false},
		{"notexample.com", "", false},
		{"example.com.evil.net", "", false},
		{"192.168.1.10", "", false},
	} {
		h := map[string]string{}
		if tt.origin != "" {
			h["Origin"] = tt.origin
		}
		_, err := ParseHost(hostRequest(tt.host, h))
		if tt.served && err != nil {
			t.Errorf("host %q origin %q: refused: %v", tt.host, tt.origin, err)
		}
		if !tt.served && !errors.Is(err, ErrForeignHost) {
			t.Errorf("host %q origin %q: err = %v, want ErrForeignHost", tt.host, tt.origin, err)
		}
	}
}

func TestParseHostWithNoDomainServesOnlyLoopback(t *testing.T) {
	serving(t, "")
	if _, err := ParseHost(hostRequest("localhost:7001", nil)); err != nil {
		t.Errorf("localhost refused: %v", err)
	}
	if _, err := ParseHost(hostRequest("acme.example.com", nil)); !errors.Is(err, ErrForeignHost) {
		t.Errorf("acme.example.com: err = %v, want ErrForeignHost", err)
	}
}

func TestXForwardedProtoIsReadOnlyFromATrustedProxy(t *testing.T) {
	serving(t, "example.com")
	for remote, want := range map[string]string{
		fromProxy:           "https",
		"10.0.0.7:5000":     "https",
		"203.0.113.9:40000": "http",
		"":                  "http",
	} {
		r := hostRequest("acme.example.com", map[string]string{"X-Forwarded-Proto": "https"})
		r.RemoteAddr = remote
		h, err := ParseHost(r)
		if err != nil || h.Scheme != want {
			t.Errorf("from %q: scheme %q (%v), want %q", remote, h.Scheme, err, want)
		}
	}
}

func TestGinWrappersAgreeWithParseHost(t *testing.T) {
	serving(t, "example.co.uk")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = hostRequest("acme.office.example.co.uk:7001", map[string]string{"X-Forwarded-Proto": "https"})
	c.Request.RemoteAddr = fromProxy

	if u, err := GetHost(c); err != nil || u.String() != "https://acme.office.example.co.uk:7001" {
		t.Errorf("GetHost = %v, %v", u, err)
	}
	if s, _ := GetSubdomain(c); s != "office" {
		t.Errorf("GetSubdomain = %q", s)
	}
	if d, _ := GetDomain(c); d != "example.co.uk" {
		t.Errorf("GetDomain = %q", d)
	}
	if d, _ := GetBaseDomainWithPort(c); d != "example.co.uk:7001" {
		t.Errorf("GetBaseDomainWithPort = %q", d)
	}
	if b, _ := ExtractBaseURL(c); b != "https://example.co.uk:7001" {
		t.Errorf("ExtractBaseURL = %q", b)
	}
	info, err := GetDomainInfo(c)
	if err != nil {
		t.Fatalf("GetDomainInfo: %v", err)
	}
	want := DomainInfo{Subdomain: "office", Domain: "example.co.uk", TLD: "co.uk",
		FullHost: "acme.office.example.co.uk", Port: "7001", BaseURL: "https://office.example.co.uk:7001"}
	if *info != want {
		t.Errorf("GetDomainInfo = %+v, want %+v", *info, want)
	}

	for host, base := range map[string]string{
		"acme.example.com:8080": "http://acme.example.com:8080",
		"bo.corpa.cto.com":      "http://corpa.cto.com",
		"example.com":           "http://example.com",
		"localhost:5173":        "http://localhost:5173",
	} {
		c.Request = hostRequest(host, nil)
		hostname, _, _ := strings.Cut(host, ":")
		serving(t, hostname)
		if info, _ := GetDomainInfo(c); info.BaseURL != base {
			t.Errorf("DomainInfo.BaseURL for %s = %q, want %q", host, info.BaseURL, base)
		}
	}

	c.Request = hostRequest("[::1]:7001", nil)
	if d, _ := GetBaseDomainWithPort(c); d != "[::1]:7001" {
		t.Errorf("GetBaseDomainWithPort on IPv6 = %q", d)
	}
	if info, _ := GetDomainInfo(c); info.BaseURL != "http://[::1]:7001" {
		t.Errorf("DomainInfo.BaseURL on IPv6 = %q", info.BaseURL)
	}
}

func TestIsAdminSubdomain(t *testing.T) {
	for sub, want := range map[string]bool{"": true, "www": true, "admin": true, "acme": false, "auth": false} {
		if got := IsAdminSubdomain(sub); got != want {
			t.Errorf("IsAdminSubdomain(%q) = %v, want %v", sub, got, want)
		}
	}
}

// office#322: a native app's bundled frontend sends Origin capacitor://localhost
// (iOS) or https://localhost (Android). Neither names the site the app called,
// so the tenant comes from Host. Local dev, where Host is itself loopback,
// keeps resolving from Origin.
func TestNativeAppOriginResolvesFromHost(t *testing.T) {
	serving(t, "example.com")
	for _, tt := range []struct {
		name, host, origin, wantSub string
		wantForeign                 bool
	}{
		{"iOS app", "acme.example.com", "capacitor://localhost", "acme", false},
		{"Android app", "acme.example.com", "https://localhost", "acme", false},
		{"ionic scheme", "acme.example.com", "ionic://localhost", "acme", false},
		{"loopback origin with a port", "beta.example.com", "http://acme.localhost:5173", "beta", false},
		{"loopback IP origin", "beta.example.com", "http://127.0.0.1:5173", "beta", false},
		{"native origin cannot widen what is served", "evil.test", "capacitor://localhost", "", true},
		{"local dev keeps the Origin", "localhost:7001", "http://acme.ctoup.localhost:5173", "acme", false},
		{"browser on the deployment keeps the Origin", "api.example.com", "https://acme.example.com", "acme", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, err := ParseHost(hostRequest(tt.host, map[string]string{"Origin": tt.origin}))
			if tt.wantForeign {
				if !errors.Is(err, ErrForeignHost) {
					t.Fatalf("err = %v, want ErrForeignHost", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			if h.Subdomain != tt.wantSub {
				t.Errorf("subdomain = %q, want %q", h.Subdomain, tt.wantSub)
			}
		})
	}
}
