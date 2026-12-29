package core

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
	"github.com/cto-up/core-lib/pkg/shared/service"
)

type mfaSession struct {
	aal         string
	method      string // the second factor given, "" for none
	age         time.Duration
	credentials string // the identity's second factors, as Kratos lists them
}

const hasSecurityKey = `{"webauthn":{"type":"webauthn","identifiers":["u1"],"config":{"credentials":[{"id":"k1"}]}}}`

// deleteWebAuthn sends DELETE /api/v1/mfa/webauthn through the real middleware,
// provider and handler, against a fake Kratos. removed says whether Kratos was
// asked to delete the credential.
func deleteWebAuthn(t *testing.T, s mfaSession, header, value string) (w *httptest.ResponseRecorder, removed bool) {
	t.Helper()
	const identity = `"id":"u1","schema_id":"default","schema_url":"x","traits":{"email":"a@b.c"}`
	methods := `{"method":"password","aal":"aal1","completed_at":"2026-01-01T00:00:00Z"}`
	if s.method != "" {
		methods += fmt.Sprintf(`,{"method":%q,"aal":"aal2","completed_at":%q}`,
			s.method, time.Now().Add(-s.age).UTC().Format(time.RFC3339))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/sessions/whoami":
			_, _ = fmt.Fprintf(w, `{"id":"s1","active":true,"authenticator_assurance_level":%q,"authentication_methods":[%s],"identity":{%s}}`,
				s.aal, methods, identity)
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/credentials/webauthn"):
			removed = true
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/admin/identities/u1":
			_, _ = fmt.Fprintf(w, `{%s,"credentials":%s}`, identity, s.credentials)
		default:
			t.Errorf("unexpected Kratos call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := ory.NewConfiguration()
	cfg.Servers = ory.ServerConfigurations{{URL: srv.URL}}
	client := ory.NewAPIClient(cfg)
	provider := kratos.NewKratosAuthProvider(t.Context(), client, client, nil)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(service.NewAuthMiddleware(provider, nil, nil).MiddlewareFunc())
	router.DELETE("/api/v1/mfa/webauthn", NewMFAHandler(provider).DisableWebAuthn)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/mfa/webauthn", nil)
	req.Header.Set(header, value)
	w = httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w, removed
}

func TestRemovingASecurityKeyTakesARecentSecondFactor(t *testing.T) {
	for _, tc := range []struct {
		name    string
		session mfaSession
		removed bool
	}{
		{"password only", mfaSession{aal: "aal1", credentials: hasSecurityKey}, false},
		{"key just used", mfaSession{aal: "aal2", method: "webauthn", age: time.Minute, credentials: hasSecurityKey}, true},
		{"TOTP just used", mfaSession{aal: "aal2", method: "totp", age: time.Minute, credentials: hasSecurityKey}, true},
		{"recovery code just used, the key is lost", mfaSession{aal: "aal2", method: "lookup_secret", age: time.Minute, credentials: hasSecurityKey}, true},
		{"key used too long ago", mfaSession{aal: "aal2", method: "webauthn", age: 16 * time.Minute, credentials: hasSecurityKey}, false},
		{"recovery code used too long ago", mfaSession{aal: "aal2", method: "lookup_secret", age: 16 * time.Minute, credentials: hasSecurityKey}, false},
	} {
		for header, value := range map[string]string{
			"X-Session-Token": "token",
			"Cookie":          "ory_kratos_session=cookie",
		} {
			t.Run(tc.name+"/"+header, func(t *testing.T) {
				w, removed := deleteWebAuthn(t, tc.session, header, value)
				require.Equal(t, tc.removed, removed, "credential delete reached Kratos")
				if tc.removed {
					require.Equal(t, http.StatusOK, w.Code, w.Body.String())
					return
				}
				require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
				require.Contains(t, w.Body.String(), `"session_aal2_required"`)
			})
		}
	}
}

func TestRemovingASecurityKeyWithNoSecondFactorIsANoOp(t *testing.T) {
	w, removed := deleteWebAuthn(t, mfaSession{aal: "aal1", credentials: `{}`}, "X-Session-Token", "token")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.False(t, removed)
}
