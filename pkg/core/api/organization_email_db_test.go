//go:build testutils

package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
	"github.com/cto-up/core-lib/pkg/shared/mailer/mailtest"
)

// memoryConnections is a product's connection store.
type memoryConnections struct {
	mu   sync.Mutex
	next int
	rows map[string]mailer.Account
}

func (m *memoryConnections) Account(_ context.Context, tenantID, id string) (mailer.Account, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.rows[tenantID+"/"+id]
	if !ok {
		return a, mailer.ErrNoConnection
	}
	return a, nil
}

func (m *memoryConnections) List(_ context.Context, tenantID string) (out []mailer.Connection, _ error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, a := range m.rows {
		if id, ok := strings.CutPrefix(k, tenantID+"/"); ok {
			out = append(out, mailer.Connection{ID: id, Name: id, From: a.From})
		}
	}
	return out, nil
}

func (m *memoryConnections) Create(_ context.Context, tenantID, _ string, a mailer.Account) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	id := fmt.Sprintf("made-%d", m.next)
	m.rows[tenantID+"/"+id] = a
	return id, nil
}

func (m *memoryConnections) Delete(ctx context.Context, tenantID, id string) error {
	if used, err := mailer.ConnectionInUse(ctx, tenantID, id); err != nil || used {
		return errors.Join(err, mailer.ErrConnectionInUse)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, tenantID+"/"+id)
	return nil
}

func (m *memoryConnections) ids() (out []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k := range m.rows {
		out = append(out, k)
	}
	return out
}

