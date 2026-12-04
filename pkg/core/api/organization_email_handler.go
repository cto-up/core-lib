package core

import (
	"errors"
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"

	"github.com/cto-up/core-lib/api/helpers"
	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db"
	coreservice "github.com/cto-up/core-lib/pkg/core/service"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
	"github.com/cto-up/core-lib/pkg/shared/util"
)

// OrganizationEmailHandler serves the account an organization's email leaves
// by (office#493).
type OrganizationEmailHandler struct {
	settings *coreservice.OrganizationEmailService
}

func NewOrganizationEmailHandler(store *db.Store) *OrganizationEmailHandler {
	return &OrganizationEmailHandler{settings: coreservice.NewOrganizationEmailService(store)}
}

// administrator answers 403 itself when the caller is not one of a tenant.
func (h *OrganizationEmailHandler) administrator(c *gin.Context, scope *core.OrganizationEmailScope) (of coreservice.OrganizationEmailRef, ok bool) {
	of = coreservice.OrganizationEmailRef{TenantID: c.GetString(auth.AUTH_TENANT_ID_KEY), UserID: c.GetString(auth.AUTH_USER_ID)}
	if of.TenantID == "" || of.UserID == "" || !auth.HasAdminPrivileges(c) {
		c.JSON(http.StatusForbidden, helpers.ErrorStringResponse("an administrator of the organization is required"))
		return of, false
	}
	if scope != nil {
		if of.Scope = string(*scope); !slices.Contains(mailer.Scopes, of.Scope) {
			c.JSON(http.StatusBadRequest, helpers.ErrorStringResponse("no such scope"))
			return of, false
		}
	}
	return of, true
}

// GetOrganizationEmail implements core.ServerInterface.
func (h *OrganizationEmailHandler) GetOrganizationEmail(c *gin.Context, params core.GetOrganizationEmailParams) {
	if of, ok := h.administrator(c, params.Scope); ok {
		h.answer(c, of)
	}
}

// UpdateOrganizationEmail implements core.ServerInterface.
func (h *OrganizationEmailHandler) UpdateOrganizationEmail(c *gin.Context, params core.UpdateOrganizationEmailParams) {
	of, ok := h.administrator(c, params.Scope)
	if !ok {
		return
	}
	var req core.UpdateOrganizationEmailJSONRequestBody
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return
	}
	ctx := c.Request.Context()
	var err error
	switch {
	case req.Smtp != nil && req.ConnectionId != nil:
		c.JSON(http.StatusBadRequest, helpers.ErrorStringResponse("give smtp or connectionId, not both"))
		return
	case req.Smtp != nil:
		a := mailer.Account{Host: req.Smtp.Host, Port: req.Smtp.Port, Username: req.Smtp.Username, From: req.Smtp.From}
		if req.Smtp.Password != nil {
			a.Password = *req.Smtp.Password
		}
		if req.Smtp.FromName != nil {
			a.FromName = *req.Smtp.FromName
		}
		err = h.settings.TestServer(ctx, of, a, req.ReplyTo)
	case req.ConnectionId != nil:
		err = h.settings.TestConnection(ctx, of, *req.ConnectionId, req.ReplyTo)
	case req.ReplyTo != nil:
		err = h.settings.SetReplyTo(ctx, of, *req.ReplyTo)
	case req.DailyMax != nil:
		err = h.settings.SetDailyMax(ctx, of, *req.DailyMax)
	default:
		c.JSON(http.StatusBadRequest, helpers.ErrorStringResponse("give smtp, connectionId, replyTo or dailyMax"))
		return
	}
	if h.failed(c, err) {
		return
	}
	h.answer(c, of)
}

// DeleteOrganizationEmail implements core.ServerInterface.
func (h *OrganizationEmailHandler) DeleteOrganizationEmail(c *gin.Context, params core.DeleteOrganizationEmailParams) {
	of, ok := h.administrator(c, params.Scope)
	if !ok || h.failed(c, h.settings.Reset(c.Request.Context(), of)) {
		return
	}
	c.Status(http.StatusNoContent)
}

