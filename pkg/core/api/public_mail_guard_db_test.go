//go:build testutils

package core

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/cto-up/core-lib/pkg/shared/humancheck"
)

// openGuard lets every request through, for tests about what comes after it.
type openGuard struct{}

func (openGuard) challenge() (humancheck.Challenge, error)           { return humancheck.Challenge{}, nil }
func (openGuard) useProof(context.Context, string) error             { return nil }
func (openGuard) claimNetwork(context.Context, string, string) error { return nil }
func (openGuard) canReceive(context.Context, string) bool            { return true }
func (openGuard) stopped(context.Context) (bool, error)              { return false, nil }

func useMailKey(t *testing.T) {
	t.Helper()
	before := config.Current()
	next := before
	next.Email.RecipientKey = base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	config.Set(next)
	t.Cleanup(func() { config.Set(before) })
}

// solvedProof does what the browser does: fetch a challenge, find the number.
func solvedProof(t *testing.T, uh *UserHandler) string {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/public-api/v1/auth/challenge", nil)
	uh.GetAuthChallenge(c)
	require.Equal(t, http.StatusOK, w.Code)
	var ch core.AuthChallenge
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &ch))
	for n := range ch.MaxNumber {
		sum := sha256.Sum256(fmt.Appendf(nil, "%s:%d", ch.Salt, n))
		if hex.EncodeToString(sum[:]) == ch.Challenge {
			raw, _ := json.Marshal(map[string]any{"salt": ch.Salt, "challenge": ch.Challenge, "signature": ch.Signature, "number": n})
			return base64.StdEncoding.EncodeToString(raw)
		}
	}
	t.Fatal("no solution")
	return ""
}

func postPublic(handler gin.HandlerFunc, tenantID, ip, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/public", strings.NewReader(body))
	c.Request.RemoteAddr = ip + ":4242"
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("Origin", "http://"+tenantID+".ctoup.localhost:5173")
	c.Request.Host = tenantID + ".ctoup.localhost:5173"
	c.Set(auth.AUTH_TENANT_ID_KEY, tenantID)
	handler(c)
	return w
}

func TestPublicEmailFormsAreGuarded(t *testing.T) {
	useMailKey(t)
	store := testutils.NewTestStore(t)
	signupTenant(t, store, "guarded")
	reachable := true
	var dns error
	setup := func() (*UserHandler, *signupMailer, *signupUsers) {
		mails, users := &signupMailer{}, &signupUsers{}
		g := newMailGuard(store)
		g.reachable = func(context.Context, string) (bool, error) { return reachable, dns }
		return &UserHandler{store: store, authProvider: signupProvider{client: mails}, userService: users, mailGuard: g}, mails, users
	}
	identifyBody := func(email, proof string) string { return fmt.Sprintf(`{"email":%q,"proof":%q}`, email, proof) }

	t.Run("no proof, no account and no email, on every form", func(t *testing.T) {
		uh, mails, users := setup()
		for name, h := range map[string]gin.HandlerFunc{"identify": uh.IdentifyUser, "sign-up": uh.Signup, "reset": uh.ResetPasswordRequest} {
			w := postPublic(h, "guarded", "192.0.2.1", `{"email":"a@acme.com","name":"A"}`)
			require.Equal(t, http.StatusBadRequest, w.Code, name)
			require.Contains(t, w.Body.String(), `"check_failed"`, name)
		}
		require.Zero(t, mails.mails)
		require.Zero(t, users.creates)
	})

	t.Run("a proof works once", func(t *testing.T) {
		uh, mails, _ := setup()
		proof := solvedProof(t, uh)
		require.Equal(t, http.StatusOK, postPublic(uh.IdentifyUser, "guarded", "192.0.2.2", identifyBody("once@acme.com", proof)).Code)
		require.Equal(t, http.StatusBadRequest, postPublic(uh.IdentifyUser, "guarded", "192.0.2.2", identifyBody("twice@acme.com", proof)).Code)
		require.Equal(t, 1, mails.mails)
	})

	t.Run("a domain without a mail server is refused before the account", func(t *testing.T) {
		uh, mails, users := setup()
		reachable = false
		defer func() { reachable = true }()
		w := postPublic(uh.IdentifyUser, "guarded", "192.0.2.3", identifyBody("a@invented.example", solvedProof(t, uh)))
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), `"address_unreachable"`)
		require.Zero(t, mails.mails)
		require.Zero(t, users.creates)
	})

	t.Run("a DNS that does not answer blocks nobody", func(t *testing.T) {
		uh, mails, _ := setup()
		reachable, dns = false, errors.New("i/o timeout")
		defer func() { reachable, dns = true, nil }()
		require.Equal(t, http.StatusOK, postPublic(uh.IdentifyUser, "guarded", "192.0.2.4", identifyBody("real@acme.com", solvedProof(t, uh))).Code)
		require.Equal(t, 1, mails.mails)
	})

	t.Run("a network over its addresses is told when to come back", func(t *testing.T) {
		uh, mails, _ := setup()
		for i := range networkMaxAddresses {
			require.NoError(t, uh.mailGuard.claimNetwork(context.Background(), "192.0.2.5", fmt.Sprintf("p%d@acme.com", i)))
		}
		w := postPublic(uh.IdentifyUser, "guarded", "192.0.2.5", identifyBody("one-more@acme.com", solvedProof(t, uh)))
		require.Equal(t, http.StatusTooManyRequests, w.Code)
		require.Contains(t, w.Body.String(), `"retryAfterMinutes":60`)
		require.Zero(t, mails.mails)
		require.Equal(t, http.StatusOK, postPublic(uh.IdentifyUser, "guarded", "192.0.2.5", identifyBody("p3@acme.com", solvedProof(t, uh))).Code, "an address typed before")
		require.Equal(t, http.StatusOK, postPublic(uh.IdentifyUser, "guarded", "192.0.2.6", identifyBody("one-more@acme.com", solvedProof(t, uh))).Code, "another network")

		_, err := store.ConnPool.Exec(context.Background(), `UPDATE core_public_mail_networks SET first_at = first_at - interval '61 minutes'`)
		require.NoError(t, err)
		require.NoError(t, uh.mailGuard.claimNetwork(context.Background(), "192.0.2.5", "later@acme.com"))
	})

	t.Run("two replicas share the limit and the proofs", func(t *testing.T) {
		a, _, _ := setup()
		b, _, _ := setup()
		var passed atomic.Int32
		var wg sync.WaitGroup
		for i := range 2 * networkMaxAddresses {
			g := a.mailGuard
			if i%2 == 1 {
				g = b.mailGuard
			}
			wg.Go(func() {
				if g.claimNetwork(context.Background(), "192.0.2.7", fmt.Sprintf("r%d@acme.com", i)) == nil {
					passed.Add(1)
				}
			})
		}
		wg.Wait()
		require.EqualValues(t, networkMaxAddresses, passed.Load())

		proof := solvedProof(t, a)
		require.NoError(t, a.mailGuard.useProof(context.Background(), proof))
		require.ErrorIs(t, b.mailGuard.useProof(context.Background(), proof), humancheck.ErrInvalid)
	})
}

func TestNetworkOf(t *testing.T) {
	require.Equal(t, "192.0.2.1", networkOf("192.0.2.1"))
	require.Equal(t, "192.0.2.1", networkOf("::ffff:192.0.2.1"))
	require.Equal(t, networkOf("2001:db8:1:2::1"), networkOf("2001:db8:1:2:ffff::9"))
	require.NotEqual(t, networkOf("2001:db8:1:2::1"), networkOf("2001:db8:1:3::1"))
}
