package core

import (
	"net/http"

	"github.com/cto-up/core-lib/api/helpers"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/repository/subentity"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

func (s *TenantHandler) GetTenantProfile(ctx *gin.Context) {
	subdomain, ok := requestSubdomain(ctx)
	if !ok {
		return
	}
	tenantID, err := s.multiTenantService.GetTenantIDWithSubdomain(ctx, subdomain)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	tenant, err := s.store.GetTenantByTenantID(ctx, tenantID)
	if err != nil {
		if err.Error() == pgx.ErrNoRows.Error() {
			ctx.JSON(http.StatusNotFound, helpers.ErrorResponse(err))
			return
		}
		ctx.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	ctx.JSON(http.StatusOK, tenant.Profile)
}

func (s *TenantHandler) UpdateTenantProfile(ctx *gin.Context) {
	if !auth.CanEditTenantSettings(ctx) {
		return
	}
	tenantID, exists := ctx.Get(auth.AUTH_TENANT_ID_KEY)
	if !exists {
		ctx.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("TenantID not found"))
		return
	}

	var req subentity.TenantProfile
	if err := ctx.BindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return
	}

	tenant, err := s.store.GetTenantByTenantID(ctx, tenantID.(string))
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	if helpers.AbortIfRefused(ctx, checkTenantProfile(req, tenant.Profile)) {
		return
	}

	_, err = s.store.UpdateTenantProfile(ctx, repository.UpdateTenantProfileParams{
		TenantID: tenantID.(string),
		Profile:  req,
	})
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	s.multiTenantService.InvalidateTenant(tenantID.(string))
	ctx.Status(http.StatusNoContent)
}
