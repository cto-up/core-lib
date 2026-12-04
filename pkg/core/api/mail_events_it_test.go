//go:build testutils

package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
	"github.com/cto-up/core-lib/pkg/shared/mailer/mailtest"
)

const eventsSecret = "a-secret-nobody-guesses"

func TestWhatComesBackStopsThePlatformsSender(t *testing.T) {
	gin.SetMode(gin.TestMode)
	useMailKey(t)
	c := config.Current()
	c.Email.EventsSecret = eventsSecret
	config.Set(c)
	ctx := context.Background()
	store := testutils.NewTestStore(t)
	key, err := config.MailRecipientKey()
	require.NoError(t, err)
	require.NoError(t, mailer.SetDeliveryLog(store, key))
	relay := mailtest.New(t, "noreply@platform.test", false)
	relay.AsPlatform(t)

	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := store.ConnPool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	signupTenant(t, store, "acme")
	exec(`INSERT INTO core_users (id, email, profile, roles, last_seen_at) VALUES
		('root', 'root@platform.test', '{}', '{SUPER_ADMIN}', now()), ('ana', 'Ana@acme.test', '{}', '{}', now()),
		('new', 'new@acme.test', '{}', '{}', NULL)`)

	// Two replicas, each with its own handler.
	replicas := []*MailSenderHandler{NewMailSenderHandler(store), NewMailSenderHandler(store)}
	post := func(h *MailSenderHandler, secret, body string) int {
		w := httptest.NewRecorder()
		g, r := gin.CreateTestContext(w)
		r.POST("/public-api/v1/mail-events/:secret", func(c *gin.Context) { h.ReceiveMailEvents(c, c.Param("secret")) })
		g.Request = httptest.NewRequest(http.MethodPost, "/public-api/v1/mail-events/"+secret, strings.NewReader(body))
		r.ServeHTTP(w, g.Request)
		return w.Code
	}
	// The shape of Brevo's documented payloads.
	event := func(kind, email, id string) string {
		return fmt.Sprintf(`{"event":%q,"email":%q,"id":26224,"date":"2026-12-04 10:00:00","ts":1764838800,
			"message-id":"<201798300811.5787683@smtp-relay.mailin.fr>","X-Mailin-custom":%q,"subject":"s","reason":"550 no such user"}`, kind, email, id)
	}
	sent := func(n int) {
		for i := range n {
			addr := fmt.Sprintf("p%d@acme.test", i)
			mac, err := mailer.RecipientHMAC("acme", addr)
			require.NoError(t, err)
			exec(`INSERT INTO core_email_deliveries (tenant_id, kind, account, recipient_hmac, recipient_masked, recipient_role, status, message_id)
				VALUES ('acme', 'office.reminder', 'system', $1, 'p***@acme.test', 'to', 'accepted', $2)`, mac, fmt.Sprintf("<m%d@platform.test>", i))
		}
	}
	bounce := func(h *MailSenderHandler, i int) int {
		return post(h, eventsSecret, event("hard_bounce", fmt.Sprintf("p%d@acme.test", i), fmt.Sprintf("<m%d@platform.test>", i)))
	}
	state := func() core.MailSender {
		t.Helper()
		w := httptest.NewRecorder()
		g, _ := gin.CreateTestContext(w)
		g.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		g.Set(auth.AUTH_CLAIMS, map[string]interface{}{"SUPER_ADMIN": true})
		replicas[0].GetMailSender(g)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var s core.MailSender
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &s))
		return s
	}
	put := func(stopped bool, role string) int {
		w := httptest.NewRecorder()
		g, _ := gin.CreateTestContext(w)
		g.Request = httptest.NewRequest(http.MethodPut, "/", strings.NewReader(fmt.Sprintf(`{"stopped":%v}`, stopped)))
		g.Set(auth.AUTH_CLAIMS, map[string]interface{}{role: true})
		replicas[0].UpdateMailSender(g)
		return w.Code
	}
	alerts := func() (subjects []string) {
		for _, m := range relay.Messages() {
			if m.To[0] == "root@platform.test" {
				_, s, _ := strings.Cut(m.Data, "Subject: ")
				s, _, _ = strings.Cut(s, "\r\n")
				subjects = append(subjects, s)
			}
		}
		return subjects
	}
	write := func(kind, to string) error {
		return mailer.SendSystem(ctx, mailer.Message{Kind: kind, TenantID: "acme", To: []string{to}, Subject: "s", Body: "b"})
	}

	require.Equal(t, http.StatusNotFound, post(replicas[0], "wrong", event("spam", "a@b.test", "<x@y>")))
	require.Equal(t, http.StatusNoContent, post(replicas[0], eventsSecret, event("spam", "a@b.test", "<another-product@x>")))

	sent(200)
	require.Equal(t, http.StatusNoContent, post(replicas[0], eventsSecret, event("soft_bounce", "p0@acme.test", "<m0@platform.test>")))
	require.Zero(t, state().Bounced7d, "a full mailbox is not a bounce")

	for range 3 {
		require.Equal(t, http.StatusNoContent, bounce(replicas[0], 0))
	}
	require.Equal(t, http.StatusNoContent, post(replicas[1], eventsSecret, event("hard_bounce", "p1@acme.test", "<m0@platform.test>")),
		"the right email, another recipient")
	require.EqualValues(t, 1, state().Bounced7d, "each email counts once")
	bounce(replicas[1], 1)
	require.Empty(t, alerts())
	bounce(replicas[0], 2)
	require.Len(t, alerts(), 1, "over 1%: one warning")
	require.False(t, state().Stopped)
	require.NoError(t, write("core.tenant_invitation", "stranger@globex.test"))

	// The bounces that pass the limit reach both replicas at once.
	var wg sync.WaitGroup
	for i, h := range replicas {
		wg.Go(func() { bounce(h, 3+i) })
	}
	wg.Wait()
	s := state()
	require.True(t, s.Stopped)
	require.EqualValues(t, "bounces", *s.StoppedReason)
	require.Len(t, alerts(), 2, "one alert for the stop, not one for each replica")
	require.Contains(t, alerts()[1], "stopped")
	require.Equal(t, "office.reminder", s.ByKind[0].Id)
	require.EqualValues(t, 5, s.ByKind[0].Bounced)
	require.Equal(t, "acme", s.ByTenant[0].Name)

	t.Run("stopped: only confirmed addresses are written to", func(t *testing.T) {
		was := len(relay.Messages())
		require.ErrorIs(t, write("core.tenant_invitation", "stranger@globex.test"), mailer.ErrSenderStopped)
		require.ErrorIs(t, write("core.magic_link", "new@acme.test"), mailer.ErrSenderStopped)
		require.Len(t, relay.Messages(), was)
		require.NoError(t, write("core.password_reset", "ana@acme.test"))

		require.NoError(t, mailer.SendSystem(ctx, mailer.Message{Kind: "office.meeting_invitation", TenantID: "acme",
			To: []string{"guest@globex.test"}, Cc: []string{"Ana <ana@acme.test>"}, Subject: "s", Body: "b"}))
		got := relay.Messages()[was+1]
		require.Equal(t, []string{"ana@acme.test"}, got.To)
		var suppressed int
		require.NoError(t, store.ConnPool.QueryRow(ctx,
			`SELECT count(*) FROM core_email_deliveries WHERE status = 'suppressed' AND error_class = 'sender_stopped'`).Scan(&suppressed))
		require.Equal(t, 3, suppressed)
	})

	t.Run("stopped: sign-up says so before making an account", func(t *testing.T) {
		users := &signupUsers{}
		uh := &UserHandler{store: store, authProvider: signupProvider{client: &signupMailer{}}, userService: users, mailGuard: newMailGuard(store)}
		w := postPublic(uh.IdentifyUser, "acme", "192.0.2.9", fmt.Sprintf(`{"email":"x@acme.test","proof":%q}`, solvedProof(t, uh)))
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
		require.Contains(t, w.Body.String(), `"sign_up_paused"`)
		require.Zero(t, users.creates)
	})

	t.Run("open again counts from now, and only a super admin may", func(t *testing.T) {
		require.Equal(t, http.StatusForbidden, put(false, "ADMIN"))
		require.True(t, state().Stopped)
		require.Equal(t, http.StatusOK, put(false, "SUPER_ADMIN"))
		s := state()
		require.False(t, s.Stopped)
		require.Zero(t, s.Bounced7d)
		bounce(replicas[0], 10)
		require.False(t, state().Stopped, "a late bounce of an earlier email")
		require.NoError(t, write("core.tenant_invitation", "stranger@globex.test"))

		require.Equal(t, http.StatusOK, put(true, "SUPER_ADMIN"))
		require.EqualValues(t, "person", *state().StoppedReason)
		require.ErrorIs(t, write("core.tenant_invitation", "stranger@globex.test"), mailer.ErrSenderStopped)
		var actions []string
		require.NoError(t, store.ConnPool.QueryRow(ctx,
			`SELECT array_agg(action ORDER BY occurred_at) FROM core_activity WHERE target_kind = 'mail_sender'`).Scan(&actions))
		require.Equal(t, []string{"mail_sender.stopped", "mail_sender.opened", "mail_sender.stopped"}, actions)
	})
}

// createUser answered 500 when the email did not leave, though the account
// existed: the administrator tried again and read that the address was taken.
func TestAddUserAnswers201WhenItsEmailDoesNotLeave(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := testutils.NewTestStore(t)
	signupTenant(t, store, "acme")
	users := &signupUsers{}
	ops := &userOps{store: store, userService: users, authProvider: signupProvider{client: &signupMailer{}}}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "http://acme.ctoup.localhost:5173/admin-api/v1/users",
		strings.NewReader(`{"email":"lea@acme.test","name":"Lea","roles":["USER"]}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(auth.AUTH_TENANT_ID_KEY, "acme")
	c.Set(auth.AUTH_CLAIMS, map[string]interface{}{"ADMIN": true})
	ops.addUser(c, func(*gin.Context) (scoped, error) {
		return scoped{id: "acme", authClient: func(*gin.Context) (auth.AuthClient, error) { return &signupMailer{}, nil }}, nil
	})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"email_sent":false`)
	require.Contains(t, w.Body.String(), `"email_site":"acme.ctoup.localhost:5173"`)
	require.Equal(t, 1, users.creates)
}