func TestAnOrganizationGivesItsOwnMailServer(t *testing.T) {
	gin.SetMode(gin.TestMode)
	useMailKey(t)
	ctx := context.Background()
	store := testutils.NewTestStore(t)
	key, err := config.MailRecipientKey()
	require.NoError(t, err)
	require.NoError(t, mailer.SetDeliveryLog(store, key))
	platform := mailtest.New(t, "noreply@platform.test", false)
	platform.AsPlatform(t)
	first := mailtest.New(t, "team@acme.test", false)
	second := mailtest.New(t, "contact@acme.test", false)
	connections := &memoryConnections{rows: map[string]mailer.Account{"acme/shared": first.Account, "globex/theirs": second.Account}}
	mailer.RegisterConnections(connections)
	t.Cleanup(func() { mailer.RegisterConnections(nil) })

	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := store.ConnPool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	signupTenant(t, store, "acme")
	exec(`INSERT INTO core_users (id, email, profile, roles, last_seen_at) VALUES ('ana', 'ana@acme.test', '{}', '{}', now())`)

	h := NewOrganizationEmailHandler(store)
	role := "CUSTOMER_ADMIN"
	call := func(handler gin.HandlerFunc, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		g, _ := gin.CreateTestContext(w)
		g.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		g.Set(auth.AUTH_TENANT_ID_KEY, "acme")
		g.Set(auth.AUTH_USER_ID, "ana")
		g.Set(auth.AUTH_CLAIMS, map[string]interface{}{role: true})
		handler(g)
		g.Writer.WriteHeaderNow()
		return w
	}
	var scope *core.OrganizationEmailScope
	get := func(c *gin.Context) { h.GetOrganizationEmail(c, core.GetOrganizationEmailParams{Scope: scope}) }
	remove := func(c *gin.Context) {
		h.DeleteOrganizationEmail(c, core.DeleteOrganizationEmailParams{Scope: scope})
	}
	put := func(body string) *httptest.ResponseRecorder {
		return call(func(c *gin.Context) {
			h.UpdateOrganizationEmail(c, core.UpdateOrganizationEmailParams{Scope: scope})
		}, body)
	}
	confirm := func(code string) *httptest.ResponseRecorder {
		return call(func(c *gin.Context) {
			h.ConfirmOrganizationEmail(c, core.ConfirmOrganizationEmailParams{Scope: scope})
		}, fmt.Sprintf(`{"code":%q}`, code))
	}
	settings := func() (s core.OrganizationEmail) {
		t.Helper()
		w := call(get, "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NotContains(t, w.Body.String(), "secret")
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &s))
		return s
	}
	refusal := func(w *httptest.ResponseRecorder) (r core.OrganizationEmailRefusal) {
		t.Helper()
		require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &r))
		return r
	}
	smtp := func(s *mailtest.Server, password string) string {
		return fmt.Sprintf(`{"smtp":{"host":"localhost","port":%d,"username":"user","password":%q,"from":%q,"fromName":"Acme"}}`,
			s.Account.Port, password, s.Account.From)
	}
	code := func(s *mailtest.Server) string {
		t.Helper()
		m := s.Messages()
		found := regexp.MustCompile(`Subject: (\d{6}) `).FindStringSubmatch(m[len(m)-1].Data)
		require.Len(t, found, 2)
		return found[1]
	}
	otherThan := func(code string) string {
		if code == "000000" {
			return "000001"
		}
		return "000000"
	}
	invite := func() {
		t.Helper()
		require.NoError(t, mailer.SendSystem(ctx, mailer.Message{Kind: "core.tenant_invitation", TenantID: "acme", To: []string{"bob@x.test"}, Subject: "s", Body: "b"}))
	}
	freshHour := func() { exec(`UPDATE core_organization_email SET tests_since = now() - interval '61 minutes'`) }

	t.Run("members do not see it", func(t *testing.T) {
		role = "USER"
		defer func() { role = "CUSTOMER_ADMIN" }()
		require.Equal(t, http.StatusForbidden, call(get, "").Code)
		require.Equal(t, http.StatusForbidden, put(smtp(first, "secret")).Code)
		require.Equal(t, http.StatusForbidden, confirm("1").Code)
		require.Equal(t, http.StatusForbidden, call(remove, "").Code)
	})

	t.Run("a refused login says so, and stores nothing", func(t *testing.T) {
		r := refusal(put(smtp(first, "wrong")))
		require.Equal(t, "auth", r.Code)
		require.Contains(t, r.Error, "password")
		require.Contains(t, *r.Answer, "535")
		require.Nil(t, settings().Pending)
		require.Len(t, connections.ids(), 2)
	})

	t.Run("the code goes by that server, and nothing changes before it is typed", func(t *testing.T) {
		w := put(smtp(first, "secret"))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		s := settings()
		require.Equal(t, "ana@acme.test", s.Pending.SentTo)
		require.Nil(t, s.Current)
		require.Equal(t, []string{"ana@acme.test"}, first.Messages()[0].To)
		invite()
		require.Len(t, platform.Messages(), 1)

		r := refusal(confirm(otherThan(code(first))))
		require.Equal(t, "code_wrong", r.Code)
		require.Equal(t, 4, *r.AttemptsLeft)
		typed := code(first)
		require.Equal(t, http.StatusOK, confirm(typed[:3]+" "+typed[3:]).Code)
		s = settings()
		require.Equal(t, "team@acme.test", *s.Current.From)
		require.True(t, s.Current.OwnedByPage)
		require.WithinDuration(t, time.Now(), *s.Current.Since, time.Minute)
		require.Nil(t, s.Pending)
		require.Equal(t, []core.OrganizationEmailConnection{{Id: "shared", Name: "shared", From: "team@acme.test"}}, s.Connections)
		invite()
		require.Len(t, first.Messages(), 2)
		require.Len(t, platform.Messages(), 1)
		require.Equal(t, "code_expired", refusal(confirm(typed)).Code)
	})

	t.Run("an empty password is kept for the same server only", func(t *testing.T) {
		require.Equal(t, http.StatusOK, put(smtp(first, "")).Code)
		body := strings.Replace(smtp(first, ""), `"localhost"`, `"127.0.0.1"`, 1)
		require.Equal(t, "password_required", refusal(put(body)).Code)
		require.Equal(t, "password_required", refusal(put(strings.Replace(smtp(first, ""), `"user"`, `"other"`, 1))).Code)
	})

	t.Run("the first server stays in use until the second is confirmed, then is deleted", func(t *testing.T) {
		freshHour()
		require.Equal(t, http.StatusOK, put(smtp(second, "secret")).Code)
		was := len(first.Messages())
		invite()
		require.Len(t, first.Messages(), was+1)
		used := settings().Current.ConnectionId
		require.ErrorIs(t, connections.Delete(ctx, "acme", used), mailer.ErrConnectionInUse)
		require.ErrorIs(t, connections.Delete(ctx, "acme", settings().Pending.ConnectionId), mailer.ErrConnectionInUse)

		require.Equal(t, http.StatusOK, confirm(code(second)).Code)
		require.NotContains(t, connections.ids(), "acme/"+used)
		require.Len(t, connections.ids(), 3) // shared, theirs, the second
	})

	t.Run("five wrong codes need another test", func(t *testing.T) {
		require.Equal(t, http.StatusOK, put(smtp(first, "secret")).Code)
		good := code(first)
		for range 4 {
			require.Equal(t, "code_wrong", refusal(confirm(otherThan(good))).Code)
		}
		require.Equal(t, "code_expired", refusal(confirm(otherThan(good))).Code)
		require.Equal(t, "code_expired", refusal(confirm(good)).Code)
	})

	t.Run("a code is valid for one hour", func(t *testing.T) {
		require.Equal(t, http.StatusOK, put(smtp(first, "secret")).Code)
		exec(`UPDATE core_organization_email SET pending_expires_at = now() - interval '1 second'`)
		require.Nil(t, settings().Pending)
		require.Equal(t, "code_expired", refusal(confirm(code(first))).Code)
	})

	t.Run("a connection of the organization, never another's", func(t *testing.T) {
		require.Equal(t, "connection_unknown", refusal(put(`{"connectionId":"theirs"}`)).Code)
		require.Equal(t, http.StatusOK, put(`{"connectionId":"shared"}`).Code)
		require.Equal(t, http.StatusOK, confirm(code(first)).Code)
		require.False(t, settings().Current.OwnedByPage)
	})

	t.Run("the reply address alone changes nothing else", func(t *testing.T) {
		before := settings()
		require.Equal(t, http.StatusOK, put(`{"replyTo":"hello@acme.test"}`).Code)
		after := settings()
		require.Equal(t, "hello@acme.test", *after.ReplyTo)
		require.Equal(t, before.Current, after.Current)
		require.Equal(t, "reply_to_invalid", refusal(put(`{"replyTo":"hello"}`)).Code)
	})

	t.Run("five tests an hour, whatever happened to them", func(t *testing.T) {
		freshHour()
		for range 4 {
			refusal(put(smtp(first, "wrong")))
		}
		require.Equal(t, http.StatusNoContent, call(remove, "").Code)
		require.Equal(t, http.StatusOK, put(smtp(first, "secret")).Code)
		require.Equal(t, http.StatusTooManyRequests, put(smtp(first, "secret")).Code)
	})

	t.Run("back to the platform's sender, and only its own connections are deleted", func(t *testing.T) {
		require.Equal(t, http.StatusNoContent, call(remove, "").Code)
		require.Nil(t, settings().Current)
		require.ElementsMatch(t, []string{"acme/shared", "globex/theirs"}, connections.ids())
		was := len(platform.Messages())
		invite()
		require.Len(t, platform.Messages(), was+1)
	})

	t.Run("a product has its own sender, confirmed on its own", func(t *testing.T) {
		freshHour()
		require.Equal(t, http.StatusOK, put(smtp(first, "secret")).Code)
		require.Equal(t, http.StatusOK, confirm(code(first)).Code)
		send := func(kind string) error {
			return mailer.SendSystem(ctx, mailer.Message{Kind: kind, TenantID: "acme", To: []string{"bob@x.test"}, Subject: "s", Body: "b"})
		}
		sentBy := func(s *mailtest.Server, kind string) {
			t.Helper()
			was := len(s.Messages())
			require.NoError(t, send(kind))
			require.Len(t, s.Messages(), was+1, kind)
		}
		ofLMS, unknown := core.Lms, core.OrganizationEmailScope("payroll")
		scope = &unknown
		require.Equal(t, http.StatusBadRequest, call(get, "").Code)
		scope = &ofLMS
		defer func() { scope = nil }()
		require.Nil(t, settings().Current)
		require.Equal(t, "team@acme.test", settings().DefaultFrom)

		require.Equal(t, http.StatusOK, put(smtp(second, "secret")).Code)
		sentBy(first, "lms.reminder")
		scope = nil
		require.Equal(t, "code_expired", refusal(confirm(code(second))).Code, "the code of another sender")
		scope = &ofLMS
		require.Equal(t, http.StatusOK, confirm(code(second)).Code)
		sentBy(second, "lms.reminder")
		sentBy(first, "core.tenant_invitation")
		sentBy(first, "office.meeting_invite")
		sentBy(platform, "core.password_reset")
		used := map[string]string{}
		for _, s := range settings().Senders {
			used[s.Scope] = s.From
		}
		require.Equal(t, map[string]string{"": "team@acme.test", "lms": "contact@acme.test"}, used)

		second.Refuse("MAIL FROM", "553 no")
		was := len(first.Messages()) + len(platform.Messages())
		require.ErrorIs(t, send("lms.reminder"), mailer.ErrOrganizationAccount)
		require.Equal(t, was, len(first.Messages())+len(platform.Messages()), "no other sender takes over")
		second.Refuse("MAIL FROM", "")

		require.Equal(t, http.StatusNoContent, call(remove, "").Code)
		sentBy(first, "lms.reminder")
		scope = nil
		require.Equal(t, "team@acme.test", *settings().Current.From)
	})

	t.Run("who changed it is recorded, without the password", func(t *testing.T) {
		var actions, all string
		require.NoError(t, store.ConnPool.QueryRow(ctx, `SELECT string_agg(DISTINCT action, ',' ORDER BY action), string_agg(changes::text, ' ')
			FROM core_activity WHERE target_kind = 'organization_email'`).Scan(&actions, &all))
		require.Equal(t, "organization_email.changed,organization_email.removed,organization_email.reply_to_changed,organization_email.tested", actions)
		require.NotContains(t, all, "secret")
	})
}
