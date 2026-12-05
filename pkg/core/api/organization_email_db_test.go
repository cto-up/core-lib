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
	put := func(body string) *httptest.ResponseRecorder { return call(h.UpdateOrganizationEmail, body) }
	confirm := func(code string) *httptest.ResponseRecorder {
		return call(h.ConfirmOrganizationEmail, fmt.Sprintf(`{"code":%q}`, code))
	}
	settings := func() (s core.OrganizationEmail) {
		t.Helper()
		w := call(h.GetOrganizationEmail, "")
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
		require.Equal(t, http.StatusForbidden, call(h.GetOrganizationEmail, "").Code)
		require.Equal(t, http.StatusForbidden, put(smtp(first, "secret")).Code)
		require.Equal(t, http.StatusForbidden, confirm("1").Code)
		require.Equal(t, http.StatusForbidden, call(h.DeleteOrganizationEmail, "").Code)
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

	t.Run("members' account emails too, and whether the platform requires the server (office#523)", func(t *testing.T) {
		before := settings()
		require.False(t, before.AccountEmails)
		require.False(t, before.Required)
		require.Equal(t, http.StatusOK, put(`{"accountEmails":true}`).Code)
		after := settings()
		require.True(t, after.AccountEmails)
		require.Equal(t, before.Current, after.Current)
		require.Equal(t, before.ReplyTo, after.ReplyTo)
		exec(`INSERT INTO core_global_configs (name, value, user_id) VALUES ($1, 'true', 'admin')`, mailer.OrganizationServerRequiredConfig)
		defer exec(`DELETE FROM core_global_configs WHERE name = $1`, mailer.OrganizationServerRequiredConfig)
		require.True(t, settings().Required)
	})

	t.Run("five tests an hour, whatever happened to them", func(t *testing.T) {
		freshHour()
		for range 4 {
			refusal(put(smtp(first, "wrong")))
		}
		require.Equal(t, http.StatusNoContent, call(h.DeleteOrganizationEmail, "").Code)
		require.Equal(t, http.StatusOK, put(smtp(first, "secret")).Code)
		require.Equal(t, http.StatusTooManyRequests, put(smtp(first, "secret")).Code)
	})

	t.Run("back to the platform's sender, and only its own connections are deleted", func(t *testing.T) {
		require.Equal(t, http.StatusNoContent, call(h.DeleteOrganizationEmail, "").Code)
		require.Nil(t, settings().Current)
		require.ElementsMatch(t, []string{"acme/shared", "globex/theirs"}, connections.ids())
		was := len(platform.Messages())
		invite()
		require.Len(t, platform.Messages(), was+1)
	})

	t.Run("who changed it is recorded, without the password", func(t *testing.T) {
		var actions, all string
		require.NoError(t, store.ConnPool.QueryRow(ctx, `SELECT string_agg(DISTINCT action, ',' ORDER BY action), string_agg(changes::text, ' ')
			FROM core_activity WHERE target_kind = 'organization_email'`).Scan(&actions, &all))
		require.Equal(t, "organization_email.account_emails_changed,organization_email.changed,organization_email.removed,organization_email.reply_to_changed,organization_email.tested", actions)
		require.NotContains(t, all, "secret")
	})
}

// Any member learns whether an email would leave, so that the page where they
// send can say it will not (office#522).
func TestAMemberLearnsWhetherAnEmailWouldLeave(t *testing.T) {
	gin.SetMode(gin.TestMode)
	useMailKey(t)
	ctx := context.Background()
	store := testutils.NewTestStore(t)
	key, err := config.MailRecipientKey()
	require.NoError(t, err)
	require.NoError(t, mailer.SetDeliveryLog(store, key))
	mailtest.New(t, "noreply@platform.test", false).AsPlatform(t)
	mailer.RegisterConnections(&memoryConnections{rows: map[string]mailer.Account{}})
	t.Cleanup(func() { mailer.RegisterConnections(nil) })
	signupTenant(t, store, "acme")
	h := NewOrganizationEmailHandler(store)
	ask := func(tenant string) (int, string) {
		w := httptest.NewRecorder()
		g, _ := gin.CreateTestContext(w)
		g.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		g.Set(auth.AUTH_TENANT_ID_KEY, tenant)
		g.Set(auth.AUTH_USER_ID, "bob")
		g.Set(auth.AUTH_CLAIMS, map[string]interface{}{"USER": true})
		h.CanSendOrganizationEmail(g, core.CanSendOrganizationEmailParams{Kind: "office.meeting_invitation"})
		return w.Code, strings.TrimSpace(w.Body.String())
	}

	code, body := ask("acme")
	require.Equal(t, http.StatusOK, code)
	require.JSONEq(t, `{"canSend": true}`, body)

	_, err = store.ConnPool.Exec(ctx, `INSERT INTO core_global_configs (name, value, user_id) VALUES ($1, 'true', 'admin')`, mailer.OrganizationServerRequiredConfig)
	require.NoError(t, err)
	_, body = ask("acme")
	require.JSONEq(t, `{"canSend": false}`, body)

	code, _ = ask("")
	require.Equal(t, http.StatusForbidden, code)
}

