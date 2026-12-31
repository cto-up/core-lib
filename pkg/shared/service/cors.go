package service

import (
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
)

// nativeAppOrigins are the origins a Capacitor app's WebView sends. The app
// authenticates with X-Session-Token and credentials: "omit", so it is allowed
// to read responses but never given credentials: any dev server on a user's
// machine is also https://localhost.
var nativeAppOrigins = map[string]bool{
	"https://localhost":     true,
	"capacitor://localhost": true,
}

// CORS is the router-wide CORS middleware of a product served under domain
// (the DOMAIN variable: "404ville.com", or "ctoup.localhost:5173" in dev).
//
//   - the domain and its subdomains: origin echoed, with credentials (the web
//     app and every tenant, which use the session cookie);
//   - a hosted extension, <prefix>.ext.<domain>: no CORS header. Its pages are
//     not the product's, and a browser sends them the session cookie;
//   - a native app's origin: echoed, without credentials;
//   - anything else, or no Origin (a server or MCP client): no CORS header, so
//     a browser on another site cannot read the response.
//
// It replaces each product's copy, which echoed any origin with credentials
// and fell back to the Referer (hub#782). allowHeaders and exposeHeaders stay
// the product's: they list the headers its own frontend sends and reads.
func CORS(domain, allowHeaders, exposeHeaders string) gin.HandlerFunc {
	domain = strings.ToLower(strings.TrimSpace(domain))
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Add("Vary", "Origin")
		switch origin := c.Request.Header.Get("Origin"); {
		case origin == "":
		case originUnder(origin, domain):
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Credentials", "true")
		case nativeAppOrigins[origin]:
			h.Set("Access-Control-Allow-Origin", origin)
		}
		h.Set("Access-Control-Allow-Headers", allowHeaders)
		h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, DELETE, OPTIONS, PATCH")
		h.Set("Access-Control-Expose-Headers", exposeHeaders)

		if c.Request.Method == "OPTIONS" {
			h.Set("Cache-Control", "no-store, max-age=0")
			c.AbortWithStatus(204)
			return
		}
		c.Next()
	}
}

// originUnder reports whether origin is domain or one of its subdomains, a
// hosted extension excepted, over https (or http for a local dev domain).
func originUnder(origin, domain string) bool {
	if domain == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.Path != "" || u.User != nil {
		return false
	}
	local := strings.Contains(domain, "localhost")
	if u.Scheme != "https" && !(local && u.Scheme == "http") {
		return false
	}
	host := strings.ToLower(u.Host)
	return host == domain || strings.HasSuffix(host, "."+domain) && !strings.HasSuffix(host, ".ext."+domain)
}
