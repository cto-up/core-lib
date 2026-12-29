package config

import (
	"errors"
	"net/http"

	"github.com/cto-up/core-lib/api/helpers"
	core "github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/repository/subentity"
	"github.com/cto-up/core-lib/pkg/shared/util"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// https://pkg.go.dev/github.com/go-playground/validator/v10#hdr-One_Of
type TenantConfigHandler struct {
	authProvider auth.AuthProvider
	store        *db.Store
}

// AddTenantConfig implements openapi.ServerInterface.
func (exh *TenantConfigHandler) AddTenantConfig(c *gin.Context) {
	if !auth.CanEditTenantSettings(c) {
		return
	}
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, exists := c.Get(auth.AUTH_TENANT_ID_KEY)
	if !exists {
		c.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("TenantID not found"))
		return
	}
	var req core.AddTenantConfigJSONRequestBody
	if err := c.ShouldBindJSON(&req); err != nil {
		logger.Err(err).Msg("Failed to bind JSON")
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return
	}
	userID, exist := c.Get(auth.AUTH_USER_ID)
	if !exist {
		// should not happen as the middleware ensures that the user is authenticated
		logger.Error().Msg("User not found")
		c.JSON(http.StatusBadRequest, "Need to be authenticated")
		return
	}
	if helpers.AbortIfRefused(c, checkConfig(req.Name, req.Value)) {
		return
	}
	if helpers.AbortIfRefused(c, checkCap(c, req.Name, req.Value, func() (string, error) { return "", nil })) {
		return
	}
	if !exh.mayWriteSecondFactorSetting(c, req.Name, req.Value) {
		return
	}
	tenantConfig, err := exh.store.CreateTenantConfig(c,
		repository.CreateTenantConfigParams{
			UserID:   userID.(string),
			Name:     req.Name,
			Value:    util.ToNullableText(req.Value),
			TenantID: tenantID.(string),
		})
	if err != nil {
		logger.Err(err).Msg("Error creating tenant config")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	c.JSON(http.StatusCreated, tenantConfig)
}

// UpdateTenantConfig implements openapi.ServerInterface.
func (exh *TenantConfigHandler) UpdateTenantConfig(c *gin.Context, id uuid.UUID) {
	if !auth.CanEditTenantSettings(c) {
		return
	}
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, exists := c.Get(auth.AUTH_TENANT_ID_KEY)
	if !exists {
		c.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("TenantID not found"))
		return
	}
	var req core.UpdateTenantConfigJSONBody
	if err := c.ShouldBindJSON(&req); err != nil {
		logger.Err(err).Msg("Failed to bind JSON")
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return
	}
	if helpers.AbortIfRefused(c, checkConfig(req.Name, req.Value)) {
		return
	}
	if err := checkCap(c, req.Name, req.Value, func() (string, error) { return exh.storedValue(c, tenantID.(string), id, req.Name) }); err != nil {
		if helpers.AbortIfRefused(c, err) {
			return
		}
		logger.Err(err).Msg("Error reading the tenant config to update")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	if !exh.mayTouchStoredSetting(c, tenantID.(string), id) || !exh.mayWriteSecondFactorSetting(c, req.Name, req.Value) {
		return
	}
	_, err := exh.store.UpdateTenantConfig(c,
		repository.UpdateTenantConfigParams{
			ID:       id,
			Name:     req.Name,
			Value:    util.ToNullableText(req.Value),
			TenantID: tenantID.(string),
		})
	if err != nil {
		logger.Err(err).Msg("Error updating tenant config")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	c.Status(http.StatusNoContent)
}

// storedValue is the value of the setting id, "" when it is not there or holds
// another setting than name.
func (exh *TenantConfigHandler) storedValue(c *gin.Context, tenantID string, id uuid.UUID, name string) (string, error) {
	row, err := exh.store.GetTenantConfigByID(c, repository.GetTenantConfigByIDParams{ID: id, TenantID: tenantID})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && row.Name != name) {
		return "", nil
	}
	return row.Value.String, err
}

// DeleteTenantConfig implements openapi.ServerInterface.
func (exh *TenantConfigHandler) DeleteTenantConfig(c *gin.Context, id uuid.UUID) {
	if !auth.CanEditTenantSettings(c) {
		return
	}
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, exists := c.Get(auth.AUTH_TENANT_ID_KEY)
	if !exists {
		logger.Error().Msg("TenantID not found")
		c.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("TenantID not found"))
		return
	}
	if !exh.mayTouchStoredSetting(c, tenantID.(string), id) {
		return
	}
	_, err := exh.store.DeleteTenantConfig(c, repository.DeleteTenantConfigParams{
		ID:       id,
		TenantID: tenantID.(string),
	})
	if err != nil {
		if helpers.AbortIfReferenced(c, err,
			"TENANT_CONFIG_IN_USE",
			"tenant config is referenced by other records and cannot be deleted") {
			return
		}
		logger.Err(err).Msg("Error deleting tenant config")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	c.Status(http.StatusNoContent)
}

// FindTenantConfigByID implements openapi.ServerInterface.
func (exh *TenantConfigHandler) GetTenantConfigByID(c *gin.Context, id uuid.UUID) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, exists := c.Get(auth.AUTH_TENANT_ID_KEY)
	if !exists {
		logger.Error().Msg("TenantID not found")
		c.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("TenantID not found"))
		return
	}
	tenantConfig, err := exh.store.GetTenantConfigByID(c, repository.GetTenantConfigByIDParams{
		ID:       id,
		TenantID: tenantID.(string),
	})
	if err != nil {
		logger.Err(err).Msg("Error fetching tenant config")
		if err.Error() == pgx.ErrNoRows.Error() {
			c.JSON(http.StatusNotFound, helpers.ErrorResponse(err))
			return
		}
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	c.JSON(http.StatusOK, tenantConfig)
}

