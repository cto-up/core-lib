//go:build testutils

package core

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaimPublicEmailSend(t *testing.T) {
	store := testutils.NewTestStore(t)
	ctx := context.Background()

	t.Run("a second send inside the cooldown is refused", func(t *testing.T) {
		ok, err := claimPublicEmailSend(ctx, store, publicEmailSignup, "t1", "cooldown@example.com")
		require.NoError(t, err)
		assert.True(t, ok)

		ok, err = claimPublicEmailSend(ctx, store, publicEmailSignup, "t1", "cooldown@example.com")
		require.NoError(t, err)
		assert.False(t, ok, "resubmitting the form at once must not send a second mail")

		ok, err = claimPublicEmailSend(ctx, store, publicEmailSignup, "t1", "someone-else@example.com")
		require.NoError(t, err)
		assert.True(t, ok, "the cap is per address")

		ok, err = claimPublicEmailSend(ctx, store, publicEmailSignup, "t2", "cooldown@example.com")
		require.NoError(t, err)
		assert.True(t, ok, "the cap is per tenant: signing up on a second tenant is not swallowed")
	})

	t.Run("the cooldown lapses", func(t *testing.T) {
		ok, err := claimPublicEmailSend(ctx, store, publicEmailSignup, "t1", "lapse@example.com")
		require.NoError(t, err)
		require.True(t, ok)

		_, err = store.ConnPool.Exec(ctx,
			`UPDATE core_signup_email_throttle SET last_sent_at = last_sent_at - interval '61 seconds'`)
		require.NoError(t, err)

		ok, err = claimPublicEmailSend(ctx, store, publicEmailSignup, "t1", "lapse@example.com")
		require.NoError(t, err)
		assert.True(t, ok)
	})

	t.Run("the window caps sends until it rolls over", func(t *testing.T) {
		claim := func() bool {
			_, err := store.ClaimSignupEmailSend(ctx, repository.ClaimSignupEmailSendParams{
				EmailHash:       "window",
				WindowSeconds:   signupEmailWindowSeconds,
				CooldownSeconds: 0,
				MaxPerWindow:    signupEmailMaxPerWindow,
			})
			return err == nil
		}
		for i := 0; i < signupEmailMaxPerWindow; i++ {
			require.True(t, claim(), "send %d is inside the window's allowance", i+1)
		}
		assert.False(t, claim(), "one past the allowance is refused")

		_, err := store.ConnPool.Exec(ctx,
			`UPDATE core_signup_email_throttle SET window_started_at = window_started_at - interval '2 hours' WHERE email_hash = 'window'`)
		require.NoError(t, err)
		assert.True(t, claim(), "a new window starts a new allowance")
		assert.True(t, claim())
	})
}

// resetMailer counts the resets asked of the provider, and knows nobody.
type resetMailer struct {
	auth.AuthClient
	asked int
}

func (m *resetMailer) PasswordResetLinkWithSettings(context.Context, string, *auth.ActionCodeSettings) (string, error) {
	m.asked++
	return "", &auth.AuthError{Code: auth.ErrorCodeUserNotFound, Message: "nobody"}
}

// office#824. Each request sent one email, with no end.
func TestPublicEmailsToOneAddressAreLimited(t *testing.T) {
	store := testutils.NewTestStore(t)
	signupTenant(t, store, "one")
	signupTenant(t, store, "two")
	body := `{"email":" Member@Example.com ","name":"Ann"}`
	post := func(h func(*UserHandler) (int, string), uh *UserHandler) string {
		t.Helper()
		code, answer := h(uh)
		require.Equal(t, http.StatusOK, code, answer)
		return answer
	}
	reset := func(tenant string) func(*UserHandler) (int, string) {
		return func(uh *UserHandler) (int, string) {
			w := postPublic(uh.ResetPasswordRequest, tenant, "192.0.2.1", body)
			return w.Code, w.Body.String()
		}
	}
	age := func(column, by string) {
		_, err := store.ConnPool.Exec(context.Background(), fmt.Sprintf(`UPDATE core_signup_email_throttle SET %[1]s = %[1]s - interval '%[2]s'`, column, by))
		require.NoError(t, err)
	}

	t.Run("password reset", func(t *testing.T) {
		mails := &resetMailer{}
		uh := &UserHandler{store: store, authProvider: signupProvider{client: mails}, mailGuard: openGuard{}}
		first := post(reset("one"), uh)
		require.Equal(t, first, post(reset("one"), uh))
		require.Equal(t, 1, mails.asked, "a second one within 60 seconds")
		post(reset("two"), uh)
		require.Equal(t, 2, mails.asked, "one organisation does not block another")

		for range 4 {
			age("last_sent_at", "61 seconds")
			post(reset("one"), uh)
		}
		require.Equal(t, 6, mails.asked)
		age("last_sent_at", "61 seconds")
		require.Equal(t, first, post(reset("one"), uh))
		require.Equal(t, 6, mails.asked, "a sixth within the hour")
		age("window_started_at", "2 hours")
		post(reset("one"), uh)
		require.Equal(t, 7, mails.asked)
	})

	t.Run("already registered", func(t *testing.T) {
		_, err := store.ConnPool.Exec(context.Background(), `DELETE FROM core_signup_email_throttle`)
		require.NoError(t, err)
		for _, sql := range []string{
			`INSERT INTO core_users (id, email, profile, roles) VALUES ('m', 'member@example.com', '{}', '{}')`,
			`INSERT INTO core_user_tenant_memberships (user_id, tenant_id, status, joined_at, roles) VALUES ('m', 'one', 'active', NOW(), '{USER}')`,
		} {
			_, err := store.ConnPool.Exec(context.Background(), sql)
			require.NoError(t, err)
		}
		mails := &signupMailer{}
		users := &signupUsers{existing: &core.User{Id: "m", Email: "member@example.com"}}
		uh := &UserHandler{store: store, authProvider: signupProvider{client: mails}, userService: users, mailGuard: openGuard{}}
		again := func(uh *UserHandler) (int, string) {
			w := signup(uh, "one", body)
			return w.Code, w.Body.String()
		}
		post(again, uh)
		post(again, uh)
		require.Equal(t, 1, mails.mails)

		resets := &resetMailer{}
		uh.authProvider = signupProvider{client: resets}
		post(reset("one"), uh)
		require.Equal(t, 1, resets.asked, "a sign-up does not block a reset")
	})
}
