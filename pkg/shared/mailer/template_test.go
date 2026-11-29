package mailer_test

import (
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestGetTemplate(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// Change to the root directory for the test
	originalWd, _ := os.Getwd()
	defer os.Chdir(originalWd) // Restore original working directory after test

	// Go up three levels to reach the root directory
	os.Chdir("../../../")

	tests := []struct {
		name         string
		origin       string
		templateName string
		expectedPath string
		shouldError  bool
	}{
		{
			name:         "Human subdomain template exists",
			origin:       "https://human.alineo.com",
			templateName: "email-verification.html",
			expectedPath: "templates/alineo.com/human/email-verification.html",
			shouldError:  false,
		},
		{
			name:         "Domain template fallback",
			origin:       "https://api.alineo.com",
			templateName: "email-verification.html",
			expectedPath: "templates/alineo.com/email-verification.html",
			shouldError:  false,
		},
		{
			name:         "Base template fallback",
			origin:       "https://example.com",
			templateName: "email-verification.html",
			expectedPath: "templates/email-verification.html",
			shouldError:  false,
		},
		{
			name:         "Template not found",
			origin:       "https://example.com",
			templateName: "non-existent.html",
			expectedPath: "",
			shouldError:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create a test request with the specified origin
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("Origin", tt.origin)
			servingOrigin(t, tt.origin)

			// Create a test context
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = req

			// Call GetTemplate
			result, err := mailer.GetTemplate(c, tt.templateName)

			if tt.shouldError {
				assert.Error(t, err)
				assert.Empty(t, result)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expectedPath, result)
			}
		})
	}
}

func TestRenderDomainTemplateContactEmail(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	originalWd, _ := os.Getwd()
	defer os.Chdir(originalWd)
	os.Chdir(dir)
	assert.NoError(t, os.MkdirAll("templates", 0o755))
	assert.NoError(t, os.WriteFile("templates/footer.html", []byte(`<a href="mailto:{{contactEmail}}">{{contactEmail}}</a>`), 0o600))

	for origin, want := range map[string]string{
		"https://acme.taskfactory.eu":   "contact@taskfactory.eu",
		"https://taskfactory.cloud":     "contact@taskfactory.cloud",
		"https://corpa.ctoup.localhost": "contact@ctoup.localhost",
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Origin", origin)
		req.Host = strings.TrimPrefix(origin, "https://")
		servingOrigin(t, origin)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = req

		body, err := mailer.RenderDomainTemplate(c, "footer.html", nil)
		assert.NoError(t, err, origin)
		assert.Equal(t, `<a href="mailto:`+want+`">`+want+`</a>`, body, origin)
	}
}

func TestRenderTemplateForDomain(t *testing.T) {
	file := filepath.Join(t.TempDir(), "footer.html")
	assert.NoError(t, os.WriteFile(file, []byte(`{{contactEmail}}`), 0o600))
	for domain, want := range map[string]string{
		"ourechos.com":   "contact@ourechos.com",
		"localhost:3000": "contact@localhost",
	} {
		body, err := mailer.RenderTemplateForDomain(file, domain, nil)
		assert.NoError(t, err, domain)
		assert.Equal(t, want, body, domain)
	}
}

// servingOrigin makes the origin's host the deployment's domain, as each
// case is a deployment of its own.
func servingOrigin(t *testing.T, origin string) {
	t.Helper()
	u, err := url.Parse(origin)
	if err != nil {
		t.Fatal(err)
	}
	prev := config.Current()
	next := prev
	next.Site.Domain = u.Hostname()
	config.Set(next)
	t.Cleanup(func() { config.Set(prev) })
}
