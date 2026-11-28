package core

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/cto-up/core-lib/pkg/shared/util"
	"github.com/gin-gonic/gin"
)

func linkContext(t *testing.T, host, origin string) *gin.Context {
	t.Helper()
	prev := config.Current()
	next := prev
	next.Site.Domain = "example.com"
	config.Set(next)
	t.Cleanup(func() { config.Set(prev) })

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	c.Request.Host = host
	if origin != "" {
		c.Request.Header.Set("Origin", origin)
	}
	return c
}

// office#273: a client chose the host emailed links point to by sending an
// Origin of its own.
func TestEmailedLinksRefuseAForgedOrigin(t *testing.T) {
	links := map[string]func(*gin.Context) (string, error){
		"reset":        func(c *gin.Context) (string, error) { return getResetPasswordURL(c) },
		"reset/tenant": func(c *gin.Context) (string, error) { return getResetPasswordURL(c, "acme") },
		"welcome":      func(c *gin.Context) (string, error) { return getWelcomeEmailURL(c, "acme") },
		"verify-email": getConfirmationEmailURL,
	}
	for name, link := range links {
		c := linkContext(t, "api.example.com", "http://acme.not-ours.example")
		got, err := link(c)
		if !errors.Is(err, util.ErrForeignHost) {
			t.Errorf("%s: err = %v, want ErrForeignHost", name, err)
		}
		if strings.Contains(got, "not-ours") {
			t.Errorf("%s: link %q follows the forged Origin", name, got)
		}
	}
}

func TestEmailedLinksUseTheDeploymentsOwnSite(t *testing.T) {
	c := linkContext(t, "api.example.com", "https://acme.example.com")
	for name, want := range map[string]string{
		"reset":        "https://acme.example.com/signin?from=/",
		"verify-email": "https://acme.example.com/verify-email",
	} {
		var got string
		var err error
		if name == "reset" {
			got, err = getResetPasswordURL(c)
		} else {
			got, err = getConfirmationEmailURL(c)
		}
		if err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
}