// ConfirmOrganizationEmail implements core.ServerInterface.
func (h *OrganizationEmailHandler) ConfirmOrganizationEmail(c *gin.Context, params core.ConfirmOrganizationEmailParams) {
	of, ok := h.administrator(c, params.Scope)
	if !ok {
		return
	}
	var req core.ConfirmOrganizationEmailJSONRequestBody
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return
	}
	if h.failed(c, h.settings.Confirm(c.Request.Context(), of, req.Code)) {
		return
	}
	h.answer(c, of)
}

func (h *OrganizationEmailHandler) failed(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	var refusal *coreservice.OrganizationEmailRefusal
	if !errors.As(err, &refusal) {
		logger := util.GetLoggerFromCtx(c.Request.Context())
		logger.Err(err).Msg("Failed to change the organization's email")
		c.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("the organization's email was not changed"))
		return true
	}
	out := core.OrganizationEmailRefusal{Error: refusal.Words, Code: refusal.Code}
	if refusal.Answer != "" {
		out.Answer = &refusal.Answer
	}
	if refusal.AttemptsLeft > 0 {
		out.AttemptsLeft = &refusal.AttemptsLeft
	}
	status := http.StatusUnprocessableEntity
	if refusal.Code == "too_many_tests" {
		status = http.StatusTooManyRequests
	}
	c.JSON(status, out)
	return true
}

func (h *OrganizationEmailHandler) answer(c *gin.Context, of coreservice.OrganizationEmailRef) {
	s, err := h.settings.Get(c.Request.Context(), of)
	if h.failed(c, err) {
		return
	}
	out := core.OrganizationEmail{PlatformFrom: mailer.SystemAccount().From, Current: organizationSender(s.Current)}
	if p := organizationSender(s.Pending); p != nil {
		out.Pending = &core.OrganizationEmailPending{
			ConnectionId: p.ConnectionId, OwnedByPage: p.OwnedByPage, Readable: p.Readable,
			Host: p.Host, Port: p.Port, Username: p.Username, From: p.From, FromName: p.FromName,
			SentTo: s.SentTo, ExpiresAt: s.ExpiresAt,
		}
	}
	if s.ReplyTo != "" {
		out.ReplyTo = &s.ReplyTo
	}
	out.Connections = []core.OrganizationEmailConnection{}
	for _, k := range s.Connections {
		out.Connections = append(out.Connections, core.OrganizationEmailConnection{Id: k.ID, Name: k.Name, From: k.From})
	}
	if s.DNS != nil {
		out.Dns = &core.OrganizationEmailDns{Domain: s.DNS.Domain, Spf: s.DNS.SPF, Dmarc: s.DNS.DMARC}
	}
	out.SentToday, out.DefaultFrom = s.SentToday, s.DefaultFrom
	out.Senders = []core.OrganizationEmailScopedSender{}
	for _, u := range s.Senders {
		out.Senders = append(out.Senders, core.OrganizationEmailScopedSender{Scope: u.Scope, ConnectionId: u.ConnectionID, From: u.From})
	}
	if s.DailyMax > 0 {
		out.DailyMax = &s.DailyMax
	}
	if k := s.Health; k != nil {
		out.Health = &core.OrganizationEmailHealth{Failing: k.Failing, Since: k.Since, NotSent: k.NotSent}
		if k.Error != "" {
			out.Health.LastError = &k.Error
		}
		if k.Answer != "" {
			out.Health.LastAnswer = &k.Answer
		}
	}
	c.JSON(http.StatusOK, out)
}

func organizationSender(s *coreservice.OrganizationSender) *core.OrganizationEmailSender {
	if s == nil {
		return nil
	}
	out := &core.OrganizationEmailSender{ConnectionId: s.ConnectionID, OwnedByPage: s.Owned, Readable: s.Account != nil, Since: s.Since}
	if a := s.Account; a != nil {
		out.Host, out.Port, out.Username, out.From, out.FromName = &a.Host, &a.Port, &a.Username, &a.From, &a.FromName
	}
	return out
}
