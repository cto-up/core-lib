package kratos

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ory "github.com/ory/kratos-client-go"
	"github.com/stretchr/testify/require"
)

// The credentials are as Kratos v26.2 lists them.
const (
	keyless = `"webauthn":{"type":"webauthn","identifiers":["a@b.c"],"config":{"user_handle":"eA=="}}`
	withKey = `"webauthn":{"type":"webauthn","identifiers":["a@b.c"],"config":{"credentials":[{"id":"k"}],"user_handle":"eA=="}}`
	app     = `"totp":{"type":"totp","identifiers":["u"]}`
	codes   = `"lookup_secret":{"type":"lookup_secret","identifiers":["u"]}`
)

func kratosWith(t *testing.T, handler http.HandlerFunc) *KratosAuthProvider {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	cfg := ory.NewConfiguration()
	cfg.Servers = ory.ServerConfigurations{{URL: srv.URL}}
	client := ory.NewAPIClient(cfg)
	return NewKratosAuthProvider(t.Context(), client, client, nil)
}

func identity(id, credentials string) string {
	return `{"id":"` + id + `","schema_id":"default","schema_url":"x","traits":{},"credentials":{` + credentials + `}}`
}

func TestWithoutSecondFactorCountsKeysNotEntries(t *testing.T) {
	const a, b, c, d = "00000000-0000-4000-8000-00000000000a", "00000000-0000-4000-8000-00000000000b", "00000000-0000-4000-8000-00000000000c", "00000000-0000-4000-8000-00000000000d"
	p := kratosWith(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, []string{a, b, c, d}, r.URL.Query()["ids"], "an id that is no UUID would fail them all")
		_, _ = w.Write([]byte("[" + strings.Join([]string{identity(a, keyless), identity(b, withKey), identity(c, keyless+","+app), identity(d, "")}, ",") + "]"))
	})
	without, err := p.WithoutSecondFactor(t.Context(), []string{a, b, "firebase-uid", c, d})
	require.NoError(t, err)
	require.Equal(t, []string{a, d}, without)
}

func TestResetSecondFactorsRemovesThemAndSignsOut(t *testing.T) {
	for name, tc := range map[string]struct {
		held string
		gone []string
	}{
		"an app and codes": {keyless + "," + app + "," + codes, []string{"totp", "lookup_secret"}},
		"a key":            {withKey, []string{"webauthn"}},
		"none":             {keyless, nil},
	} {
		t.Run(name, func(t *testing.T) {
			var gone []string
			signedOut := false
			p := kratosWith(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet:
					_, _ = w.Write([]byte(identity("u", tc.held)))
				case strings.HasSuffix(r.URL.Path, "/sessions"):
					signedOut = true
					w.WriteHeader(http.StatusNoContent)
				default:
					gone = append(gone, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
					w.WriteHeader(http.StatusNoContent)
				}
			})
			require.NoError(t, p.ResetSecondFactors(t.Context(), "u"))
			require.Equal(t, tc.gone, gone)
			require.True(t, signedOut)
		})
	}
}