// ListTenantConfigs implements openapi.ServerInterface.
func (exh *TenantConfigHandler) ListTenantConfigs(c *gin.Context, params core.ListTenantConfigsParams) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, exists := c.Get(auth.AUTH_TENANT_ID_KEY)
	if !exists {
		c.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("TenantID not found"))
		return
	}
	// A tenant's configs are a small, bounded set; the admin page lists them all.
	pagingRequest := helpers.PagingRequest{
		MaxPageSize:     1000,
		DefaultPage:     1,
		DefaultPageSize: 10,
		DefaultSortBy:   "name",
		DefaultOrder:    "asc",
		Page:            params.Page,
		PageSize:        params.PageSize,
		SortBy:          params.SortBy,
		Order:           (*string)(params.Order),
	}

	pagingSql := helpers.GetPagingSQL(pagingRequest)

	like := pgtype.Text{
		Valid: false,
	}

	if params.Q != nil {
		like.String = *params.Q + "%"
		like.Valid = true
	}

	query := repository.ListTenantConfigsParams{
		Limit:    pagingSql.PageSize,
		Offset:   pagingSql.Offset,
		Like:     like,
		SortBy:   pagingSql.SortBy,
		Order:    pagingSql.Order,
		TenantID: tenantID.(string),
	}

	tenantConfigs, err := exh.store.ListTenantConfigs(c, query)
	if err != nil {
		logger.Err(err).Msg("Error listing tenant configs")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}

	if params.Detail != nil && *params.Detail == "basic" {
		basicEntities := make([]subentity.BasicEntity, 0)
		for _, tenantConfig := range tenantConfigs {
			basicEntity := subentity.BasicEntity{
				ID:   tenantConfig.ID.String(),
				Name: tenantConfig.Name,
			}
			basicEntities = append(basicEntities, basicEntity)
		}
		c.JSON(http.StatusOK, basicEntities)
	} else {
		c.JSON(http.StatusOK, tenantConfigs)
	}
}

func NewTenantConfigHandler(store *db.Store, authProvider auth.AuthProvider) *TenantConfigHandler {
	return &TenantConfigHandler{
		store:        store,
		authProvider: authProvider,
	}
}
