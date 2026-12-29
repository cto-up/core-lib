package service

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/shared/auth"
)

// A handler outside the administration asks for a second factor itself: the
// session's level has to reach it (office#1421).
func TestAStepUpReadsTheSession(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for name, tc := range map[string]struct {
		info *auth.AALInfo
		err  error
		code int
		body string
	}{
		"gave it":         {info: &auth.AALInfo{Current: "aal2", Available: "aal2"}, code: 200},
		"did not give it": {info: &auth.AALInfo{Current: "aal1", Available: "aal2"}, code: 403, body: `"code":"session_aal2_required"`},
		"has none":        {info: &auth.AALInfo{Current: "aal1", Available: "aal1"}, code: 403, body: `"id":"mfa_not_configured"`},
		"cannot tell":     {err: errors.New("down"), code: 503},
	} {
		provider := sessionOf{user: &auth.AuthenticatedUser{UserID: "u1", Claims: map[string]interface{}{"USER": true}}, info: tc.info, err: tc.err}
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set(auth.AUTH_TENANT_ID_KEY, "t1") }, NewAuthMiddleware(provider, nil, nil).MiddlewareFunc())
		r.POST("/api/v1/care/x", func(c *gin.Context) {
			if auth.RequireAAL2StepUp(c) {
				c.Status(http.StatusOK)
			}
		})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/care/x", nil))
		require.Equal(t, tc.code, w.Code, "%s: %s", name, w.Body.String())
		require.Contains(t, w.Body.String(), tc.body, name)
	}
}