// Without the server the platform requires, an administrator learns what did
// not leave, and a super-admin sees which organizations have none (office#524).
func TestAMissingServerIsToldToAdministratorsAndSuperAdmins(t *testing.T) {
	gin.SetMode(gin.TestMode)
	useMailKey(t)
	ctx := context.Background()
	store := testutils.NewTestStore(t)
	key, err := config.MailRecipientKey()
	require.NoError(t, err)
	require.NoError(t, mailer.SetDeliveryLog(store, key))
	mailtest.New(t, "noreply@platform.test", false).AsPlatform(t)
	acme := mailtest.New(t, "team@acme.test", false)
	mailer.RegisterConnections(&memoryConnections{rows: map[string]mailer.Account{"acme/shared": acme.Account}})
	t.Cleanup(func() { mailer.RegisterConnections(nil) })
	for _, id := range []string{"acme", "bare", "zeta"} {
		signupTenant(t, store, id)
	}
	_, err = store.ConnPool.Exec(ctx, `INSERT INTO core_organization_email (tenant_id, connection_id, updated_by) VALUES ('acme', 'shared', 'u')`)
	require.NoError(t, err)

	status := func(tenant string) (s struct {
		ServerMissing bool       `json:"serverMissing"`
		NotSent       int        `json:"notSent"`
		Since         *time.Time `json:"since"`
	}) {
		t.Helper()
		w := httptest.NewRecorder()
		g, _ := gin.CreateTestContext(w)
		g.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		g.Set(auth.AUTH_TENANT_ID_KEY, tenant)
		g.Set(auth.AUTH_USER_ID, "ana")
		g.Set(auth.AUTH_CLAIMS, map[string]interface{}{"CUSTOMER_ADMIN": true})
		NewOrganizationEmailHandler(store).GetOrganizationEmailStatus(g)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &s))
		return s
	}

	require.False(t, status("bare").ServerMissing, "the setting is off")
	_, err = store.ConnPool.Exec(ctx, `INSERT INTO core_global_configs (name, value, user_id) VALUES ($1, 'true', 'admin')`, mailer.OrganizationServerRequiredConfig)
	require.NoError(t, err)
	require.False(t, status("acme").ServerMissing)
	s := status("bare")
	require.True(t, s.ServerMissing)
	require.Zero(t, s.NotSent)
	require.Nil(t, s.Since)
	for range 2 {
		require.ErrorIs(t, mailer.SendSystem(ctx, mailer.Message{Kind: "office.meeting_invitation", TenantID: "bare",
			To: []string{"bob@x.test"}, Subject: "s", Body: "b"}), mailer.ErrNoOrganizationServer)
	}
	s = status("bare")
	require.Equal(t, 2, s.NotSent)
	require.WithinDuration(t, time.Now(), *s.Since, time.Minute)

	w := httptest.NewRecorder()
	g, _ := gin.CreateTestContext(w)
	g.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	sortBy := "mail_server"
	NewTenantHandler(store, nil, nil).ListTenants(g, core.ListTenantsParams{SortBy: &sortBy})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var listed []struct {
		TenantID string `json:"tenant_id"`
		MailFrom string `json:"mailFrom"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &listed))
	require.Len(t, listed, 3)
	require.Equal(t, []string{"bare", "zeta", "acme"}, []string{listed[0].TenantID, listed[1].TenantID, listed[2].TenantID})
	require.Equal(t, "", listed[0].MailFrom)
	require.Equal(t, "team@acme.test", listed[2].MailFrom)
}
