//go:build testutils

package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	coreservice "github.com/cto-up/core-lib/pkg/core/service"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
	"github.com/cto-up/core-lib/pkg/shared/mailer/mailtest"
)

func TestADeadAddressIsNotWrittenToAgain(t *testing.T) {
	gin.SetMode(gin.TestMode)
	useMailKey(t)
	ctx := context.Background()
	store := testutils.NewTestStore(t)
	key, err := config.MailRecipientKey()
	require.NoError(t, err)
	require.NoError(t, mailer.SetDeliveryLog(store, key))
	relay := mailtest.New(t, "noreply@platform.test", false)
	relay.AsPlatform(t)
	signupTenant(t, store, "acme")
	signupTenant(t, store, "globex")
	sender := coreservice.NewMailSenderService(store)
	h := NewEmailDeliveryHandler(store)

	write := func(tenant, kind string, to ...string) error {
		return mailer.SendSystem(ctx, mailer.Message{Kind: kind, TenantID: tenant, To: to, Subject: "s", Body: "b"})
	}
	// comesBack sends one more email and reports what the provider says of it.
	comesBack := func(tenant, kind, address, status string) coreservice.MailEvent {
		t.Helper()
		require.NoError(t, write(tenant, kind, address))
		data := relay.Messages()[len(relay.Messages())-1].Data
		_, id, found := strings.Cut(data, "Message-ID: ")
		require.True(t, found)
		id, _, _ = strings.Cut(id, "\r\n")
		e := coreservice.MailEvent{MessageIDs: []string{id}, Address: address, Status: status}
		require.NoError(t, sender.Apply(ctx, e))
		return e
	}
	list := func(tenant string) []core.EmailDelivery {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		c.Set(auth.AUTH_TENANT_ID_KEY, tenant)
		h.ListEmailDeliveries(c, core.ListEmailDeliveriesParams{})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var rows []core.EmailDelivery
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &rows))
		return rows
	}
	again := func(tenant string, id uuid.UUID) int {
		w := httptest.NewRecorder()
		c, r := gin.CreateTestContext(w)
		r.POST("/", func(c *gin.Context) { c.Set(auth.AUTH_TENANT_ID_KEY, tenant); h.WriteAgainToEmailAddress(c, id) })
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
		r.ServeHTTP(w, c.Request)
		return w.Code
	}

	const lea = "lea@acme.test"
	bounce := comesBack("acme", "lms.reminder", lea, mailer.StatusBounced)

	t.Run("nothing leaves, and the log says since when", func(t *testing.T) {
		was := len(relay.Messages())
		err := write("acme", "lms.reminder", "Lea <LEA@acme.test>")
		require.ErrorIs(t, err, mailer.ErrSuppressed)
		require.ErrorContains(t, err, "this address bounced on")
		require.Len(t, relay.Messages(), was)
		row := list("acme")[0]
		require.Equal(t, core.EmailDeliveryStatusSuppressed, row.Status)
		require.Equal(t, "bounced", *row.ErrorClass)
		require.NotNil(t, row.SuppressedSince)
		require.True(t, *row.AddressBounced)
		require.Equal(t, "address_bounced", emailOutcomeOf(fmt.Errorf("send: %w", err)).EmailCode)
	})

	t.Run("of three people, the two others get it", func(t *testing.T) {
		was := len(relay.Messages())
		require.NoError(t, write("acme", "agent.send_email", "bob@acme.test", lea, "eve@acme.test"))
		require.Len(t, relay.Messages(), was+1)
		require.Equal(t, []string{"bob@acme.test", "eve@acme.test"}, relay.Messages()[was].To)
	})

	t.Run("another organization has not seen it bounce", func(t *testing.T) {
		require.NoError(t, write("globex", "lms.reminder", lea))
	})

	t.Run("a reset she asks for leaves once a day", func(t *testing.T) {
		require.NoError(t, write("acme", "core.password_reset", lea))
		require.ErrorIs(t, write("acme", "core.password_reset", lea), mailer.ErrSuppressed)
	})

	t.Run("write again lifts it, until the next bounce", func(t *testing.T) {
		row := list("acme")[0]
		require.Equal(t, http.StatusNotFound, again("globex", row.Id), "another organization's email")
		require.Equal(t, http.StatusNoContent, again("acme", row.Id))
		require.Equal(t, http.StatusConflict, again("acme", row.Id))
		require.NoError(t, sender.Apply(ctx, bounce), "the first bounce, reported again")
		comesBack("acme", "lms.reminder", lea, mailer.StatusBounced)
		require.ErrorIs(t, write("acme", "lms.reminder", lea), mailer.ErrSuppressed)
	})

	t.Run("a spam report holds every organization, and no administrator lifts it", func(t *testing.T) {
		const max = "max@acme.test"
		comesBack("acme", "lms.reminder", max, mailer.StatusComplained)
		for _, tenant := range []string{"acme", "globex", ""} {
			require.ErrorIs(t, write(tenant, "lms.reminder", max), mailer.ErrSuppressed, tenant)
		}
		row := list("globex")[0]
		require.Equal(t, "complained", *row.ErrorClass)
		require.False(t, *row.AddressBounced)
		require.Equal(t, http.StatusConflict, again("globex", row.Id))
		for range 2 {
			require.NoError(t, write("globex", "core.password_reset", max), "he asks for it himself")
		}
		_, err := coreservice.EraseEmailDeliveries(ctx, store, "globex", max)
		require.NoError(t, err)
		require.ErrorIs(t, write("globex", "lms.reminder", max), mailer.ErrSuppressed, "erasing his rows keeps his refusal")
	})

	t.Run("erasing an address forgets its bounce", func(t *testing.T) {
		_, err := coreservice.EraseEmailDeliveries(ctx, store, "acme", lea)
		require.NoError(t, err)
		require.NoError(t, write("acme", "lms.reminder", lea))
	})
}
