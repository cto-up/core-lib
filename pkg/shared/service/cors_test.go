package service

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func corsResponse(domain, method, origin string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(CORS(domain, "Authorization, X-Session-Token", "ETag"))
	r.Any("/api/v1/x", func(c *gin.Context) { c.Status(http.StatusOK) })
	req := httptest.NewRequest(method, "/api/v1/x", nil)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// Only the product's own domain gets credentials; a native app is readable
// without them; every other site gets nothing (hub#782).
func TestCORSTrustsOnlyTheDomainWithCredentials(t *testing.T) {
	cases := []struct {
		name, domain, origin string
		allow                string
		creds                bool
	}{
		{"a tenant subdomain", "404ville.com", "https://acme.404ville.com", "https://acme.404ville.com", true},
		{"the apex", "404ville.com", "https://404ville.com", "https://404ville.com", true},
		{"an organization named ext", "404ville.com", "https://ext.404ville.com", "https://ext.404ville.com", true},
		{"a hosted extension (office#1478)", "404ville.com", "https://inbox.ext.404ville.com", "", false},
		{"a hosted extension, deeper", "404ville.com", "https://a.INBOX.Ext.404ville.com", "", false},
		{"a hosted extension in local dev", "ctoup.localhost:5173", "http://inbox.ext.ctoup.localhost:5173", "", false},
		{"another site", "404ville.com", "https://evil.example", "", false},
		{"a look-alike suffix", "404ville.com", "https://404ville.com.evil.example", "", false},
		{"a look-alike prefix", "404ville.com", "https://evil404ville.com", "", false},
		{"plain http in production", "404ville.com", "http://acme.404ville.com", "", false},
		{"the Android app", "404ville.com", "https://localhost", "https://localhost", false},
		{"a Capacitor app", "404ville.com", "capacitor://localhost", "capacitor://localhost", false},
		{"local dev", "ctoup.localhost:5173", "http://acme.ctoup.localhost:5173", "http://acme.ctoup.localhost:5173", true},
		{"no Origin (a server or MCP client)", "404ville.com", "", "", false},
		{"null origin", "404ville.com", "null", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := corsResponse(tc.domain, http.MethodGet, tc.origin)
			assert.Equal(t, http.StatusOK, w.Code, "the request itself is always served")
			assert.Equal(t, tc.allow, w.Header().Get("Access-Control-Allow-Origin"))
			creds := w.Header().Get("Access-Control-Allow-Credentials") == "true"
			assert.Equal(t, tc.creds, creds, "Allow-Credentials")
			assert.Contains(t, w.Header().Values("Vary"), "Origin")
		})
	}
}

func TestCORSPreflightNeverFallsBackToTheReferer(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(CORS("404ville.com", "Authorization", ""))
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Referer", "https://evil.example/page")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))

	pre := corsResponse("404ville.com", http.MethodOptions, "https://acme.404ville.com")
	assert.Equal(t, http.StatusNoContent, pre.Code)
	assert.Equal(t, "Authorization, X-Session-Token", pre.Header().Get("Access-Control-Allow-Headers"))
}
