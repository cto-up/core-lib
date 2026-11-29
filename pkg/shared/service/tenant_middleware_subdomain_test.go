package service

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cto-up/core-lib/pkg/shared/config"
	utils "github.com/cto-up/core-lib/pkg/shared/util"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// The tenant middleware resolves a tenant from the request subdomain, and
// aborts with 404 when none matches. Infrastructure subdomains must skip that
// lookup: they name a vhost, not a tenant.
//
// This is only reachable for requests with NO Origin header, because GetHost
// prefers Origin over Host — which is precisely the shape of an inbound request
// from an external system. A provider redirecting a browser to an OAuth
// callback performs a cross-site top-level navigation, which sends no Origin;
// so does a webhook POST. Both used to be rejected as "Tenant not found" before
// their handler ran, despite each carrying its own tenant context (the OAuth
// state row, the webhook id).
//
// The assertion is on the subdomain classification rather than the middleware
// itself so it needs no database.
func TestInfrastructureSubdomainsAreTenantless(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prev := config.Current()
	next := prev
	next.Site.Domain = "example.com"
	config.Set(next)
	t.Cleanup(func() { config.Set(prev) })

	tenantless := IsInfrastructureSubdomain

	for _, tc := range []struct {
		host string
		want bool
		why  string
	}{
		{"api.example.com", true, "OAuth callbacks and webhooks land here with no Origin"},
		{"auth.example.com", true, "Kratos"},
		{"admin.example.com", true, "admin console"},
		{"www.example.com", true, "apex"},
		{"docs.example.com", true, "the role-gated docs sites (lms ADR 062)"},
		{"example.com", true, "apex"},
		{"acme.example.com", false, "a real tenant must still resolve"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/public-api/v1/agent/oauth/callback", nil)
		req.Host = tc.host // deliberately no Origin header

		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = req

		sub, err := utils.GetSubdomain(c)
		require.NoError(t, err, tc.host)
		require.Equal(t, tc.want, tenantless(sub),
			"%s (subdomain %q): %s", tc.host, sub, tc.why)
	}
}

// office#322: the mobile app's bundled frontend calls https://<tenant>.<domain>
// with Origin capacitor://localhost (iOS) or https://localhost (Android); the
// middleware must look up that tenant, not the empty subdomain of "localhost".
func TestNativeAppCallResolvesTheCalledTenant(t *testing.T) {
	gin.SetMode(gin.TestMode)
	prev := config.Current()
	next := prev
	next.Site.Domain = "example.com"
	config.Set(next)
	t.Cleanup(func() { config.Set(prev) })

	for _, origin := range []string{"capacitor://localhost", "https://localhost"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil)
		req.Host = "acme.example.com"
		req.Header.Set("Origin", origin)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = req

		sub, err := utils.GetSubdomain(c)
		require.NoError(t, err, origin)
		require.Equal(t, "acme", sub, origin)
		require.False(t, IsInfrastructureSubdomain(sub), origin)
	}
}
