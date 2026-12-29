package core

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cto-up/core-lib/api/helpers"
	"github.com/cto-up/core-lib/pkg/shared/activity"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
)

type secondFactorResetter interface {
	ResetSecondFactors(ctx context.Context, uid string) error
}

// resetSecondFactor is for a member who lost their phone or key (office#1421):
// their second factors go, they are signed out everywhere, and an email tells
// them who did it. A second factor belongs to the person, so it reaches every
// organization of theirs: hence accountWide.
func (o *userOps) resetSecondFactor(c *gin.Context, scope TenantScope, userID string) {
	target, ok := o.memberInScope(c, scope, userID, true)
	if !ok {
		return
	}
	resetter, ok := o.authProvider.(secondFactorResetter)
	if !ok {
		c.JSON(http.StatusNotImplemented, helpers.ErrorStringResponse("the authentication provider has no second factors"))
		return
	}
	if !auth.RequireRecentSecondFactor(c, o.authProvider) {
		return
	}
	member, err := o.store.GetSharedUserByID(c, userID)
	if err != nil {
		logCtxErr(c, err).Msg("failed to get user")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	ctx := c.Request.Context()
	err = pgx.BeginFunc(ctx, o.store.ConnPool, func(tx pgx.Tx) error {
		if err := activity.Record(ctx, tx, activity.Event{
			TenantID: target.id, Action: "member.second_factor_reset",
			Target: activity.Ref{Kind: "member", ID: userID},
		}); err != nil {
			return err
		}
		return resetter.ResetSecondFactors(ctx, userID)
	})
	if err != nil {
		logCtxErr(c, err).Str("user_id", userID).Msg("second factor reset failed")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	// The reset stands without the email: the activity log shows it.
	if err := sendSecondFactorReset(c, target, member.Email.String); err != nil {
		logCtxErr(c, err).Str("user_id", userID).Msg("second factor reset: notice not sent")
	}
	c.Status(http.StatusNoContent)
}

func sendSecondFactorReset(c *gin.Context, target scoped, to string) error {
	url, err := buildTenantURL(c, "/user/me/security", target.subdomain)
	if err != nil {
		return err
	}
	body, err := mailer.RenderDomainTemplate(c, "second-factor-reset.html", struct{ Organization, SecurityURL string }{target.name, url})
	if err != nil {
		return err
	}
	return mailer.SendSystem(c, mailer.Message{
		TenantID: target.id, Kind: "core.second_factor_reset", To: []string{to},
		Subject: "Your two-factor authentication was reset", Body: body, HTML: true,
	})
}

// (POST /admin-api/v1/users/{userid}/second-factor-reset)
func (uh *UserAdminHandler) ResetMemberSecondFactor(c *gin.Context, userid string) {
	uh.resetSecondFactor(c, uh.SessionTenant, userid)
}

// (POST /superadmin-api/v1/tenants/{tenantid}/users/{userid}/second-factor-reset)
func (uh *UserSuperAdminHandler) ResetMemberSecondFactorFromSuperAdmin(c *gin.Context, tenantId uuid.UUID, userid string) {
	uh.resetSecondFactor(c, uh.ManagedTenant(tenantId), userid)
}
