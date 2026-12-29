package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	ory "github.com/ory/kratos-client-go"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/auth/kratos"
)

type fakeRules struct {
	auth.SignInRules
	mayAct func(tenantID, sessionID string, u *auth.AuthenticatedUser) error
}

func (r fakeRules) MayAct(_ context.Context, tenantID, sessionID string, u *auth.AuthenticatedUser) error {
	return r.mayAct(tenantID, sessionID, u)
}

type tenantsOfNobody struct{ auth.MultitenantService }

func (tenantsOfNobody) IsReseller(context.Context, string) (bool, error) { return false, nil }
func (tenantsOfNobody) GetTenantAllowSignUp(context.Context, string) (bool, error) {
	return false, nil
}

// memberCall sends a request to alpha by a session whose account has metadata.
func memberCall(t *testing.T, metadata string) *httptest.ResponseRecorder {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"s1","active":true,"authenticator_assurance_level":"aal1","identity":{"id":"ann","schema_id":"default","schema_url":"x","traits":{"email":"ann@alpha.com"},"metadata_public":%s}}`, metadata)
	}))
	defer srv.Close()
	cfg := ory.NewConfiguration()
	cfg.Servers = ory.ServerConfigurations{{URL: srv.URL}}
	client := ory.NewAPIClient(cfg)
	provider := kratos.NewKratosAuthProvider(t.Context(), client, client, tenantsOfNobody{})

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set(auth.AUTH_TENANT_ID_KEY, "alpha") })
	router.Use(NewAuthMiddleware(provider, nil, nil).MiddlewareFunc())
	router.GET("/api/v1/x", func(c *gin.Context) { c.Status(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/api/v1/x", nil)
	req.Header.Set("X-Session-Token", "token")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

const (
	memberOfAlpha = `{"tenant_memberships":[{"tenant_id":"alpha","roles":["USER"]}]}`
	platformStaff = `{"global_roles":["ADMIN"],"tenant_memberships":[{"tenant_id":"alpha","roles":["USER"]}]}`
)

func withRules(t *testing.T, r auth.SignInRules) {
	auth.SetSignInRules(r)
	t.Cleanup(func() { auth.SetSignInRules(nil) })
}

func TestWithoutSignInRulesAMemberEntersAsBefore(t *testing.T) {
	w := memberCall(t, memberOfAlpha)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Empty(t, w.Header().Get(auth.HeaderSessionEndsAt))
}

func TestSignInRulesDecideForAMember(t *testing.T) {
	ends := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	var asked []string
	withRules(t, fakeRules{mayAct: func(tenantID, sessionID string, u *auth.AuthenticatedUser) error {
		asked = append(asked, tenantID+" "+sessionID+" "+u.UserID)
		u.SessionEndsAt = ends
		return nil
	}})
	w := memberCall(t, memberOfAlpha)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, []string{"alpha s1 ann"}, asked)
	require.Equal(t, "2027-01-02T03:04:05Z", w.Header().Get(auth.HeaderSessionEndsAt))

	require.Equal(t, http.StatusOK, memberCall(t, platformStaff).Code)
	require.Len(t, asked, 1, "platform staff are not under a tenant's rules")
}

func TestARefusalOfTheSignInRulesReachesTheApp(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		status int
		body   string
	}{
		"must use the company's provider": {&auth.SignInRefusal{Status: http.StatusUnauthorized, Code: "sso_required", Message: "m"}, http.StatusUnauthorized, `"code":"sso_required"`},
		"could not be read":               {&auth.SignInRefusal{Status: http.StatusServiceUnavailable, Code: auth.ErrorCodeSignInUnchecked}, http.StatusServiceUnavailable, `"code":"sign_in_unchecked"`},
		"anything else":                   {errors.New("boom"), http.StatusUnauthorized, `"message":"Unauthorized"`},
	} {
		t.Run(name, func(t *testing.T) {
			withRules(t, fakeRules{mayAct: func(string, string, *auth.AuthenticatedUser) error { return tc.err }})
			w := memberCall(t, memberOfAlpha)
			require.Equal(t, tc.status, w.Code)
			require.Contains(t, w.Body.String(), tc.body)
		})
	}
}

// The provider's own second factor opens the door Require MFA closes, never a
// step-up.
func TestASecondFactorAtTheProviderIsNotAStepUp(t *testing.T) {
	user := &auth.AuthenticatedUser{AAL: "aal1", SecondFactorAtIdP: true}
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/x", nil)
	c.Set(auth.AUTH_TENANT_ID_KEY, "alpha")
	SetSecondFactorSettings(nil)
	t.Cleanup(func() { secondFactorSettings.Store(nil) })
	require.True(t, admitSecondFactor(c, nil, user))
	require.False(t, auth.RequireAAL2StepUp(c))
}
