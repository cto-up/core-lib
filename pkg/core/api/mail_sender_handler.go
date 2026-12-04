package core

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/cto-up/core-lib/api/helpers"
	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db"
	coreservice "github.com/cto-up/core-lib/pkg/core/service"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
	"github.com/cto-up/core-lib/pkg/shared/util"
)

const maxMailEventsBytes = 1 << 20

// MailSenderHandler serves what comes back on the platform's sender (office#504).
type MailSenderHandler struct {
	sender *coreservice.MailSenderService
}

func NewMailSenderHandler(store *db.Store) *MailSenderHandler {
	return &MailSenderHandler{sender: coreservice.NewMailSenderService(store)}
}

// brevoEvent is what Brevo's transactional webhook posts. Custom is the header
// the mailer puts on the platform's emails: their Message-ID.
type brevoEvent struct {
	Event     string `json:"event"`
	Email     string `json:"email"`
	MessageID string `json:"message-id"`
	Custom    string `json:"X-Mailin-custom"`
}

// status is empty for what does not count: a full mailbox, an open, a click.
func (e brevoEvent) status() string {
	switch e.Event {
	case "hard_bounce", "invalid_email":
		return mailer.StatusBounced
	case "spam", "complaint":
		return mailer.StatusComplained
	}
	return ""
}

// ReceiveMailEvents implements core.ServerInterface.
func (h *MailSenderHandler) ReceiveMailEvents(c *gin.Context, secret string) {
	expected := config.Current().Email.EventsSecret
	if expected == "" || subtle.ConstantTimeCompare([]byte(secret), []byte(expected)) != 1 {
		c.Status(http.StatusNotFound)
		return
	}
	logger := util.GetLoggerFromCtx(c.Request.Context())
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxMailEventsBytes))
	if err != nil {
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return
	}
	events := make([]brevoEvent, 1)
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		err = json.Unmarshal(raw, &events)
	} else {
		err = json.Unmarshal(raw, &events[0])
	}
	if err != nil {
		logger.Err(err).Msg("Mail event not understood")
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return
	}
	for _, e := range events {
		if e.status() == "" {
			continue
		}
		// An error is answered so that the provider sends the event again.
		if err := h.sender.Apply(c.Request.Context(), coreservice.MailEvent{
			MessageIDs: []string{e.Custom, e.MessageID}, Address: e.Email, Status: e.status(),
		}); err != nil {
			logger.Err(err).Msg("Mail event not recorded")
			c.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("the event was not recorded"))
			return
		}
	}
	c.Status(http.StatusNoContent)
}

// GetMailSender implements core.ServerInterface.
func (h *MailSenderHandler) GetMailSender(c *gin.Context) {
	if !auth.IsSuperAdmin(c) {
		c.JSON(http.StatusForbidden, helpers.ErrorStringResponse("super admin required"))
		return
	}
	h.answer(c)
}

// UpdateMailSender implements core.ServerInterface.
func (h *MailSenderHandler) UpdateMailSender(c *gin.Context) {
	if !auth.IsSuperAdmin(c) {
		c.JSON(http.StatusForbidden, helpers.ErrorStringResponse("super admin required"))
		return
	}
	var req core.UpdateMailSenderJSONRequestBody
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return
	}
	if err := h.sender.SetStopped(c.Request.Context(), req.Stopped); err != nil {
		logger := util.GetLoggerFromCtx(c.Request.Context())
		logger.Err(err).Msg("Failed to change the platform's sender")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	h.answer(c)
}

func (h *MailSenderHandler) answer(c *gin.Context) {
	s, err := h.sender.State(c.Request.Context())
	if err != nil {
		logger := util.GetLoggerFromCtx(c.Request.Context())
		logger.Err(err).Msg("Failed to read the platform's sender")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	out := core.MailSender{
		Stopped: s.StoppedAt != nil, StoppedAt: s.StoppedAt,
		Sent7d: s.Sent, Bounced7d: s.Bounced, Complained7d: s.Complained,
		ByKind: mailGroups(s.ByKind), ByTenant: mailGroups(s.ByTenant),
	}
	if s.StoppedReason != "" {
		reason := core.MailSenderStoppedReason(s.StoppedReason)
		out.StoppedReason = &reason
	}
	c.JSON(http.StatusOK, out)
}

func mailGroups(in []coreservice.MailGroup) []core.MailSenderGroup {
	out := make([]core.MailSenderGroup, len(in))
	for i, g := range in {
		out[i] = core.MailSenderGroup{Id: g.ID, Name: g.Name, Sent: g.Sent, Bounced: g.Bounced, Complained: g.Complained}
	}
	return out
}
