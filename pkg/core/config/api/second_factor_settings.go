package config

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cto-up/core-lib/api/helpers"
	core "github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/inputlimit"
	"github.com/cto-up/core-lib/pkg/shared/service"
	"github.com/cto-up/core-lib/pkg/shared/util"
)

// mayWriteSecondFactorSetting guards the settings that require a second factor
// (office#1421): the writer gives their own first, so nobody locks themselves
// out nor lifts the rule with a password alone. Any other setting passes.
func (exh *TenantConfigHandler) mayWriteSecondFactorSetting(c *gin.Context, name string, value *string) bool {
	if !service.IsSecondFactorSetting(name) {
		return true
	}
	if value != nil && *value != "true" && *value != "false" {
		helpers.AbortIfRefused(c, inputlimit.InvalidFormatError{Field: name, Rule: "must be true or false"})
		return false
	}
	return auth.RequireRecentSecondFactor(c, exh.authProvider)
}

// mayTouchStoredSetting is mayWriteSecondFactorSetting for the setting id
// holds now: a rename or a removal lifts the rule as surely as "false".
func (exh *TenantConfigHandler) mayTouchStoredSetting(c *gin.Context, tenantID string, id uuid.UUID) bool {
	row, err := exh.store.GetTenantConfigByID(c, repository.GetTenantConfigByIDParams{ID: id, TenantID: tenantID})
	if errors.Is(err, pgx.ErrNoRows) {
		return true
	}
	if err != nil {
		logger := util.GetLoggerFromCtx(c.Request.Context())
		logger.Err(err).Msg("Error reading the tenant config to change")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return false
	}
	return exh.mayWriteSecondFactorSetting(c, row.Name, nil)
}

type secondFactorLister interface {
	WithoutSecondFactor(ctx context.Context, uids []string) ([]string, error)
}

// GetSecondFactorCoverage tells an administrator how many people the settings
// would stop, before they turn one on.
// (GET /api/v1/configs/second-factor-coverage)
func (exh *TenantConfigHandler) GetSecondFactorCoverage(c *gin.Context) {
	if !auth.CanEditTenantSettings(c) {
		return
	}
	lister, ok := exh.authProvider.(secondFactorLister)
	if !ok {
		c.JSON(http.StatusNotImplemented, helpers.ErrorStringResponse("the authentication provider has no second factors"))
		return
	}
	members, err := exh.store.ListActiveMemberRoles(c, c.GetString(auth.AUTH_TENANT_ID_KEY))
	if err != nil {
		logger := util.GetLoggerFromCtx(c.Request.Context())
		logger.Err(err).Msg("Error listing the members")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	ids := make([]string, len(members))
	for i, m := range members {
		ids[i] = m.ID
	}
	without, err := lister.WithoutSecondFactor(c.Request.Context(), ids)
	if err != nil {
		logger := util.GetLoggerFromCtx(c.Request.Context())
		logger.Err(err).Msg("Error reading the members' second factors")
		c.JSON(http.StatusServiceUnavailable, helpers.ErrorResponse(err))
		return
	}
	out := core.SecondFactorCoverage{Members: len(members), MembersWithout: len(without)}
	for _, m := range members {
		if !slices.ContainsFunc(m.Roles, isAdministratorRole) {
			continue
		}
		out.Administrators++
		if slices.Contains(without, m.ID) {
			out.AdministratorsWithout++
		}
	}
	c.JSON(http.StatusOK, out)
}

func isAdministratorRole(role string) bool {
	return role == string(core.CUSTOMERADMIN) || role == string(core.ADMIN) || role == string(core.SUPERADMIN)
}
