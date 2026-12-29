package service

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	ory "github.com/ory/kratos-client-go"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/shared/auth/kratos"
)

const passwordOnly = `"authenticator_assurance_level":"aal1"`

// secondFactorGiven is a session whose second factor was given age ago.
func secondFactorGiven(method string, age time.Duration) string {
	return fmt.Sprintf(`"authenticator_assurance_level":"aal2","authentication_methods":[{"method":%q,"aal":"aal2","completed_at":%q}]`,
		method, time.Now().Add(-age).UTC().Format(time.RFC3339))
}

// adminWrite sends a write by a SUPER_ADMIN through the real middleware and
// provider. identity answers Kratos' admin identity lookup.
func adminWrite(t *testing.T, path, session string, identity http.HandlerFunc) (w *httptest.ResponseRecorder, reached bool) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/sessions/whoami":
			_, _ = w.Write([]byte(`{"id":"s1","active":true,` + session + `,"identity":{` + superAdmin + `}}`))
		case strings.HasPrefix(r.URL.Path, "/admin/identities/"):
			identity(w, r)
		default:
			t.Errorf("unexpected Kratos call %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	cfg := ory.NewConfiguration()
	cfg.Servers = ory.ServerConfigurations{{URL: srv.URL}}
	client := ory.NewAPIClient(cfg)
	provider := kratos.NewKratosAuthProvider(t.Context(), client, client, nil)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(NewAuthMiddleware(provider, nil, nil).MiddlewareFunc())
	router.POST(path, func(c *gin.Context) {
		reached = true
		c.Status(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.Header.Set("X-Session-Token", "token")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w, reached
}

const superAdmin = `"id":"u1","schema_id":"default","schema_url":"x","traits":{"email":"a@b.c"},"metadata_public":{"global_roles":["SUPER_ADMIN"]}`

func identityWith(credentials string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{` + superAdmin + `,"credentials":` + credentials + `}`))
	}
}

// Second factors that could not be read are not "no second factor".
func TestAnAdminWriteIsRefusedWhenSecondFactorsCannotBeRead(t *testing.T) {
	for name, identity := range map[string]http.HandlerFunc{
		"Kratos answers 500": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"code":500,"message":"down"}}`))
		},
		"a proxy answers 502": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusBadGateway)
		},
		"the connection drops": func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		},
	} {
		for _, path := range []string{"/superadmin-api/v1/x", "/admin-api/v1/x", "/api/v1/users/x"} {
			t.Run(name+path, func(t *testing.T) {
				w, reached := adminWrite(t, path, passwordOnly, identity)
				require.False(t, reached, "the handler ran")
				require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
				require.NotContains(t, w.Body.String(), "session_aal2_required")
			})
		}
	}
}

func TestAnAdminWriteFollowsTheSecondFactorsThatWereRead(t *testing.T) {
	// What Kratos lists for someone who registered no key (office#1421).
	const noFactor = `{"webauthn":{"type":"webauthn","identifiers":["u1"],"config":{"user_handle":"eA=="}}}`
	for name, credentials := range map[string]string{"nothing listed": `{}`, "a webauthn entry with no key": noFactor} {
		w, reached := adminWrite(t, "/admin-api/v1/x", passwordOnly, identityWith(credentials))
		require.False(t, reached, "an administrator needs a second factor: %s", name)
		require.Contains(t, w.Body.String(), "session_aal2_required", name)

		w, reached = adminWrite(t, "/api/v1/users/me/leave", passwordOnly, identityWith(credentials))
		require.True(t, reached, "their own account asks only who has one: %s %s", name, w.Body.String())
	}

	w, reached := adminWrite(t, "/admin-api/v1/x", passwordOnly, identityWith(`{"totp":{"type":"totp","identifiers":["u1"]}}`))
	require.False(t, reached)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), "session_aal2_required")
}

func TestAnAdminWriteAcceptsAnyRecentSecondFactor(t *testing.T) {
	everyFactor := identityWith(`{"totp":{"type":"totp","identifiers":["u1"]},"webauthn":{"type":"webauthn","identifiers":["u1"],"config":{"credentials":[{"id":"k1"}]}},"lookup_secret":{"type":"lookup_secret","identifiers":["u1"]}}`)
	for _, method := range []string{"totp", "webauthn", "lookup_secret"} {
		t.Run(method, func(t *testing.T) {
			w, reached := adminWrite(t, "/admin-api/v1/x", secondFactorGiven(method, time.Minute), everyFactor)
			require.True(t, reached, "just given: %s", w.Body.String())

			w, reached = adminWrite(t, "/admin-api/v1/x", secondFactorGiven(method, 16*time.Minute), everyFactor)
			require.False(t, reached, "given too long ago")
			require.Contains(t, w.Body.String(), "session_aal2_required")
		})
	}
}
