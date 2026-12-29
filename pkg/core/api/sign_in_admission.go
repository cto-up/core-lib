package core

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/cto-up/core-lib/api/helpers"
	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/core/service"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/util"
)

func (uh *UserHandler) membershipOf(c *gin.Context, userID, tenantID string) (*auth.Membership, error) {
	m, err := uh.store.GetSharedUserTenantMembership(c, repository.GetSharedUserTenantMembershipParams{UserID: userID, TenantID: tenantID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &auth.Membership{Status: m.Status, Roles: m.Roles}, nil
}

// applyAdmission does what the sign-in rules decided about somebody who has a
// row in the tenant already: a pending invitation is accepted, a member's role
// follows. It says whether the request is answered.
func (uh *UserHandler) applyAdmission(c *gin.Context, userID, tenantID string, admission auth.Admission, m *auth.Membership, active bool) bool {
	if !admission.Admit || m == nil {
		return false
	}
	members := service.NewUserTenantMembershipServiceWithAuth(uh.store, uh.authProvider)
	var err error
	provisioned := false
	switch {
	case !active && m.Status == service.StatusPending:
		err = members.AcceptInvitation(c.Request.Context(), userID, tenantID)
		if errors.Is(err, service.ErrInvitationExpired) {
			return false
		}
		provisioned = true
	case active && admission.Role != "":
		err = members.UpdateMemberRoles(c.Request.Context(), tenantID, userID, []core.Role{core.Role(admission.Role)})
	default:
		return false
	}
	if err != nil {
		logger := util.GetLoggerFromCtx(c.Request.Context())
		logger.Err(err).Str("user_id", userID).Str("tenant_id", tenantID).Msg("Social sign-in: failed to apply the admission")
		if !auth.AbortIfSignInRefused(c, err) {
			c.JSON(membershipErrorStatus(err), helpers.ErrorResponse(err))
		}
		return true
	}
	c.JSON(http.StatusOK, core.SocialSignInResult{Provisioned: provisioned})
	return true
}
